package needletail

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/camfinc/stormo/internal/needletail/commands"
	"github.com/camfinc/stormo/internal/needletail/wire"
	"github.com/camfinc/stormo/pkg/engine"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/manifest"
	"go.yaml.in/yaml/v3"
)

var envNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// listenRe is a channel slack.listen may name: a public or private channel's (or a group DM's) id;
// DMs are always answered.
// luauToolRe is a Luau tool's registered name, <skill>__<tool> (luau.approve).
var luauToolRe = regexp.MustCompile(`^[A-Za-z0-9_-]+__[a-z][a-z0-9_]*$`)

var listenRe = regexp.MustCompile(`^[CG][A-Z0-9]{8,}$`)

// relayRe is a bot slack.relay_bots may name (its bot id, or its user id); userRe an approver.
var (
	relayRe = regexp.MustCompile(`^[BUW][A-Z0-9]{8,}$`)
	userRe  = regexp.MustCompile(`^[UW][A-Z0-9]{8,}$`)
)

// agentConfig is engine/needletail/config.yaml.
type agentConfig struct {
	BackgroundLearning bool `yaml:"background_learning"`
	SkillMaintenance   bool `yaml:"skill_maintenance"`
	Reflection         bool `yaml:"reflection"`
	// Timezone is the agent's wall clock (an IANA zone, as Hermes' config.yaml timezone).
	Timezone string `yaml:"timezone"`
	Luau     struct {
		Grants      []string          `yaml:"grants"`
		HTTPSecrets []wire.HTTPSecret `yaml:"http_secrets"`
		// Approve are Luau tools a run holding web content asks for instead of running without the
		// owner's credentials (wire.LuauConfig.Approve): <skill>__<tool>.
		Approve []string `yaml:"approve"`
		// Timeout bounds a Luau tool the model calls, in seconds (needletail.yaml
		// limits.luau_timeout; the runtime's default when 0). Schedules keep script_timeout.
		Timeout int `yaml:"timeout"`
	} `yaml:"luau"`
	Slack struct {
		// Broadcast lets send_message ping @channel, @here, @everyone and user groups when a
		// call asks for it (needletail.yaml slack.broadcast).
		Broadcast bool `yaml:"broadcast"`
		// Listen are the channels the agent listens to (needletail.yaml slack.listen): channel
		// ids, or "*" alone for every channel the bot is in. Every other message there reaches
		// the agent's on_message handlers only (docs/needletail.md §4.9).
		Listen []string `yaml:"listen"`
		// RelayBots are allowed bots whose messages still mark the conversation (needletail.yaml
		// slack.relay_bots): they relay other people's words.
		RelayBots []string `yaml:"relay_bots"`
		// Commands name the slash commands (needletail.yaml slack.commands, and the app manifest
		// stormo slack manifest renders): a prefix, and per-command names.
		Commands *wire.SlackCommands `yaml:"commands"`
	} `yaml:"slack"`
	// Approvals are who decides what a tainted run or a risky command needs a person for, how
	// long a request waits, the caps and extra risky-command patterns (needletail.yaml approvals).
	Approvals *wire.ApprovalsConfig `yaml:"approvals"`
	Schedules struct {
		// Turns is how many scheduled runs may hold a turn at once (needletail.yaml
		// schedules.turns; the runtime's 1 when 0).
		Turns int `yaml:"turns"`
	} `yaml:"schedules"`
	Limits struct {
		// BackgroundLifetime is how long a background process (terminal background: true) may
		// run, in seconds (needletail.yaml limits.background_lifetime; the runtime's 2 h when 0).
		BackgroundLifetime int `yaml:"background_lifetime"`
		// ChatTurns is how many chat turns may run at once (needletail.yaml limits.chat_turns;
		// the runtime's 2 when 0).
		ChatTurns int `yaml:"chat_turns"`
		// CompactTokens is the prompt size, in tokens, past which a conversation's older part is
		// summarised (needletail.yaml limits.compact_tokens; the runtime's 200,000 when 0).
		CompactTokens int `yaml:"compact_tokens"`
	} `yaml:"limits"`
	// Files are what the runtime does with the files people send (needletail.yaml files):
	// retention_days (1 to 365; 14 when unset) and vision (auto, on/true, off/false).
	Files *wire.FilesConfig `yaml:"files"`
	// STT transcribes voice notes (needletail.yaml stt): enabled, provider (elevenlabs), language
	// (an ISO 639 code), model. Its key is ELEVENLABS_API_KEY, which agent.yaml must declare.
	STT *wire.STTConfig `yaml:"stt"`
	// Web is the agent's web search (needletail.yaml web): search {provider (brave, tavily),
	// max_results (1 to 20; 5 when unset)}. Its key (BRAVE_SEARCH_API_KEY, TAVILY_API_KEY) must be
	// among agent.yaml's secrets.
	Web *wire.WebConfig `yaml:"web"`
	// SkillModels pin skills to their own model and reasoning (needletail.yaml skill_models): keyed
	// by a skill's name or its directory under skills/, each {model, local, provider, reasoning}.
	SkillModels map[string]wire.SkillModel `yaml:"skill_models"`
	Memory      struct {
		// Recall is the per-turn recall from the memory archive (needletail.yaml memory.recall;
		// omitted when unset: on for user turns, off for scheduled runs).
		Recall *wire.RecallConfig `yaml:"recall"`
	} `yaml:"memory"`
}

