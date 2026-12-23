// Package manifest loads and validates an instance's units and agents (units/<u>/unit.yaml,
// agents/<id>/agent.yaml), and applies optional secrets.
package manifest

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/camfinc/stormo/pkg/env"
	"github.com/camfinc/stormo/pkg/instance"
	"go.yaml.in/yaml/v3"
)

// Target is where an agent runs; it picks channel overrides and the secrets overlay.
type Target string

const (
	AWS   Target = "aws"
	Local Target = "local"
)

// Scope of a learning or knowledge entry.
type Scope string

const (
	ScopeAgent Scope = "agent"
	ScopeUnit  Scope = "unit"
	ScopeGroup Scope = "group"
)

// SlackSettings are the per-target, non-secret channel settings.
type SlackSettings struct {
	// Who may talk to the bot (others must be paired): Slack Member IDs, or Telegram numeric user ids.
	AllowedUsers []string `json:"allowed_users,omitempty"`
	// Anyone on the platform may talk to the bot. Overrides allowed_users.
	AllowAllUsers *bool `json:"allow_all_users,omitempty"`
	// Channel / chat id for cron and scheduled deliveries.
	HomeChannel     string `json:"home_channel,omitempty"`
	HomeChannelName string `json:"home_channel_name,omitempty"`
	// Slack only. Messages from other bots: none | mentions | all.
	AllowBots string `json:"allow_bots,omitempty"`
	// WhatsApp only. Group chats (ids …@g.us) the agent answers in, when a message mentions it or
	// replies to one of its messages; allowed_users still decides whom it takes instructions from.
	AllowedGroups []string `json:"allowed_groups,omitempty"`
	// WhatsApp only. Groups of allowed_groups whose every member counts as one of allowed_users
	// there: their words are an allowed person's in that group, never in a DM. Only groups of the
	// owner's own people (membership is whatever WhatsApp says).
	TrustedGroups []string `json:"trusted_groups,omitempty"`
}

// Channel is one messaging platform an agent is reachable on.
type Channel struct {
	Kind string `json:"kind"`
	SlackSettings
	// Slack only. This agent's app registers the engine's native slash commands; at most one agent
	// per workspace sets it (command names are workspace-wide).
	SlashCommands *bool `json:"slash_commands,omitempty"`
	// Overrides used when running locally (e.g. a dev workspace with different ids).
	Local *SlackSettings `json:"local,omitempty"`
}

// AllowBots are the values of a slack channel's allow_bots.
var AllowBots = []string{"none", "mentions", "all"}

// ChannelSecrets are the secret names each channel kind needs declared.
var ChannelSecrets = map[string][]string{
	"slack":    {"SLACK_BOT_TOKEN", "SLACK_APP_TOKEN"},
	"telegram": {"TELEGRAM_BOT_TOKEN"},
	"whatsapp": {},
}

// CoreEndpoints are the swarm core's addresses as local agent containers see it. Each agent
// authenticates with its own key, a local-only secret (never pushed to AWS).
type CoreEndpoints struct {
	KeyEnv, URL, BaseURL, IngestURL, MCPURL string
	// NoGateway: the ChatGPT subscription is not for this placement (it stays on local cores).
	NoGateway bool
	// Remote: an AWS agent linked to a core (the instance names one for the remote placement).
	Remote bool
}

// CoreAt is the core on a host port: it runs on the host (it drives the local compose projects),
// so containers reach it at host.docker.internal. Each instance's core has its own port.
func CoreAt(port int) CoreEndpoints {
	return coreAtURL(fmt.Sprintf("http://host.docker.internal:%d", port))
}

func coreAtURL(u string) CoreEndpoints {
	return CoreEndpoints{
		KeyEnv:  "SWARM_CORE_KEY",
		URL:     u,
		BaseURL: u + "/v1",
		// An engine's hooks post to IngestURL/<engine kind>, signed with the agent's core key
		// (docs/core.md §2).
		IngestURL: u + "/ingest",
		// The core's MCP server: the agent message bus and shared-space coordination (docs/core.md §4, §5).
		MCPURL: u + "/mcp",
	}
}

// CoreFor is the instance's core as agents in a placement reach it: core.urls[target], else
// core.url, else the local core on its port (docs/remote-core.md §2).
//
// The model gateway (BaseURL) is called directly; hooks and MCP go to the agent's sidecar relay
// (RelayURL), which forwards them to URL and holds them while the core is away (pkg/link).
func CoreFor(inst *instance.Instance, target Target) CoreEndpoints {
	return CoreForPlacement(inst, target, "")
}

// CoreForPlacement is CoreFor for a named placement (instance placements:): its own core.urls
// entry, no ChatGPT gateway outside local, and ECS linked only when the instance names a core
// for it (core.urls.remote, or aws).
func CoreForPlacement(inst *instance.Instance, target Target, placement string) CoreEndpoints {
	if placement == "" {
		placement = "local"
		if target == AWS {
			placement = "remote"
		}
	}
	// The local port only when no URL names the core: a runner host never claims one.
	u := inst.CoreURLFor(placement)
	if u == "" && placement == "remote" {
		u = inst.CoreURLFor("aws")
	}
	var e CoreEndpoints
	if u != "" {
		e = coreAtURL(u)
	} else {
		e = CoreAt(inst.CorePort())
	}
	relay := RelayURL(target)
	e.IngestURL, e.MCPURL = relay+"/ingest", relay+"/mcp"
	if p, ok := inst.PlacementNamed(placement); ok && p.Kind != instance.PlacementLocal {
		e.NoGateway = true
	}
	if target == AWS {
		e.Remote = inst.CoreURLs["remote"] != "" || inst.CoreURLs["aws"] != "" || inst.CoreURL != ""
	}
	return e
}