// Bounds of memory.recall.
const (
	maxRecallRecords = 10
	minRecallBudget  = 200
	maxRecallBudget  = 4000
)

// maxRetentionDays is the longest files.retention_days.
const maxRetentionDays = 365

// The speech-to-text provider, its key and the shapes of stt.language and stt.model.
const (
	sttProvider = "elevenlabs"
	sttKeyEnv   = "ELEVENLABS_API_KEY"
)

var (
	languageRe = regexp.MustCompile(`^[a-z]{2,3}$`)
	sttModelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
)

// voiceListen renders agent.yaml voice.listen as the runtime's stt: (voice: replaces this file's
// stt:, so both is an error). The runtime reaches the provider at its own URL with
// ELEVENLABS_API_KEY, so a voice connection elsewhere or keyed by another name cannot listen yet.
func voiceListen(a *manifest.Agent, inst *instance.Instance, ac *agentConfig) error {
	v := a.Voice
	if v == nil {
		return nil
	}
	if ac.STT != nil {
		return fmt.Errorf("%s: stt: is set and agent.yaml has voice:, which replaces it (voice.listen, voice.language); remove stt:", ConfigFile)
	}
	if !v.Listen {
		return nil
	}
	c, ok := inst.Connection(v.Provider)
	if !ok || !c.Voice() {
		return fmt.Errorf("agent.yaml: voice.provider %q is not a voice connection of this instance", v.Provider)
	}
	if c.Kind != instance.KindElevenLabs || strings.TrimRight(c.BaseURL, "/") != instance.ElevenLabsURL || c.Key != sttKeyEnv {
		return fmt.Errorf("agent.yaml: voice.listen: this runtime listens through %s with %s only; voice.provider %q is %s with %s",
			instance.ElevenLabsURL, sttKeyEnv, v.Provider, c.BaseURL, c.Key)
	}
	ac.STT = &wire.STTConfig{Enabled: true, Provider: sttProvider, Language: v.Language}
	return nil
}

// voiceSpeak renders agent.yaml voice: as the runtime's tts: when the agent may speak (speak:
// auto): its voice, model and settings, the provider's key name, and for picking a voice of its
// own the persona's words on its voice and the voices the instance's other agents speak with.
// The runtime speaks through the provider's own URL only.
func voiceSpeak(a *manifest.Agent, inst *instance.Instance) (*wire.TTSConfig, error) {
	v := a.Voice
	if v == nil || v.Speak != manifest.SpeakAuto {
		return nil, nil
	}
	c, ok := inst.Connection(v.Provider)
	if !ok || !c.Voice() {
		return nil, fmt.Errorf("agent.yaml: voice.provider %q is not a voice connection of this instance", v.Provider)
	}
	if c.Kind != instance.KindElevenLabs || strings.TrimRight(c.BaseURL, "/") != instance.ElevenLabsURL {
		return nil, fmt.Errorf("agent.yaml: voice: this runtime speaks through %s only; voice.provider %q is %s", instance.ElevenLabsURL, v.Provider, c.BaseURL)
	}
	t := &wire.TTSConfig{Provider: sttProvider, Voice: v.ID, VoiceName: v.Name, Model: v.Model, MaxSeconds: v.MaxSeconds, Language: v.Language,
		Persona: personaVoice(a, inst)}
	if c.Key != sttKeyEnv {
		t.KeyEnv = c.Key
	}
	if s := v.Settings; s != nil {
		t.Stability, t.Similarity = s.Stability, s.Similarity
	}
	for _, id := range manifest.AgentIDs(inst.Root) {
		if id == a.ID {
			continue
		}
		if o, err := manifest.Load(inst.Root, id, inst.Names.Secret); err == nil && o.Voice != nil && o.Voice.ID != "" && o.Voice.Provider == v.Provider {
			if t.Taken == nil {
				t.Taken = map[string]string{}
			}
			t.Taken[o.Voice.ID] = o.ID
		}
	}
	return t, nil
}

// maxPersonaVoice bounds the persona's words on the agent's voice.
const maxPersonaVoice = 400

// personaVoice is the "Voice:" item of the agent's persona.md (a persona in this instance), with
// the lines it wraps onto: what the persona says the agent sounds like. "" when there is none.
func personaVoice(a *manifest.Agent, inst *instance.Instance) string {
	if a.Persona == nil || !manifest.PersonaInInstance(*a.Persona, inst.Names.Resource) {
		return ""
	}
	md, err := os.ReadFile(filepath.Join(inst.Root, filepath.FromSlash(a.Persona.Path), "persona.md"))
	if err != nil {
		return ""
	}
	out := []string{}
	for _, line := range strings.Split(string(md), "\n") {
		trimmed := strings.TrimSpace(line)
		if len(out) == 0 {
			if rest, ok := strings.CutPrefix(strings.TrimLeft(trimmed, "-* "), "Voice:"); ok && trimmed != "" && (trimmed[0] == '-' || trimmed[0] == '*') {
				out = append(out, strings.TrimSpace(rest))
			}
			continue
		}
		// the item goes on while its lines are indented and are not another item or a heading
		if trimmed == "" || !strings.HasPrefix(line, " ") || strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "#") {
			break
		}
		out = append(out, trimmed)
	}
	text := strings.Join(out, " ")
	if r := []rune(text); len(r) > maxPersonaVoice {
		text = string(r[:maxPersonaVoice]) + "…"
	}
	return text
}