// RelayURL is the agent's sidecar relay as its engine reaches it: the nap service by name in a
// local compose project, localhost in an ECS task (one network namespace).
func RelayURL(target Target) string {
	if target == Local {
		return "http://nap:18690"
	}
	return "http://localhost:18690"
}

// Core is the core on the default port; its KeyEnv is the same for every instance.
var Core = CoreAt(18600)

// OptionalSecret is a secret the agent can run without; when absent, what it gates is left out.
type OptionalSecret struct {
	Name    string   `json:"name"`
	Skills  []string `json:"skills"`
	Actions []string `json:"actions"`
}

// Persona is the agent's look: `path` inside this instance, or inside sibling repo `repo`.
type Persona struct {
	Repo string `json:"repo,omitempty"`
	Path string `json:"path"`
}

// EngineLocal routes a local run through the swarm core's model gateway, keeping the AWS model as
// its fallback. Never compiled into the AWS baseline.
type EngineLocal struct {
	Via   string `json:"via"`
	Model string `json:"model"`
	// Connection is the ChatGPT sign-in the core serves it with (model.local.connection); empty is
	// the core's original one.
	Connection string `json:"connection,omitempty"`
}

// ConnectionName is the connection the local route uses.
func (l EngineLocal) ConnectionName() string { return or(l.Connection, "chatgpt") }

type EngineSpec struct {
	Kind     string       `json:"kind"`
	Version  string       `json:"version"`
	ImageTag string       `json:"image_tag,omitempty"`
	Model    string       `json:"model"`
	Provider string       `json:"provider"`
	Local    *EngineLocal `json:"local,omitempty"`
}

type State struct {
	Name string `json:"name"`
	Env  string `json:"env"`
}

// Limits bound the agent's work; zero leaves the engine's own setting.
type Limits struct {
	// Turns is the most tool-calling steps one turn may take.
	Turns int `json:"turns,omitempty"`
	// Reasoning is the model's reasoning effort (the engine maps it: low, medium, high, max, …).
	Reasoning string `json:"reasoning,omitempty"`
	// CommandTimeout bounds one terminal command, ScriptTimeout one scheduled script (seconds).
	CommandTimeout int `json:"command_timeout,omitempty"`
	ScriptTimeout  int `json:"script_timeout,omitempty"`
}

// Schedule is one of the agent's scheduled jobs (agent.yaml schedules:). The engine renders it into
// its own scheduler's file and keeps run state (last and next run, failures) itself.
type Schedule struct {
	// ID is stable: the engine's run state follows it across restarts.
	ID   string `json:"id" yaml:"id"`
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
	// Every is an interval (120m, 2h, 1d); Cron a cron expression; At one time (RFC 3339, with
	// its offset): the job runs once then and completes. Exactly one is set.
	Every string `json:"every,omitempty" yaml:"every,omitempty"`
	Cron  string `json:"cron,omitempty" yaml:"cron,omitempty"`
	At    string `json:"at,omitempty" yaml:"at,omitempty"`
	// Prompt is the turn the agent runs, with Skills loaded. Script is a file in the agent's
	// scripts/ that runs first (its output is the turn's context) or, with Agent false, alone.
	Prompt string   `json:"prompt,omitempty" yaml:"prompt,omitempty"`
	Skills []string `json:"skills,omitempty" yaml:"skills,omitempty"`
	Script string   `json:"script,omitempty" yaml:"script,omitempty"`
	// Args are the arguments Script and Monitor get each run (argv; a .luau script's nt.args).
	Args  []string `json:"args,omitempty" yaml:"args,omitempty"`
	Agent bool     `json:"agent" yaml:"agent"`
	// Monitor is a script in scripts/ that decides whether the job needs to run at all.
	Monitor string `json:"monitor,omitempty" yaml:"monitor,omitempty"`
	// Model and Provider override the agent's model for this job.
	Model    string `json:"model,omitempty" yaml:"model,omitempty"`
	Provider string `json:"provider,omitempty" yaml:"provider,omitempty"`
	// Tools limits the toolsets the job may use (engine names); empty is the agent's own.
	Tools []string `json:"tools,omitempty" yaml:"tools,omitempty"`
	// Deliver is where the result goes (a channel kind, or home); OnFailure where a failure goes.
	Deliver   string `json:"deliver,omitempty" yaml:"deliver,omitempty"`
	OnFailure string `json:"on_failure,omitempty" yaml:"on_failure,omitempty"`
	Enabled   bool   `json:"enabled" yaml:"enabled"`
	// Note says why (a paused job's reason).
	Note string `json:"note,omitempty" yaml:"note,omitempty"`
	// Times stops the job after that many runs (0: no limit).
	Times int `json:"times,omitempty" yaml:"times,omitempty"`
	// Rechecks lets a run of this job set up to that many one-time rechecks of its own (0: none,
	// at most MaxRechecks): the owner's opt-in to a scheduled run planning a later check.
	Rechecks int `json:"rechecks,omitempty" yaml:"rechecks,omitempty"`
	// Done is a live job that finished (state completed), read from the engine's jobs; never
	// written to agent.yaml.
	Done bool `json:"-" yaml:"-"`
	// Steered is a live job that picks its own dates (needletail's goal): runtime state, never
	// proposed for agent.yaml.
	Steered bool `json:"-" yaml:"-"`
}

// Minutes is an interval schedule's length, 0 for a cron one.
func (s Schedule) Minutes() int {
	m := everyRe.FindStringSubmatch(s.Every)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n * map[string]int{"m": 1, "h": 60, "d": 1440}[m[2]]
}