// checkSTTKey: speech-to-text needs its key among the agent's secrets (agent.yaml secrets or
// optional_secrets), or the runtime would have none.
func checkSTTKey(a *manifest.Agent, ac *agentConfig) error {
	if ac.STT == nil || !ac.STT.Enabled {
		return nil
	}
	if slices.Contains(a.Secrets, sttKeyEnv) {
		return nil
	}
	for _, o := range a.OptionalSecrets {
		if o.Name == sttKeyEnv {
			return nil
		}
	}
	return fmt.Errorf("%s: stt is enabled but agent.yaml does not declare %s among its secrets", ConfigFile, sttKeyEnv)
}

// checkSearchKey: a web search provider needs its key among the agent's secrets (agent.yaml
// secrets or optional_secrets), or the runtime would have none.
func checkSearchKey(a *manifest.Agent, ac *agentConfig) error {
	if ac.Web == nil || ac.Web.Search == nil {
		return nil
	}
	key := wire.SearchKeyEnv(ac.Web.Search.Provider)
	if slices.Contains(a.Secrets, key) || slices.ContainsFunc(a.OptionalSecrets, func(o manifest.OptionalSecret) bool { return o.Name == key }) {
		return nil
	}
	return fmt.Errorf("%s: web.search uses %s but agent.yaml does not declare %s among its secrets", ConfigFile, ac.Web.Search.Provider, key)
}

// maxScheduleTurns is the most turns scheduled runs may hold at once.
const maxScheduleTurns = 4

// maxLuauTimeout is the longest luau.timeout (a tool header's own longest, luau.MaxTimeout).
const maxLuauTimeout = 600

// maxChatTurns is the most chat turns limits.chat_turns may allow at once.
const maxChatTurns = 16

// minCompactTokens is the least limits.compact_tokens (the runtime's config.MinCompactTokens).
const minCompactTokens = 100_000

// maxBackgroundLifetime is the longest limits.background_lifetime (the runtime's
// tools.MaxLifetime), in seconds.
const maxBackgroundLifetime = 24 * 3600

func readAgentConfig(dir string) (*agentConfig, error) {
	c := &agentConfig{}
	body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(ConfigFile)))
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", ConfigFile, err)
	}
	if c.Timezone != "" {
		if _, err := time.LoadLocation(c.Timezone); err != nil || c.Timezone == "Local" {
			return nil, fmt.Errorf("%s: timezone %q is not an IANA zone (America/New_York, Europe/Lisbon, UTC)", ConfigFile, c.Timezone)
		}
	}
	for _, g := range c.Luau.Grants {
		if !wire.Capability.MatchString(g) {
			return nil, fmt.Errorf("%s: luau grant %q is not a capability (fs.read:home, fs.write:home[/glob], fs.*:shared, http:<host>, core:<tool>, message:<target>, memory:read|write, kv:read|write, followup:read|write, route:<agent>|route:slack:<target>)", ConfigFile, g)
		}
	}
	for _, s := range c.Luau.HTTPSecrets {
		if s.Env == "NEEDLETAIL_LEARNING_KEY" {
			return nil, fmt.Errorf("%s: owner learning key is reserved", ConfigFile)
		}
		if s.Host == "" || s.Header == "" || !envNameRe.MatchString(s.Env) {
			return nil, fmt.Errorf("%s: http_secrets entries need host, header and an env var name", ConfigFile)
		}
		if !wire.ValidHTTPSecretMethods(s.Methods) {
			return nil, fmt.Errorf("%s: http_secrets %s: methods are %s (upper case), not %v", ConfigFile, s.Host, strings.Join(wire.HTTPMethods, ", "), s.Methods)
		}
		if !wire.ValidWritePaths(s.WritePaths) {
			return nil, fmt.Errorf("%s: http_secrets %s: write_paths are absolute URL paths (/api/items), not %v", ConfigFile, s.Host, s.WritePaths)
		}
	}
	for _, t := range c.Luau.Approve {
		if !luauToolRe.MatchString(t) {
			return nil, fmt.Errorf("%s: luau.approve %q is not a Luau tool's name (<skill>__<tool>)", ConfigFile, t)
		}
	}
	for _, ch := range c.Slack.Listen {
		if ch == "*" && len(c.Slack.Listen) > 1 || ch != "*" && !listenRe.MatchString(ch) {
			return nil, fmt.Errorf("%s: slack.listen is [\"*\"] (every channel the bot is in) or a list of channel ids (C…, G…), not %q", ConfigFile, ch)
		}
	}
	if c.Slack.Commands != nil {
		if _, err := commands.SlackNames(c.Slack.Commands.Prefix, c.Slack.Commands.Names); err != nil {
			return nil, fmt.Errorf("%s: slack.commands: %w", ConfigFile, err)
		}
	}
	for _, b := range c.Slack.RelayBots {
		if !relayRe.MatchString(b) {
			return nil, fmt.Errorf("%s: slack.relay_bots names bots by id (B…, or their user id U…), not %q", ConfigFile, b)
		}
	}
	if a := c.Approvals; a != nil {
		for _, u := range a.Approvers {
			if !userRe.MatchString(u) {
				return nil, fmt.Errorf("%s: approvals.approvers are Slack user ids (U…, W…) within allowed_users, not %q", ConfigFile, u)
			}
		}
		switch {
		case a.Timeout < 0 || a.Timeout > wire.ApprovalsMaxTimeout || a.Timeout > 0 && a.Timeout < wire.ApprovalsMinTimeout:
			return nil, fmt.Errorf("%s: approvals.timeout %d must be seconds, %d to %d (0 or unset: %d, three days)", ConfigFile, a.Timeout,
				wire.ApprovalsMinTimeout, wire.ApprovalsMaxTimeout, wire.ApprovalsDefaultTimeout)
		case a.DeliveryExpiryDays < 0 || a.DeliveryExpiryDays > 30:
			return nil, fmt.Errorf("%s: approvals.delivery_expiry_days %d must be 1 to 30 (0 or unset: 3)", ConfigFile, a.DeliveryExpiryDays)
		case a.PerConversation < 0 || a.PerConversation > 20:
			return nil, fmt.Errorf("%s: approvals.per_conversation %d must be 1 to 20 (0 or unset: 3)", ConfigFile, a.PerConversation)
		case a.PerDay < 0 || a.PerDay > 500:
			return nil, fmt.Errorf("%s: approvals.per_day %d must be 1 to 500 (0 or unset: 20)", ConfigFile, a.PerDay)
		case a.Marked != "" && a.Marked != wire.MarkedStrict && a.Marked != wire.MarkedInternal:
			return nil, fmt.Errorf("%s: approvals.marked is %s or %s (unset: %s), not %q", ConfigFile, wire.MarkedStrict, wire.MarkedInternal, wire.MarkedStrict, a.Marked)
		case a.Screened != "" && a.Screened != wire.ScreenedLimited && a.Screened != wire.ScreenedPlain:
			return nil, fmt.Errorf("%s: approvals.screened is %s or %s (unset: %s), not %q", ConfigFile, wire.ScreenedLimited, wire.ScreenedPlain, wire.ScreenedLimited, a.Screened)
		case a.PlainScreened() && (a.Endorse == nil || !a.Endorse.Filter):
			return nil, fmt.Errorf("%s: approvals.screened: %s takes the entry filter's pass as the whole check, so it needs approvals.endorse.filter", ConfigFile, wire.ScreenedPlain)
		}
		for _, r := range a.Commands {
			if _, err := regexp.Compile(`(?i)` + r.Pattern); err != nil || strings.TrimSpace(r.Pattern) == "" {
				return nil, fmt.Errorf("%s: approvals.commands pattern %q is not a regular expression", ConfigFile, r.Pattern)
			}
		}
		if e := a.Endorse; e != nil {
			switch {
			case strings.TrimSpace(e.Screen) == "":
				return nil, fmt.Errorf("%s: approvals.endorse.screen names the capability that screens (one made from the decide template)", ConfigFile)
			case e.AfterMinutes != 0 && (e.AfterMinutes < wire.EndorseMinAfter || e.AfterMinutes > wire.EndorseMaxAfter):
				return nil, fmt.Errorf("%s: approvals.endorse.after_minutes %d must be %d to %d (0 or unset: 30)", ConfigFile, e.AfterMinutes, wire.EndorseMinAfter, wire.EndorseMaxAfter)
			case e.MaxBytes != 0 && (e.MaxBytes < wire.EndorseMinMaxBytes || e.MaxBytes > wire.EndorseMaxMaxBytes):
				return nil, fmt.Errorf("%s: approvals.endorse.max_bytes %d must be %d to %d (0 or unset: 131072)", ConfigFile, e.MaxBytes, wire.EndorseMinMaxBytes, wire.EndorseMaxMaxBytes)
			case len(e.Context) > wire.FirstPassMaxContext:
				return nil, fmt.Errorf("%s: approvals.endorse.context is %d bytes: at most %d", ConfigFile, len(e.Context), wire.FirstPassMaxContext)
			}
			for _, q := range e.Questions {
				if !slices.Contains(wire.EndorseQuestions, q) {
					return nil, fmt.Errorf("%s: approvals.endorse.questions: %q is not one of the screen's questions (%s)", ConfigFile, q, strings.Join(wire.EndorseQuestions, ", "))
				}
			}
			for _, q := range wire.EndorseRequired {
				if len(e.Questions) > 0 && !slices.Contains(e.Questions, q) {
					return nil, fmt.Errorf("%s: approvals.endorse.questions leaves out %q: %s are always asked (they tell an attack from work)", ConfigFile, q, strings.Join(wire.EndorseRequired, " and "))
				}
			}
			for q, t := range e.Thresholds {
				if !slices.Contains(wire.EndorseQuestions, q) {
					return nil, fmt.Errorf("%s: approvals.endorse.thresholds: %q is not one of the screen's questions (%s)", ConfigFile, q, strings.Join(wire.EndorseQuestions, ", "))
				}
				if t <= 0 || t >= 1 {
					return nil, fmt.Errorf("%s: approvals.endorse.thresholds.%s %v must be a probability above 0 and below 1", ConfigFile, q, t)
				}
			}
		}
		if f := a.FirstPass; f != nil {
			switch {
			case strings.TrimSpace(f.Screen) == "":
				return nil, fmt.Errorf("%s: approvals.first_pass.screen names the capability that screens (one made from the decide template)", ConfigFile)
			case len(f.Tools) == 0:
				return nil, fmt.Errorf("%s: approvals.first_pass.tools names what it may approve (%s)", ConfigFile, strings.Join(wire.FirstPassTools, ", "))
			case len(f.Context) > wire.FirstPassMaxContext:
				return nil, fmt.Errorf("%s: approvals.first_pass.context is %d bytes: at most %d", ConfigFile, len(f.Context), wire.FirstPassMaxContext)
			}
			for _, tool := range f.Tools {
				if !slices.Contains(wire.FirstPassTools, tool) {
					return nil, fmt.Errorf("%s: approvals.first_pass.tools: %q is not one a first pass may approve (%s)", ConfigFile, tool, strings.Join(wire.FirstPassTools, ", "))
				}
			}
			for q, t := range f.Thresholds {
				if !slices.Contains(wire.EndorseQuestions, q) {
					return nil, fmt.Errorf("%s: approvals.first_pass.thresholds: %q is not one of the screen's questions (%s)", ConfigFile, q, strings.Join(wire.EndorseQuestions, ", "))
				}
				if t <= 0 || t >= 1 {
					return nil, fmt.Errorf("%s: approvals.first_pass.thresholds.%s %v must be a probability above 0 and below 1", ConfigFile, q, t)
				}
			}
		}
	}
	if c.Schedules.Turns < 0 || c.Schedules.Turns > maxScheduleTurns {
		return nil, fmt.Errorf("%s: schedules.turns %d must be 1 to %d (0 or unset: the runtime's 1)", ConfigFile, c.Schedules.Turns, maxScheduleTurns)
	}
	if r := c.Memory.Recall; r != nil {
		if r.Max < 0 || r.Max > maxRecallRecords {
			return nil, fmt.Errorf("%s: memory.recall.max %d must be 1 to %d records (0 or unset: the runtime's 5)", ConfigFile, r.Max, maxRecallRecords)
		}
		if r.Budget != 0 && (r.Budget < minRecallBudget || r.Budget > maxRecallBudget) {
			return nil, fmt.Errorf("%s: memory.recall.budget %d must be %d to %d UTF-16 units (0 or unset: the runtime's 1200)", ConfigFile, r.Budget, minRecallBudget, maxRecallBudget)
		}
	}
	if f := c.Files; f != nil && (f.RetentionDays < 0 || f.RetentionDays > maxRetentionDays) {
		return nil, fmt.Errorf("%s: files.retention_days %d must be 1 to %d (0 or unset: 14)", ConfigFile, f.RetentionDays, maxRetentionDays)
	}
	if s := c.STT; s != nil {
		switch {
		case s.Provider != "" && s.Provider != sttProvider:
			return nil, fmt.Errorf("%s: stt.provider %q: the only one is %s", ConfigFile, s.Provider, sttProvider)
		case s.Language != "" && !languageRe.MatchString(s.Language):
			return nil, fmt.Errorf("%s: stt.language %q is an ISO 639-1 or 639-3 code (es, en, spa)", ConfigFile, s.Language)
		case s.Model != "" && !sttModelRe.MatchString(s.Model):
			return nil, fmt.Errorf("%s: stt.model %q is not a model id", ConfigFile, s.Model)
		}
	}
	if l := c.Limits.BackgroundLifetime; l < 0 || l > maxBackgroundLifetime {
		return nil, fmt.Errorf("%s: limits.background_lifetime %d must be seconds, 1 to %d (0 or unset: the runtime's 7200, 2 h)", ConfigFile, l, maxBackgroundLifetime)
	}
	if w := c.Web; w != nil {
		for _, h := range w.TrustedHosts {
			if !wire.ValidTrustedHost(h) {
				return nil, fmt.Errorf("%s: web.trusted_hosts %q must be a lower-case host name (no scheme, port, path, wildcard or IP)", ConfigFile, h)
			}
		}
	}
	if w := c.Web; w != nil && w.Search != nil {
		if wire.SearchKeyEnv(w.Search.Provider) == "" {
			return nil, fmt.Errorf("%s: web.search.provider %q: brave or tavily", ConfigFile, w.Search.Provider)
		}
		if w.Search.MaxResults < 0 || w.Search.MaxResults > wire.MaxSearchResults {
			return nil, fmt.Errorf("%s: web.search.max_results %d must be 1 to %d (0 or unset: 5)", ConfigFile, w.Search.MaxResults, wire.MaxSearchResults)
		}
	}
	if c.Limits.ChatTurns < 0 || c.Limits.ChatTurns > maxChatTurns {
		return nil, fmt.Errorf("%s: limits.chat_turns %d must be 1 to %d (0 or unset: the runtime's 2)", ConfigFile, c.Limits.ChatTurns, maxChatTurns)
	}
	if n := c.Limits.CompactTokens; n != 0 && n < minCompactTokens {
		return nil, fmt.Errorf("%s: limits.compact_tokens %d must be at least %d (0 or unset: the runtime's 200000)", ConfigFile, n, minCompactTokens)
	}
	if c.Luau.Timeout < 0 || c.Luau.Timeout > maxLuauTimeout {
		return nil, fmt.Errorf("%s: luau.timeout %d must be seconds, 1 to %d (0 or unset: the runtime's 30)", ConfigFile, c.Luau.Timeout, maxLuauTimeout)
	}
	return c, nil
}