var (
	everyRe      = regexp.MustCompile(`^([1-9][0-9]*)([mhd])$`)
	scheduleIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	cronRe       = regexp.MustCompile(`^\S+( \S+){4}$`)
)

// Format is the newest agent.yaml format this stormo reads (docs/agent-standard.md). Format 0 is
// the original layout (engine.model, learning.*_char_limit), still read.
const Format = 1

type Learning struct {
	// The hot-memory budgets (memory.agent and memory.user; format 0: learning.*_char_limit).
	MemoryCharLimit    int     `json:"memory_char_limit"`
	UserCharLimit      int     `json:"user_char_limit"`
	SeedFill           float64 `json:"seed_fill"`
	NapIntervalSeconds int     `json:"nap_interval_seconds"`
	// AutoReview: the core's review may approve this agent's proposals on its own (default true;
	// learning.auto_review: false sends all of them to a person, e.g. a client-facing agent).
	AutoReview bool `json:"auto_review"`
}

type Deploy struct {
	Launch              string `json:"launch"`
	Registry            string `json:"registry"`
	CPU                 int    `json:"cpu"`
	Memory              int    `json:"memory"`
	EphemeralStorageGiB int    `json:"ephemeral_storage_gib"`
	SecretID            string `json:"secret_id"`
}

// Agent is a validated agents/<id>/agent.yaml with defaults filled.
type Agent struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Unit    string   `json:"unit"`
	Role    string   `json:"role"`
	Persona *Persona `json:"persona,omitempty"`
	// Voice is how the agent speaks and listens (voice:); nil: no voice.
	Voice *Voice `json:"voice,omitempty"`
	// Returns: its requests from a person's conversation come back to that person (bus.returns);
	// nil: off.
	Returns         *Returns         `json:"returns,omitempty"`
	Engine          EngineSpec       `json:"engine"`
	Channels        []Channel        `json:"channels"`
	Secrets         []string         `json:"secrets"`
	OptionalSecrets []OptionalSecret `json:"optional_secrets"`
	Actions         []string         `json:"actions"`
	// Capabilities the core may run for this agent (instance capabilities:).
	Capabilities []string `json:"capabilities,omitempty"`
	// Non-secret settings exported to the agent's container as-is; never a credential.
	Env      *env.Env `json:"env"`
	State    []State  `json:"state"`
	Learning Learning `json:"learning"`
	Deploy   Deploy   `json:"deploy"`
	Limits   Limits   `json:"limits"`
	// Schedules are the agent's scheduled jobs; nil when the manifest has no schedules: (format 0
	// keeps them in the engine's own file).
	Schedules []Schedule `json:"schedules,omitempty"`
	// Tables are the agent's shared tables, which the core keeps (tables:, docs/tables.md); nil:
	// none.
	Tables []Table `json:"tables,omitempty"`
	// Format is the file's agent.yaml format (0 when it does not say); Legacy lists the format-0
	// keys it still uses, for `check` to point at.
	Format int      `json:"format"`
	Legacy []string `json:"legacy,omitempty"`
}

// Unit is units/<id>/unit.yaml.
type Unit struct {
	ID          string `json:"id" yaml:"id"`
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description" yaml:"description"`
}

// Error is a manifest validation failure.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func req(cond bool, format string, a ...any) error {
	if cond {
		return nil
	}
	return &Error{fmt.Sprintf(format, a...)}
}

var (
	slugRe    = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	envNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	credRe    = regexp.MustCompile(`(TOKEN|KEY|SECRET|PASSWORD)$`)
	memberRe  = regexp.MustCompile(`^[UW][A-Z0-9]{6,}$`)
	numericRe = regexp.MustCompile(`^\d+$`)
	groupRe   = regexp.MustCompile(`^[0-9]+(-[0-9]+)?@g\.us$`)
)

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// UnitIDs lists units/<id>/ directories that hold a unit.yaml, sorted.
func UnitIDs(root string) []string { return idsWith(filepath.Join(root, "units"), "unit.yaml") }

// AgentIDs lists agents/<id>/ directories that hold an agent.yaml, sorted.
func AgentIDs(root string) []string { return idsWith(filepath.Join(root, "agents"), "agent.yaml") }