// scrubConfig is the instance's own scrub rules for the runtime, nil when it has none.
func scrubConfig(inst *instance.Instance) *wire.ScrubConfig {
	kinds := map[string]wire.ScrubKind{}
	for k, s := range inst.ScrubKinds {
		if s.Off || s.MemoryAnywhere {
			kinds[k] = wire.ScrubKind{Off: s.Off, MemoryAnywhere: s.MemoryAnywhere}
		}
	}
	if len(inst.ScrubTokenPrefixes) == 0 && len(inst.ScrubRules) == 0 && len(kinds) == 0 {
		return nil
	}
	c := &wire.ScrubConfig{TokenPrefixes: inst.ScrubTokenPrefixes, Kinds: kinds}
	for _, r := range inst.ScrubRules {
		c.Rules = append(c.Rules, wire.ScrubRule{Kind: r.Kind, Pattern: r.Pattern, Require: r.Require})
	}
	return c
}

// DefaultWriteGrant is the home write every agent's Luau is granted: its own conversation's work
// directory only (work/<conversation>/: the runtime refuses another conversation's). Before
// 2026-10-28 it was the whole home (fs.write:home); an agent whose tools or .luau job scripts write
// elsewhere grants that directory in engine/needletail/config.yaml (fs.write:home/<dir>/**).
const DefaultWriteGrant = "fs.write:home/work/**"