func idsWith(dir, file string) []string {
	entries, _ := os.ReadDir(dir)
	out := []string{}
	for _, e := range entries {
		if exists(filepath.Join(dir, e.Name(), file)) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// AgentDir is agents/<id> of the instance at root.
func AgentDir(root, id string) string { return filepath.Join(root, "agents", id) }

// DataDir is agents/<id>/data: what the agent has accumulated running (its nap store, its own
// secret values, its rendered env). Part of the agent's folder, never of git.
func DataDir(root, id string) string { return filepath.Join(AgentDir(root, id), "data") }

// EnsureDataDir creates DataDir with a .gitignore that keeps all of it out of git.
func EnsureDataDir(root, id string) (string, error) {
	dir := DataDir(root, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	ignore := filepath.Join(dir, ".gitignore")
	if _, err := os.Stat(ignore); os.IsNotExist(err) {
		if err := os.WriteFile(ignore, []byte("# The agent's data: naps, secret values, env. Never committed.\n*\n"), 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// LoadUnit reads units/<id>/unit.yaml.
func LoadUnit(root, id string) (*Unit, error) {
	body, err := os.ReadFile(filepath.Join(root, "units", id, "unit.yaml"))
	if err != nil {
		return nil, err
	}
	var u Unit
	if err := yaml.Unmarshal(body, &u); err != nil {
		return nil, fmt.Errorf("units/%s/unit.yaml: %w", id, err)
	}
	if err := req(u.ID == id, `units/%s/unit.yaml: id must be "%s"`, id, id); err != nil {
		return nil, err
	}
	return &u, nil
}

// LocalOnlySecrets are secret names an agent needs only when running locally.
func LocalOnlySecrets(engine EngineSpec) []string {
	if engine.Local != nil && engine.Local.Via == "core" {
		return []string{Core.KeyEnv}
	}
	return nil
}

// raw mirrors agent.yaml loosely so validation can report what is wrong instead of a decode error.
type raw struct {
	Format  any `yaml:"format"`
	ID      any `yaml:"id"`
	Name    any `yaml:"name"`
	Unit    any `yaml:"unit"`
	Role    any `yaml:"role"`
	Persona *struct {
		Repo string `yaml:"repo"`
		Path string `yaml:"path"`
	} `yaml:"persona"`
	Engine *struct {
		Kind     any `yaml:"kind"`
		Version  any `yaml:"version"`
		ImageTag any `yaml:"image_tag"`
		Model    any `yaml:"model"`
		Provider any `yaml:"provider"`
		Local    *struct {
			Via   any `yaml:"via"`
			Model any `yaml:"model"`
		} `yaml:"local"`
	} `yaml:"engine"`
	Model *struct {
		Name     any `yaml:"name"`
		Provider any `yaml:"provider"`
		Local    *struct {
			Via        any `yaml:"via"`
			Name       any `yaml:"name"`
			Connection any `yaml:"connection"`
		} `yaml:"local"`
	} `yaml:"model"`
	Memory          map[string]any   `yaml:"memory"`
	Limits          map[string]any   `yaml:"limits"`
	Schedules       []map[string]any `yaml:"schedules"`
	Channels        []map[string]any `yaml:"channels"`
	Secrets         []any            `yaml:"secrets"`
	OptionalSecrets []map[string]any `yaml:"optional_secrets"`
	Actions         []any            `yaml:"actions"`
	Capabilities    []any            `yaml:"capabilities"`
	Env             yaml.Node        `yaml:"env"`
	State           []State          `yaml:"state"`
	Learning        map[string]any   `yaml:"learning"`
	Deploy          map[string]any   `yaml:"deploy"`
	Voice           map[string]any   `yaml:"voice"`
	Bus             map[string]any   `yaml:"bus"`
	Tables          yaml.Node        `yaml:"tables"`
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}

func strs(v []any) []string {
	out := make([]string, 0, len(v))
	for _, x := range v {
		out = append(out, str(x))
	}
	return out
}

func anyStrs(v any) []string {
	if l, ok := v.([]any); ok {
		return strs(l)
	}
	return nil
}

func optBool(v any, ok *bool) *bool {
	if v == nil {
		return nil
	}
	b, isBool := v.(bool)
	if !isBool {
		*ok = false
		return nil
	}
	return &b
}

func settings(m map[string]any, okBools *bool) SlackSettings {
	return SlackSettings{
		AllowedUsers:    anyStrs(m["allowed_users"]),
		AllowAllUsers:   optBool(m["allow_all_users"], okBools),
		HomeChannel:     str(m["home_channel"]),
		HomeChannelName: str(m["home_channel_name"]),
		AllowBots:       str(m["allow_bots"]),
		AllowedGroups:   anyStrs(m["allowed_groups"]),
		TrustedGroups:   anyStrs(m["trusted_groups"]),
	}
}

// Load parses and validates agents/<id>/agent.yaml of the instance at root, with secretPrefix
// (stormo.yaml names.secret) as the default Secrets Manager id prefix.
func Load(root, id, secretPrefix string) (*Agent, error) {
	path := filepath.Join(AgentDir(root, id), "agent.yaml")
	if err := req(exists(path), "no manifest at %s", path); err != nil {
		return nil, err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(root, id, secretPrefix, body)
}

// Parse validates body as agents/<id>/agent.yaml of the instance at root, whatever the file on
// disk holds: what a proposed edit would load as (pkg/config validates with it before writing).
func Parse(root, id, secretPrefix string, body []byte) (*Agent, error) {
	where := fmt.Sprintf("agents/%s/agent.yaml", id)
	var m raw
	if err := yaml.Unmarshal(body, &m); err != nil {
		return nil, &Error{fmt.Sprintf("%s: %v", where, err)}
	}
	mid, unit := str(m.ID), str(m.Unit)
	checks := []error{
		req(mid == id, `%s: id must equal directory name "%s"`, where, id),
		req(slugRe.MatchString(mid), "%s: id must be a lowercase slug", where),
		req(str(m.Name) != "", "%s: name is required", where),
		req(unit != "" && unit != "group", `%s: unit is required and cannot be "group"`, where),
	}
	for _, e := range checks {
		if e != nil {
			return nil, e
		}
	}
	if err := req(slices.Contains(UnitIDs(root), unit), `%s: unknown unit "%s" (see units/)`, where, unit); err != nil {
		return nil, err
	}
	format, legacy, err := formatOf(m, where)
	if err != nil {
		return nil, err
	}
	model, err := modelOf(m, where)
	if err != nil {
		return nil, err
	}
	if err := req(m.Engine != nil && str(m.Engine.Kind) != "" && str(m.Engine.Version) != "" && model.name != "", "%s: engine.kind, engine.version and model.name are required", where); err != nil {
		return nil, err
	}
	if err := req(exists(filepath.Join(AgentDir(root, id), "SOUL.md")), "%s: SOUL.md is missing", where); err != nil {
		return nil, err
	}
	engine := EngineSpec{Kind: str(m.Engine.Kind), Version: str(m.Engine.Version), ImageTag: str(m.Engine.ImageTag), Model: model.name, Provider: or(model.provider, "openrouter"), Local: model.local}

	actions := strs(m.Actions)
	for _, a := range actions {
		au := strings.SplitN(a, ".", 2)[0]
		if err := req(au == unit || au == "group", `%s: action "%s" belongs to unit "%s", not "%s"`, where, a, au, unit); err != nil {
			return nil, err
		}
	}
	capabilities := strs(m.Capabilities)
	for _, c := range capabilities {
		if err := req(instance.CapabilityName.MatchString(c), `%s: capability "%s" is lowercase words joined by dots`, where, c); err != nil {
			return nil, err
		}
	}
	secrets := strs(m.Secrets)
	for _, s := range secrets {
		if err := req(envNameRe.MatchString(s), `%s: secret "%s" must be an env var NAME`, where, s); err != nil {
			return nil, err
		}
	}
	optional := []OptionalSecret{}
	for _, o := range m.OptionalSecrets {
		name := str(o["name"])
		if err := req(envNameRe.MatchString(name), "%s: optional_secrets entries need an env var NAME (name: ...)", where); err != nil {
			return nil, err
		}
		optional = append(optional, OptionalSecret{Name: name, Skills: orEmpty(anyStrs(o["skills"])), Actions: orEmpty(anyStrs(o["actions"]))})
	}
	for _, o := range optional {
		if err := req(!slices.Contains(secrets, o.Name), "%s: %s is under both secrets: and optional_secrets:", where, o.Name); err != nil {
			return nil, err
		}
		n := 0
		for _, x := range optional {
			if x.Name == o.Name {
				n++
			}
		}
		if err := req(n == 1, "%s: optional secret %s is listed twice", where, o.Name); err != nil {
			return nil, err
		}
		for _, sk := range o.Skills {
			if err := req(exists(filepath.Join(AgentDir(root, id), "skills", sk, "SKILL.md")), `%s: optional secret %s gates skill "%s", which is not in agents/%s/skills/`, where, o.Name, sk, id); err != nil {
				return nil, err
			}
		}
		for _, a := range o.Actions {
			if err := req(slices.Contains(actions, a), `%s: optional secret %s gates action "%s", which is not under actions:`, where, o.Name, a); err != nil {
				return nil, err
			}
		}
	}
	declared := func(n string) bool {
		return slices.Contains(secrets, n) || slices.ContainsFunc(optional, func(o OptionalSecret) bool { return o.Name == n })
	}
	for _, s := range LocalOnlySecrets(engine) {
		if err := req(!declared(s), "%s: %s is local-only (engine.local); do not declare it under secrets:", where, s); err != nil {
			return nil, err
		}
	}

	envs := env.New()
	isMap := m.Env.Kind == yaml.MappingNode
	if err := req(m.Env.Kind == 0 || isMap || m.Env.Tag == "!!null", "%s: env must be a map of NAME: value", where); err != nil {
		return nil, err
	}
	for i := 0; isMap && i+1 < len(m.Env.Content); i += 2 {
		k, vn := m.Env.Content[i].Value, m.Env.Content[i+1]
		if err := req(envNameRe.MatchString(k), `%s: env key "%s" must be an env var NAME`, where, k); err != nil {
			return nil, err
		}
		if err := req(!credRe.MatchString(k), "%s: env %s looks like a credential; put its NAME under secrets: instead", where, k); err != nil {
			return nil, err
		}
		if err := req(!declared(k), "%s: %s is a secret; it cannot also have a value under env:", where, k); err != nil {
			return nil, err
		}
		if err := req(!slices.ContainsFunc(m.State, func(s State) bool { return s.Env == k }), "%s: %s is set by state:; do not repeat it under env:", where, k); err != nil {
			return nil, err
		}
		scalar := vn.Kind == yaml.ScalarNode && (vn.Tag == "!!str" || vn.Tag == "!!int" || vn.Tag == "!!float" || vn.Tag == "!!bool")
		if err := req(scalar, "%s: env %s must be a string, number or boolean", where, k); err != nil {
			return nil, err
		}
		envs.Set(k, vn.Value)
	}

	channels := []Channel{}
	for _, c := range m.Channels {
		kind := str(c["kind"])
		needs, known := ChannelSecrets[kind]
		if err := req(known, `%s: unknown channel kind "%s" (known: slack, telegram, whatsapp)`, where, kind); err != nil {
			return nil, err
		}
		for _, n := range needs {
			if err := req(declared(n), "%s: channel %s needs secret %s under secrets: or optional_secrets:", where, kind, n); err != nil {
				return nil, err
			}
		}
		okBools := true
		ch := Channel{Kind: kind, SlackSettings: settings(c, &okBools)}
		if l, ok := c["local"].(map[string]any); ok {
			s := settings(l, &okBools)
			ch.Local = &s
		}
		users := append([]string{}, ch.AllowedUsers...)
		if ch.Local != nil {
			users = append(users, ch.Local.AllowedUsers...)
		}
		for _, u := range users {
			if kind == "slack" {
				if err := req(memberRe.MatchString(u), `%s: slack allowed_users entry "%s" is not a Member ID (U…)`, where, u); err != nil {
					return nil, err
				}
			} else if kind == "whatsapp" {
				if err := req(regexp.MustCompile(`^\+?[1-9][0-9]{6,14}$`).MatchString(u), `%s: WhatsApp allowed_users entry "%s" must be an international phone number`, where, u); err != nil {
					return nil, err
				}
			} else if err := req(numericRe.MatchString(u), `%s: telegram allowed_users entry "%s" is not a numeric user id`, where, u); err != nil {
				return nil, err
			}
		}
		groups := append([]string{}, ch.AllowedGroups...)
		if ch.Local != nil {
			groups = append(groups, ch.Local.AllowedGroups...)
		}
		for _, g := range groups {
			if err := req(kind == "whatsapp", "%s: allowed_groups is whatsapp-only", where); err != nil {
				return nil, err
			}
			if err := req(groupRe.MatchString(g), `%s: WhatsApp allowed_groups entry "%s" must be a group id (…@g.us)`, where, g); err != nil {
				return nil, err
			}
		}
		trusted := append([]string{}, ch.TrustedGroups...)
		if ch.Local != nil {
			trusted = append(trusted, ch.Local.TrustedGroups...)
		}
		for _, g := range trusted {
			if err := req(kind == "whatsapp", "%s: trusted_groups is whatsapp-only", where); err != nil {
				return nil, err
			}
			if err := req(slices.Contains(groups, g), `%s: WhatsApp trusted_groups entry "%s" must also be in allowed_groups`, where, g); err != nil {
				return nil, err
			}
		}
		if ch.AllowBots != "" {
			if err := req(kind == "slack" && slices.Contains(AllowBots, ch.AllowBots), "%s: allow_bots is slack-only and must be none|mentions|all", where); err != nil {
				return nil, err
			}
		}
		if err := req(okBools, "%s: allow_all_users must be true or false", where); err != nil {
			return nil, err
		}
		if v, set := c["slash_commands"]; set && v != nil {
			b, isBool := v.(bool)
			if err := req(kind == "slack" && isBool, "%s: slash_commands is slack-only and must be true or false", where); err != nil {
				return nil, err
			}
			ch.SlashCommands = &b
		}
		channels = append(channels, ch)
	}

	learning := Learning{MemoryCharLimit: 2200, UserCharLimit: 1375, SeedFill: 0.6, NapIntervalSeconds: 900, AutoReview: true}
	for _, b := range []struct {
		now, old string
		dst      *int
	}{{"agent", "memory_char_limit", &learning.MemoryCharLimit}, {"user", "user_char_limit", &learning.UserCharLimit}} {
		v, ok := num(m.Memory[b.now])
		if ov, old := num(m.Learning[b.old]); old {
			if err := req(!ok, "%s: memory.%s and learning.%s are the same budget; keep memory.%s", where, b.now, b.old, b.now); err != nil {
				return nil, err
			}
			v, ok = ov, true
		}
		if ok {
			if err := req(v > 0 && v == math.Trunc(v), "%s: memory.%s must be a positive number of characters", where, b.now); err != nil {
				return nil, err
			}
			*b.dst = int(v)
		}
	}
	limits, err := limitsOf(m, where)
	if err != nil {
		return nil, err
	}
	schedules, err := schedulesOf(m, root, id, where)
	if err != nil {
		return nil, err
	}
	returns, err := returnsOf(m, where)
	if err != nil {
		return nil, err
	}
	voice, err := voiceOf(m, where)
	if err != nil {
		return nil, err
	}
	if v, ok := num(m.Learning["seed_fill"]); ok {
		learning.SeedFill = v
	}
	if v, ok := num(m.Learning["nap_interval_seconds"]); ok {
		learning.NapIntervalSeconds = int(v)
	}
	if v, ok := m.Learning["auto_review"]; ok {
		b, isBool := v.(bool)
		if err := req(isBool, "%s: learning.auto_review is true or false", where); err != nil {
			return nil, err
		}
		learning.AutoReview = b
	}
	deploy := Deploy{Launch: "fargate", Registry: "ghcr", CPU: 1024, Memory: 2048, EphemeralStorageGiB: 30, SecretID: secretPrefix + "/" + id}
	if v := str(m.Deploy["launch"]); v != "" {
		deploy.Launch = v
	}
	if v := str(m.Deploy["registry"]); v != "" {
		deploy.Registry = v
	}
	if v, ok := num(m.Deploy["cpu"]); ok {
		deploy.CPU = int(v)
	}
	if v, ok := num(m.Deploy["memory"]); ok {
		deploy.Memory = int(v)
	}
	if v, ok := num(m.Deploy["ephemeral_storage_gib"]); ok {
		deploy.EphemeralStorageGiB = int(v)
	}
	if v := str(m.Deploy["secret_id"]); v != "" {
		deploy.SecretID = v
	}
	var persona *Persona
	if m.Persona != nil {
		persona = &Persona{Repo: m.Persona.Repo, Path: m.Persona.Path}
	}
	state := m.State
	if state == nil {
		state = []State{}
	}
	tables, err := TablesOf(&m.Tables, where)
	if err != nil {
		return nil, err
	}
	return &Agent{
		ID: mid, Name: str(m.Name), Unit: unit, Role: str(m.Role), Persona: persona, Voice: voice, Returns: returns, Engine: engine,
		Channels: channels, Secrets: secrets, OptionalSecrets: optional, Actions: actions, Capabilities: capabilities, Env: envs,
		State: state, Learning: learning, Deploy: deploy, Limits: limits, Schedules: schedules, Tables: tables, Format: format, Legacy: legacy,
	}, nil
}

// formatOf is the file's format and the format-0 keys it uses; format 1 refuses them.
func formatOf(m raw, where string) (int, []string, error) {
	format := 0
	if m.Format != nil {
		v, ok := num(m.Format)
		if err := req(ok && v == math.Trunc(v) && v >= 0, "%s: format must be a whole number", where); err != nil {
			return 0, nil, err
		}
		if err := req(int(v) <= Format, "%s: format %d is newer than this stormo reads (%d); update stormo", where, int(v), Format); err != nil {
			return 0, nil, err
		}
		format = int(v)
	}
	legacy := []string{}
	if m.Engine != nil {
		for _, k := range []struct {
			set  bool
			name string
		}{{m.Engine.Model != nil, "engine.model"}, {m.Engine.Provider != nil, "engine.provider"}, {m.Engine.Local != nil, "engine.local"}} {
			if k.set {
				legacy = append(legacy, k.name)
			}
		}
	}
	for _, k := range []string{"memory_char_limit", "user_char_limit"} {
		if _, ok := m.Learning[k]; ok {
			legacy = append(legacy, "learning."+k)
		}
	}
	if format >= 1 && len(legacy) > 0 {
		return 0, nil, &Error{fmt.Sprintf("%s: format %d has no %s (see docs/agent-standard.md; `stormo migrate agent` moves them)", where, format, strings.Join(legacy, ", "))}
	}
	return format, legacy, nil
}

type modelSpec struct {
	name, provider string
	local          *EngineLocal
}

// modelOf reads model: (format 1) or engine.model/provider/local (format 0); never both.
func modelOf(m raw, where string) (modelSpec, error) {
	var out modelSpec
	var localVia, localName, localConn any
	hasLocal := false
	if m.Model != nil {
		out.name, out.provider = str(m.Model.Name), str(m.Model.Provider)
		if l := m.Model.Local; l != nil {
			localVia, localName, localConn, hasLocal = l.Via, l.Name, l.Connection, true
		}
	}
	if e := m.Engine; e != nil && (e.Model != nil || e.Provider != nil || e.Local != nil) {
		if err := req(m.Model == nil, "%s: model: and engine.model/provider/local both set; keep model:", where); err != nil {
			return out, err
		}
		out.name, out.provider = str(e.Model), str(e.Provider)
		if l := e.Local; l != nil {
			localVia, localName, hasLocal = l.Via, l.Model, true
		}
	}
	if hasLocal {
		if err := req(str(localVia) == "core", `%s: model.local.via must be "core"`, where); err != nil {
			return out, err
		}
		if err := req(str(localName) != "", "%s: model.local.name is required", where); err != nil {
			return out, err
		}
		out.local = &EngineLocal{Via: "core", Model: str(localName), Connection: str(localConn)}
	}
	return out, nil
}

var reasoningRe = regexp.MustCompile(`^[a-z]{1,16}$`)

func limitsOf(m raw, where string) (Limits, error) {
	var l Limits
	for k, v := range m.Limits {
		switch k {
		case "turns", "command_timeout", "script_timeout":
			n, ok := num(v)
			if err := req(ok && n > 0 && n == math.Trunc(n), "%s: limits.%s must be a positive whole number", where, k); err != nil {
				return l, err
			}
			switch k {
			case "turns":
				l.Turns = int(n)
			case "command_timeout":
				l.CommandTimeout = int(n)
			default:
				l.ScriptTimeout = int(n)
			}
		case "reasoning":
			if err := req(reasoningRe.MatchString(str(v)), "%s: limits.reasoning is a word such as low, medium, high or max", where); err != nil {
				return l, err
			}
			l.Reasoning = str(v)
		default:
			return l, &Error{fmt.Sprintf("%s: unknown limit %q (turns, reasoning, command_timeout, script_timeout)", where, k)}
		}
	}
	return l, nil
}

func orEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func or(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// PersonaInInstance reports whether the persona lives in the instance itself (`repo` omitted, or
// naming the instance's resource name).
func PersonaInInstance(p Persona, resource string) bool { return p.Repo == "" || p.Repo == resource }

// Off is an optional secret without a value, with what it switched off (for status output).
type Off struct {
	Name string   `json:"name"`
	What []string `json:"what"`
}

// Effective is the manifest as it runs: `Secrets` holds the required names plus the optional ones
// that are present (OptionalSecrets is then empty); actions and channels needing an absent one are gone.
type Effective struct {
	Agent *Agent `json:"agent"`
	// Skill paths (under agents/<id>/skills/) to leave out of the build.
	SkipSkills []string `json:"skipSkills"`
	Off        []Off    `json:"off"`
}

// ApplyOptional applies optional_secrets for the set of secret names that have values.
func ApplyOptional(a *Agent, present []string) Effective {
	have := map[string]bool{}
	for _, p := range present {
		have[p] = true
	}
	absentNames := map[string]bool{}
	dropActions := map[string]bool{}
	skip := []string{}
	off := []Off{}
	cp := *a
	cp.Secrets = append([]string{}, a.Secrets...)
	for _, o := range a.OptionalSecrets {
		if have[o.Name] {
			cp.Secrets = append(cp.Secrets, o.Name)
			continue
		}
		absentNames[o.Name] = true
		what := []string{}
		for _, c := range a.Channels {
			if slices.Contains(ChannelSecrets[c.Kind], o.Name) {
				what = append(what, c.Kind+" channel")
			}
		}
		for _, sk := range o.Skills {
			what = append(what, "skill "+sk)
			if !slices.Contains(skip, sk) {
				skip = append(skip, sk)
			}
		}
		for _, ac := range o.Actions {
			what = append(what, "action "+ac)
			dropActions[ac] = true
		}
		off = append(off, Off{Name: o.Name, What: what})
	}
	cp.OptionalSecrets = []OptionalSecret{}
	cp.Actions = []string{}
	for _, ac := range a.Actions {
		if !dropActions[ac] {
			cp.Actions = append(cp.Actions, ac)
		}
	}
	cp.Channels = []Channel{}
	for _, c := range a.Channels {
		if !slices.ContainsFunc(ChannelSecrets[c.Kind], func(n string) bool { return absentNames[n] }) {
			cp.Channels = append(cp.Channels, c)
		}
	}
	return Effective{Agent: &cp, SkipSkills: skip, Off: off}
}

// schedulesOf reads schedules:, nil when the manifest has none.
func schedulesOf(m raw, root, id, where string) ([]Schedule, error) {
	if m.Schedules == nil {
		return nil, nil
	}
	out := []Schedule{}
	seen := map[string]bool{}
	known := map[string]bool{"id": true, "name": true, "every": true, "cron": true, "at": true, "prompt": true, "skills": true, "script": true,
		"agent": true, "monitor": true, "model": true, "provider": true, "tools": true, "deliver": true, "on_failure": true,
		"enabled": true, "note": true, "times": true, "rechecks": true, "args": true}
	for i, j := range m.Schedules {
		at := fmt.Sprintf("%s: schedules[%d]", where, i)
		for k := range j {
			if err := req(known[k], "%s: unknown key %q", at, k); err != nil {
				return nil, err
			}
		}
		okBools := true
		s := Schedule{ID: str(j["id"]), Name: str(j["name"]), Every: str(j["every"]), Cron: str(j["cron"]), At: atStr(j["at"]), Prompt: str(j["prompt"]),
			Skills: anyStrs(j["skills"]), Script: str(j["script"]), Args: anyStrs(j["args"]), Monitor: str(j["monitor"]), Model: str(j["model"]),
			Provider: str(j["provider"]), Tools: anyStrs(j["tools"]), Deliver: str(j["deliver"]), OnFailure: str(j["on_failure"]),
			Note: str(j["note"]), Agent: true, Enabled: true}
		if b := optBool(j["agent"], &okBools); b != nil {
			s.Agent = *b
		}
		if b := optBool(j["enabled"], &okBools); b != nil {
			s.Enabled = *b
		}
		if v, ok := num(j["times"]); ok {
			if err := req(v > 0 && v == math.Trunc(v), "%s: times must be a positive whole number", at); err != nil {
				return nil, err
			}
			s.Times = int(v)
		}
		if v, ok := num(j["rechecks"]); ok {
			if err := req(v >= 0 && v <= MaxRechecks && v == math.Trunc(v), "%s: rechecks must be a whole number from 0 to %d", at, MaxRechecks); err != nil {
				return nil, err
			}
			s.Rechecks = int(v)
		}
		if s.Name != "" {
			at = fmt.Sprintf("%s: schedule %q", where, s.Name)
		}
		checks := []error{
			req(okBools, "%s: agent and enabled must be true or false", at),
			req(scheduleIDRe.MatchString(s.ID), "%s: id is required (letters, digits, - and _)", at),
			req(!seen[s.ID], "%s: id %q is used twice", at, s.ID),
			req(oneOf(s.Every, s.Cron, s.At), "%s: set exactly one of every (e.g. 30m, 2h, 1d), cron and at (one time, RFC 3339)", at),
			req(s.At == "" || validAt(s.At), "%s: at is one time in RFC 3339 with its offset, quoted (\"2027-03-13T09:00:00+01:00\")", at),
			req(s.Every == "" || everyRe.MatchString(s.Every), "%s: every is a number and m, h or d (30m, 2h, 1d)", at),
			req(s.Cron == "" || cronRe.MatchString(s.Cron), "%s: cron is five fields (minute hour day month weekday)", at),
			req(s.Prompt != "" || s.Script != "", "%s: a schedule needs a prompt or a script", at),
			req(s.Agent || s.Script != "", "%s: agent: false runs only a script; set script", at),
			req(len(s.Args) == 0 || s.Script != "" || s.Monitor != "", "%s: args are for the schedule's script or monitor; set one", at),
			req(validArgs(s.Args), "%s: args are at most 16, each one line of at most 256 bytes", at),
		}
		for _, e := range checks {
			if e != nil {
				return nil, e
			}
		}
		for _, f := range []string{s.Script, s.Monitor} {
			if f != "" {
				if err := req(!strings.Contains(f, "..") && exists(filepath.Join(AgentDir(root, id), "scripts", f)), "%s: %s is not in agents/%s/scripts/", at, f, id); err != nil {
					return nil, err
				}
			}
		}
		seen[s.ID] = true
		out = append(out, s)
	}
	return out, nil
}

// MaxRechecks is the most one-time rechecks a schedule's run may set (Schedule.Rechecks).
const MaxRechecks = 3

// oneOf is whether exactly one of the values is set.
func oneOf(v ...string) bool {
	n := 0
	for _, x := range v {
		if x != "" {
			n++
		}
	}
	return n == 1
}

// atStr is a schedule's at as written: YAML reads an unquoted timestamp as a time, written back
// in RFC 3339. One YAML read without an offset comes back as UTC, which cannot be told from one
// written with Z: it reads as "" (refused: quote it, with its offset), never as an hour it was not.
func atStr(v any) string {
	if t, ok := v.(time.Time); ok {
		if t.Location() == time.UTC {
			return "unquoted " + t.Format("2006-01-02 15:04") // fails validAt: the message says how
		}
		return t.Format(time.RFC3339)
	}
	return str(v)
}

// validArgs: at most 16 arguments, each one line (no NUL, CR or LF) of at most 256 bytes, as the
// runtime takes them (needletail's sched.checkArgs).
func validArgs(args []string) bool {
	if len(args) > 16 {
		return false
	}
	for _, a := range args {
		if len(a) > 256 || strings.ContainsAny(a, "\x00\r\n") {
			return false
		}
	}
	return true
}

// validAt is an RFC 3339 time (with its offset), as a one-time schedule's at is written.
func validAt(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}