// onCore: a local run routed through the swarm core (engine.local), as for Hermes.
func onCore(a *manifest.Agent, target manifest.Target) bool {
	return target == manifest.Local && a.Engine.Local != nil
}

// renderConfig is needletail.yaml. The model connection resolves as Hermes' does: on the core, the
// core's gateway first and the agent's connection as the fallback; elsewhere the connection alone.
// core is the instance's core as this placement reaches it (manifest.CoreForPlacement): its own
// port or URL, with hooks and MCP through the sidecar's relay.
func renderConfig(a *manifest.Agent, conn instance.Connection, target manifest.Target, core manifest.CoreEndpoints, ac *agentConfig) wire.Config {
	cloud := wire.Endpoint{BaseURL: conn.BaseURL, KeyEnv: conn.Key, Model: a.Engine.Model}
	c := wire.Config{Version: wire.ConfigVersion, Agent: a.ID, Reasoning: a.Limits.Reasoning,
		Limits: wire.Limits{Turns: a.Limits.Turns, CommandTimeout: a.Limits.CommandTimeout, ScriptTimeout: a.Limits.ScriptTimeout, LuauTimeout: ac.Luau.Timeout,
			BackgroundLifetime: ac.Limits.BackgroundLifetime, ChatTurns: ac.Limits.ChatTurns, CompactTokens: ac.Limits.CompactTokens},
		Memory: wire.MemoryConfig{MemoryCharLimit: a.Learning.MemoryCharLimit, UserCharLimit: a.Learning.UserCharLimit, Recall: ac.Memory.Recall}}
	c.Reflection = ac.Reflection
	if len(ac.SkillModels) > 0 {
		c.SkillModels = ac.SkillModels
	}
	c.BackgroundLearning = ac.BackgroundLearning
	c.SkillMaintenance = ac.SkillMaintenance
	c.Model.Primary = cloud
	grants := []string{"fs.read:home", DefaultWriteGrant}
	if onCore(a, target) && !core.NoGateway {
		c.Model.Primary = wire.Endpoint{BaseURL: core.BaseURL, KeyEnv: core.KeyEnv, Model: a.Engine.Local.Model}
		c.Model.Fallbacks = []wire.Endpoint{cloud}
	}
	if onCore(a, target) || core.Remote && a.Engine.Local != nil {
		c.Core = &wire.CoreConfig{MCPURL: core.MCPURL, IngestURL: core.IngestURL, KeyEnv: core.KeyEnv}
		grants = append(grants, "core:msg_*")
	}
	for _, g := range ac.Luau.Grants {
		if !slices.Contains(grants, g) {
			grants = append(grants, g)
		}
	}
	c.Luau = wire.LuauConfig{Grants: grants, HTTPSecrets: ac.Luau.HTTPSecrets, Approve: ac.Luau.Approve}
	c.Timezone = ac.Timezone
	if ac.Slack.Broadcast || len(ac.Slack.Listen) > 0 || len(ac.Slack.RelayBots) > 0 || ac.Slack.Commands != nil {
		c.Slack = &wire.SlackConfig{Broadcast: ac.Slack.Broadcast, Listen: ac.Slack.Listen, RelayBots: ac.Slack.RelayBots, Commands: ac.Slack.Commands}
	}
	c.Approvals = ac.Approvals
	c.Files, c.STT = ac.Files, ac.STT
	if ac.Web != nil && (ac.Web.Search != nil || len(ac.Web.TrustedHosts) > 0) {
		c.Web = ac.Web
	}
	c.Schedules.Turns = ac.Schedules.Turns
	for _, s := range a.Schedules {
		c.Schedules.Repo = append(c.Schedules.Repo, s.ID)
	}
	for _, ch := range a.Channels {
		if ch.Kind == "slack" || ch.Kind == "telegram" { // the gateways the runtime has
			c.Channels = append(c.Channels, ch.Kind)
		}
	}
	return c
}

// scheduleProviders are the API connections a job or a pinned skill may name (needletail.yaml
// model.providers): the agent's own, each one agent.yaml's schedules name and each one
// skill_models names, by their instance names.
func scheduleProviders(a *manifest.Agent, inst *instance.Instance, pins map[string]wire.SkillModel) ([]wire.Provider, error) {
	named := []string{a.Engine.Provider}
	for _, s := range a.Schedules {
		if s.Provider != "" && !slices.Contains(named, s.Provider) {
			named = append(named, s.Provider)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(pins)) {
		if p := pins[k].Provider; p != "" && !slices.Contains(named, p) {
			named = append(named, p)
		}
	}
	out := []wire.Provider{}
	for _, n := range named {
		c, ok := inst.Connection(n)
		if !ok || !c.API() || !c.Models() {
			return nil, fmt.Errorf("a schedule's provider %q is not an API connection of this instance (stormo.yaml connections:)", n)
		}
		out = append(out, wire.Provider{Name: n, BaseURL: c.BaseURL, KeyEnv: c.Key})
	}
	return out, nil
}

// readTree adds every file under dir as <prefix>/<rel>, skipping caches, node_modules and the
// skipped skill dirs (the same walk as Hermes').
func readTree(dir, prefix string, out map[string][]byte, skip []string) error {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if strings.Contains(rel, "__pycache__") || strings.HasSuffix(rel, ".pyc") || strings.HasSuffix(rel, ".DS_Store") || slices.Contains(strings.Split(rel, "/"), "node_modules") {
			return nil
		}
		for _, s := range skip {
			if strings.HasPrefix(rel, s+"/") {
				return nil
			}
		}
		if !d.Type().IsRegular() {
			if info, err := os.Stat(p); err != nil || !info.Mode().IsRegular() {
				return nil
			}
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[prefix+"/"+rel] = body
		return nil
	})
}

// generatedSkills is the skill dirs the build generates (the knowledge files' skills, keyed by
// their path under skills/): each dir holding a SKILL.md among them, else a file's top directory.
// The runtime refuses to change them (needletail.yaml skills.generated).
func generatedSkills(knowledge map[string]string) []string {
	dirs := map[string]bool{}
	for p := range knowledge {
		if strings.HasSuffix(p, "/SKILL.md") {
			dirs[strings.TrimSuffix(p, "/SKILL.md")] = true
		}
	}
	for p := range knowledge {
		covered := false
		for d := range dirs {
			if strings.HasPrefix(p, d+"/") {
				covered = true
			}
		}
		if top, _, ok := strings.Cut(p, "/"); !covered && ok {
			dirs[top] = true
		}
	}
	out := make([]string, 0, len(dirs))
	for d := range dirs {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

// Compile returns the baseline files relative to the engine home. Skills stay in Stormo's form
// (the runtime resolves ${SKILL_DIR} itself). A new engine has no format 0, so there is no legacy
// schedules file to reconcile: schedules come from agent.yaml only.
func (n *Needletail) Compile(a *manifest.Agent, ctx engine.CompileContext) (map[string][]byte, error) {
	if r := a.Limits.Reasoning; r != "" && !slices.Contains(n.Reasoning(), r) {
		return nil, fmt.Errorf("agents/%s: limits.reasoning %q is not a needletail level (%s)", a.ID, r, strings.Join(n.Reasoning(), ", "))
	}
	dir := manifest.AgentDir(ctx.Instance.Root, a.ID)
	files := map[string][]byte{}
	soul, err := os.ReadFile(filepath.Join(dir, "SOUL.md"))
	if err != nil {
		return nil, err
	}
	files["SOUL.md"] = soul
	conn, ok := ctx.Instance.Connection(a.Engine.Provider)
	if !ok {
		return nil, fmt.Errorf("agents/%s: model.provider %q is not a connection of this instance", a.ID, a.Engine.Provider)
	}
	ac, err := readAgentConfig(dir)
	if err != nil {
		return nil, fmt.Errorf("agents/%s: %w", a.ID, err)
	}
	if err := voiceListen(a, ctx.Instance, ac); err != nil {
		return nil, fmt.Errorf("agents/%s: %w", a.ID, err)
	}
	if err := checkSTTKey(a, ac); err != nil {
		return nil, fmt.Errorf("agents/%s: %w", a.ID, err)
	}
	if err := checkSearchKey(a, ac); err != nil {
		return nil, fmt.Errorf("agents/%s: %w", a.ID, err)
	}
	if err := checkFirstPass(a, ac); err != nil {
		return nil, err
	}
	if err := checkEndorse(a, ac); err != nil {
		return nil, fmt.Errorf("agents/%s: %w", a.ID, err)
	}
	rendered := renderConfig(a, conn, ctx.Target, manifest.CoreForPlacement(ctx.Instance, ctx.Target, ctx.Placement), ac)
	if err := checkSkillModels(dir, ac, n.Reasoning()); err != nil {
		return nil, fmt.Errorf("agents/%s: %w", a.ID, err)
	}
	if rendered.Model.Providers, err = scheduleProviders(a, ctx.Instance, ac.SkillModels); err != nil {
		return nil, fmt.Errorf("agents/%s: %w", a.ID, err)
	}
	if rendered.TTS, err = voiceSpeak(a, ctx.Instance); err != nil {
		return nil, fmt.Errorf("agents/%s: %w", a.ID, err)
	}
	rendered.Skills.Generated = generatedSkills(ctx.Knowledge)
	rendered.StateRoot = n.layout.StateRoot
	rendered.Scrub = scrubConfig(ctx.Instance)
	rendered.Web = withWebCapabilities(rendered.Web, a, ctx.Instance, ac)
	cfg, err := yaml.Marshal(rendered)
	if err != nil {
		return nil, err
	}
	files["needletail.yaml"] = append([]byte(fmt.Sprintf("# GENERATED by %s from agents/%s/agent.yaml and %s. Do not edit here.\n", ctx.Instance.Names.Resource, a.ID, ConfigFile)), cfg...)

	if err := readTree(filepath.Join(dir, "skills"), "skills", files, ctx.SkipSkills); err != nil {
		return nil, err
	}
	if err := readTree(filepath.Join(dir, "scripts"), "scripts", files, nil); err != nil {
		return nil, err
	}
	for p, body := range ctx.Knowledge {
		files["skills/"+p] = []byte(body)
	}
	if a.Schedules != nil {
		if files[n.layout.Schedules], err = renderJobs(a.Schedules); err != nil {
			return nil, err
		}
	}
	// Hot-tier seed. Rehydrate merges these with live memory instead of copying them over it.
	files[n.layout.Memory.Memory] = []byte(n.Memory().File(ctx.Seed.Memory))
	files[n.layout.Memory.User] = []byte(n.Memory().File(ctx.Seed.User))
	return files, nil
}

// webTemplate is the bundled capability template whose answers are web pages (a headless browser).
const webTemplate = "browser"

// withWebCapabilities is w with web.capabilities (webCapabilities) for an agent whose entry filter
// judges web content (approvals.endorse.filter): without one there is no screen to judge a
// browser's answer, so nothing is listed and the key never reaches an image that may not know it.
func withWebCapabilities(w *wire.WebConfig, a *manifest.Agent, inst *instance.Instance, ac *agentConfig) *wire.WebConfig {
	if ac == nil || ac.Approvals == nil || ac.Approvals.Endorse == nil || !ac.Approvals.Endorse.Filter {
		return w
	}
	caps := webCapabilities(a, inst)
	if len(caps) == 0 {
		return w
	}
	out := wire.WebConfig{}
	if w != nil {
		out = *w
	}
	out.Capabilities = caps
	return &out
}

// webCapabilities are the agent's granted capabilities made from the browser template: their
// answers are web content (wire.WebConfig.Capabilities).
func webCapabilities(a *manifest.Agent, inst *instance.Instance) []string {
	var out []string
	for _, name := range a.Capabilities {
		if c, ok := inst.CapabilityNamed(name); ok && c.Template == webTemplate {
			out = append(out, name)
		}
	}
	return out
}

// checkEndorse: taint decay's screen is a capability the agent is granted (the core refuses the
// job otherwise, and every marked conversation would stay marked).
func checkEndorse(a *manifest.Agent, ac *agentConfig) error {
	if ac == nil || ac.Approvals == nil || ac.Approvals.Endorse == nil {
		return nil
	}
	if screen := ac.Approvals.Endorse.Screen; !slices.Contains(a.Capabilities, screen) {
		return fmt.Errorf("%s: approvals.endorse.screen %q is not a capability the agent is granted (agent.yaml capabilities:)", ConfigFile, screen)
	}
	return nil
}

// checkFirstPass: the first pass's screen is a capability the agent is granted (otherwise every
// request would wait for it, then go to a person anyway).
func checkFirstPass(a *manifest.Agent, ac *agentConfig) error {
	if ac == nil || ac.Approvals == nil || ac.Approvals.FirstPass == nil {
		return nil
	}
	if screen := ac.Approvals.FirstPass.Screen; !slices.Contains(a.Capabilities, screen) {
		return fmt.Errorf("%s: approvals.first_pass.screen %q is not a capability the agent is granted (agent.yaml capabilities:)", ConfigFile, screen)
	}
	return nil
}

// skillModelRe is a model name skill_models may give (a connection's or the core's).
var skillModelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)

// checkSkillModels checks skill_models: each key a skill of the agent (its directory under skills/,
// or that directory's last part), with a model, and a reasoning among the engine's levels.
func checkSkillModels(dir string, ac *agentConfig, levels []string) error {
	if len(ac.SkillModels) == 0 {
		return nil
	}
	have := map[string]bool{}
	root := filepath.Join(dir, "skills")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "SKILL.md" {
			rel, _ := filepath.Rel(root, filepath.Dir(p))
			rel = filepath.ToSlash(rel)
			have[rel], have[path.Base(rel)] = true, true
		}
		return nil
	})
	for _, k := range slices.Sorted(maps.Keys(ac.SkillModels)) {
		m := ac.SkillModels[k]
		switch {
		case !have[k]:
			return fmt.Errorf("%s: skill_models: %q is not one of the agent's skills (its directory under skills/, or its last part)", ConfigFile, k)
		case !skillModelRe.MatchString(m.Model):
			return fmt.Errorf("%s: skill_models.%s: model is required (the connection's name for it)", ConfigFile, k)
		case m.Local != "" && !skillModelRe.MatchString(m.Local):
			return fmt.Errorf("%s: skill_models.%s: local %q is not a model name", ConfigFile, k, m.Local)
		case m.Reasoning != "" && !slices.Contains(levels, m.Reasoning):
			return fmt.Errorf("%s: skill_models.%s: reasoning %q is not a needletail level (%s)", ConfigFile, k, m.Reasoning, strings.Join(levels, ", "))
		}
	}
	return nil
}
