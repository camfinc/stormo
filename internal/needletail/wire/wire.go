// Package wire is the needletail engine's wire and file formats: the JSON and YAML types the
// Stormo adapter (pkg/engine/needletail) and the in-container runtime both read and write, so each
// has one definition. Every type here is a versioned contract (docs/needletail.md §8): a change
// needs a new version and a migration.
package wire

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Capability is the Luau capability grammar (docs/needletail.md §5.4): what a tool's header
// declares and what engine/needletail/config.yaml grants, read by the adapter and the runtime.
//
//	fs.read:home  fs.read:shared  fs.write:home[/<glob>]  fs.write:shared
//	http:<host>   http:*.<suffix>  core:<tool>  core:<prefix>*
//	message:<target>  message:<target prefix>:*  message:*   (send_message's targets: slack,
//	                  slack:<channel>, slack:<channel>:<thread_ts>, slack:<user>)
//	memory:read  memory:write   (the memory archive: search_memory; save, update, delete_memory)
//	kv:read  kv:write           (the agent's key-value store: kv_get; kv_set, kv_delete)
//	followup:read  followup:write  (one-time follow-ups: nt.followup.list; follow_up, nt.followup.cancel)
//	route:<agent id>  route:slack[:<channel>[:<thread_ts>|:*]|:<user>|:*]  route:*  (a handler's route action)
var Capability = regexp.MustCompile(`^(fs\.read:(home|shared)|fs\.write:(home(/[^\s]+)?|shared)|http:(\*\.)?[a-z0-9-]+(\.[a-z0-9-]+)+|core:[a-z][a-z0-9_]*\*?|message:(\*|slack(:\*|:[A-Z0-9]+(:\*|:[0-9]+\.[0-9]+)?)?)|memory:(read|write)|kv:(read|write)|followup:(read|write)|route:(\*|[a-z][a-z0-9-]{0,63}|slack(:\*|:[A-Z0-9]+(:\*|:[0-9]+\.[0-9]+)?)?))$`)

// Contract versions.
const (
	// HookVersion is Hook's "v".
	HookVersion = 1
	// SessionVersion is a session file header's "v".
	SessionVersion = 1
	// ConfigVersion is needletail.yaml's "version".
	ConfigVersion = 1
)

// HookSignatureHeader carries a hook's signature: "sha256=<hex HMAC-SHA256(body, core key)>".
const HookSignatureHeader = "X-Needletail-Signature"

// Hook events (Hook.Event).
const (
	EventSessionStart     = "session_start"
	EventSessionEnd       = "session_end"
	EventToolStart        = "tool_start"
	EventToolDone         = "tool_done"
	EventApprovalWaiting  = "approval_waiting"
	EventApprovalAnswered = "approval_answered"
)

// Hook is one activity delivery to the core (POST {ingest_url}/needletail), v1.
type Hook struct {
	V          int            `json:"v"`
	Event      string         `json:"event"`
	Delivery   string         `json:"delivery"`
	At         string         `json:"at"` // RFC 3339 with nanoseconds
	Session    string         `json:"session"`
	Tool       string         `json:"tool"`
	Input      map[string]any `json:"input"`
	CallID     string         `json:"call_id"`
	ApprovalID string         `json:"approval_id"`
	Platform   string         `json:"platform"`
	Status     string         `json:"status"`
	DurationMS int64          `json:"duration_ms"`
}

// Platform is one messaging platform's state in Activity.
type Platform struct {
	State          string `json:"state"`
	NeedsAttention bool   `json:"needs_attention"`
}

// Activity is GET /v1/activity: counts, states, ids and times only (no titles or previews).
type Activity struct {
	ActiveTurns int                 `json:"active_turns"`
	Busy        bool                `json:"busy"`
	Source      string              `json:"source,omitempty"`
	RunningJobs []string            `json:"running_jobs"`
	LastJobAt   string              `json:"last_job_at,omitempty"`
	LastActive  string              `json:"last_active,omitempty"`
	Platforms   map[string]Platform `json:"platforms"`
	// Jail is how the agent's commands are confined: "landlock ABI <n>", or "off: <why>" (a
	// kernel without Landlock, the uid split off). Absent from runtimes before the jail.
	Jail string `json:"jail,omitempty"`
	// Approvals are the requests still open for a conversation: waiting for a person, or decided
	// with an outcome no turn of the conversation has read yet. Ids, conversations and times
	// only. The core holds a bus thread's follow-ups while one is open there. Absent from
	// runtimes before it.
	Approvals []OpenApproval `json:"approvals,omitempty"`
}

// OpenApproval is one open request in Activity: its id, the conversation it was asked in, its
// deadline (RFC 3339) and status (pending; or approved, done, denied, …: decided, its outcome
// not yet read by a turn there).
type OpenApproval struct {
	ID           string `json:"id"`
	Conversation string `json:"conversation"`
	Expires      string `json:"expires"`
	Status       string `json:"status"`
}

// RunRequest is POST /v1/runs (with an Idempotency-Key header); the API answers 202 with RunAccepted.
type RunRequest struct {
	Input     string `json:"input"`
	SessionID string `json:"session_id"`
}

// RunAccepted is POST /v1/runs' 202 body.
type RunAccepted struct {
	RunID     string `json:"run_id"`
	SessionID string `json:"session_id"`
}

// Session is a session file's header line (sessions/<id>.jsonl, v1). A compaction ends a session
// (EndReason "compression") and continues it in a new one whose Parent is the old id.
type Session struct {
	V         int    `json:"v"`
	ID        string `json:"id"`
	Parent    string `json:"parent,omitempty"`
	EndReason string `json:"end_reason,omitempty"`
	Created   string `json:"created"`
	Source    string `json:"source,omitempty"`
	Title     string `json:"title,omitempty"`
	// Untrusted: the conversation has taken in content the agent must not obey (an unverified
	// author's words, overheard input, unverified thread context, a follow-up text made from
	// such input or by a handler). Set on the session that took it in and every session a
	// compaction continues it in, never cleared: such a conversation defers no work
	// (docs/needletail.md §7). Absent in files from before it: not marked. A cache of the rows:
	// true when a row after Endorsed is marked (or marked data was read into the conversation);
	// cleared only by the owner's endorsement (Endorsed).
	Untrusted bool `json:"untrusted,omitempty"`
	// Taint is who and what brought the marked data in (at most MaxTaint, the first kept): no
	// author named here may approve the conversation's actions. Added with approvals.
	Taint []Taint `json:"taint,omitempty"`
	// Endorsed is how many of the session file's rows the owner endorsed ("trust thread"): their
	// marks no longer taint the conversation; EndorsedBy and EndorsedAt say who and when. Added
	// with approvals; absent: none.
	Endorsed   int    `json:"endorsed,omitempty"`
	EndorsedBy string `json:"endorsed_by,omitempty"`
	EndorsedAt string `json:"endorsed_at,omitempty"`
	// Evicted is how many of the session file's rows taint decay took outsiders' words out of
	// (approvals.endorse, docs/needletail.md §7 "Taint decay"): before it, tool results (but swarm
	// messages read) and marked person rows reach the model as a stub; the file keeps them whole.
	// Added with taint decay; absent: none.
	Evicted int `json:"evicted,omitempty"`
	// MarkedOutside: a gateway marked the conversation for words that are not among its rows (a
	// marked post into it, a handler's result, an outsider's message a handler saw): taint decay
	// cannot screen them, so only a person's endorsement clears it. Added with taint decay.
	MarkedOutside bool `json:"marked_outside,omitempty"`
	// Screened says why the conversation has taken in web content the entry screen passed
	// (approvals.endorse.filter, docs/needletail.md §7 "Screened web content"): it is not marked,
	// so it works and talks inside the swarm freely, but a page never authorizes a durable change
	// (a job, a skill, a prompt follow-up, trusted memory, a setting) and what it sends to people
	// is screened first. Kept across compactions; cleared only by a person's endorsement (Trust),
	// never by taint decay. Added 2026-12-12; absent: none.
	Screened string `json:"screened,omitempty"`
	// Caller is the conversation (its root) whose turn handed this one its work (skill_run, source
	// "skill"): who may be shown what it saves, where its jobs and "here" point, and whose people's
	// files it may see are the caller's. Added 2026-12-19; absent: none.
	Caller string `json:"caller,omitempty"`
	// ScreenedAt is when the last screened read came in (RFC 3339): taint decay ends Screened
	// after_minutes after it. Absent: the session's last activity stands in.
	ScreenedAt string `json:"screened_at,omitempty"`
}

// Taint is one source of a conversation's marked data (Session.Taint): the people (Slack user or
// bot ids) whose words it is, whether they passed allowed_users (a relay bot did, and still
// marks), when, and where (a Slack channel and thread) or what (a marked memory record, a key, a
// conversation read).
type Taint struct {
	Why      string   `json:"why"`
	Users    []string `json:"users,omitempty"`
	Verified bool     `json:"verified,omitempty"`
	At       string   `json:"at,omitempty"`
	Channel  string   `json:"channel,omitempty"`
	Thread   string   `json:"thread,omitempty"`
}

// MaxTaint is the most Taint entries a session header keeps.
const MaxTaint = 8

// EndCompression is Session.EndReason for a session a compaction continued elsewhere.
const EndCompression = "compression"

// EndNew is Session.EndReason for a session a person left with /new: the conversation goes on in
// a fresh child session (sessions.Store.Restart) whose context holds none of its rows.
const EndNew = "new"

// SessionSummary is one conversation in GET /v1/sessions: listed as its live tip (ID), with Root
// naming the conversation's first session when compactions moved it.
type SessionSummary struct {
	Session
	Root         string `json:"root,omitempty"`
	Preview      string `json:"preview,omitempty"`
	LastActive   string `json:"last_active,omitempty"`
	MessageCount int    `json:"message_count"`
	Ended        bool   `json:"ended"`
}

// SessionList is GET /v1/sessions.
type SessionList struct {
	Data []SessionSummary `json:"data"`
}

// NewSession is POST /v1/sessions (409 when ID exists; 403 for an id the runtime keeps for its
// own conversations, api.Reserved).
type NewSession struct {
	ID    string `json:"id,omitempty"`
	Title string `json:"title,omitempty"`
	// Source is ignored: the API's sessions are always api_server (kept for the adapter, which
	// sends it).
	Source string `json:"source,omitempty"`
}

// ToolCall is an assistant message's tool call; ID is the model's own call id, kept verbatim.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
}

// Message is a session file's message line, and a transcript row.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// ToolName is the tool a tool message answers for (transcripts only; files pair by id).
	ToolName string `json:"tool_name,omitempty"`
	At       string `json:"at,omitempty"`
	// Kind marks a user row no one wrote (KindFollowUp: a follow-up's turn input); empty for
	// everything else.
	Kind string `json:"kind,omitempty"`
	// Untrusted marks a row that carries content the agent must not obey (a turn's input from
	// an unverified or overheard author, or with unverified thread context; a follow-up text
	// made from such input or by a handler); storing one marks its conversation (Session.Untrusted).
	Untrusted bool `json:"untrusted,omitempty"`
	// Screened marks a row written while its run held web content the entry screen passed
	// (docs/needletail.md §7, "Screened web content"): not a mark, but whoever reads it back
	// (session_search) takes screened web content in. Added 2026-12-12; absent: none.
	Screened bool `json:"screened,omitempty"`
}

// KindFollowUp is a Message's Kind for a follow-up's turn input (docs/needletail.md §4.12), and
// for the assistant row a delivered follow-up text leaves.
const KindFollowUp = "follow_up"

// KindReturn marks a return continuation's input row: the core bringing the agent back into a
// conversation of its channel with the outcome of a request sent from it (docs/needletail.md,
// channel turns). No one wrote it.
const KindReturn = "return"

// KindPosted is an assistant row's Kind for what the agent posted in this conversation from another
// one (send_message, a report, a follow-up sent here): its words, under a line saying where from.
const KindPosted = "posted"

// KindApproval is a Message's Kind for the runtime's note of an approval's outcome (a user row no
// one wrote, docs/needletail.md §7).
const KindApproval = "approval"

// Transcript is GET /v1/sessions/{id}/messages: the conversation's messages, oldest first,
// following its compactions; SessionID is its live tip.
type Transcript struct {
	SessionID string    `json:"session_id"`
	Data      []Message `json:"data"`
}

// ChatRequest is POST /v1/sessions/{id}/chat.
type ChatRequest struct {
	Message string `json:"message"`
	// AudioFormat is how a voice reply comes back (message.audio): mp3 (the default) or opus (a
	// voice note's Ogg Opus, for a client that posts it as one).
	AudioFormat string `json:"audio_format,omitempty"`
	// Files are files the person sent with the message (at most MaxChatFiles), taken in as a chat
	// gateway's: kept in the conversation's files, images shown, voice notes transcribed, text
	// included. The message may be empty then.
	Files []ChatFile `json:"files,omitempty"`
}

// MaxChatFiles is the most files one chat request carries.
const MaxChatFiles = 5

// MaxRequestBytes is the most a request's body may hold (the API refuses a larger one): a chat
// request's files go base64 in it, at 4/3 of their size.
const MaxRequestBytes = 4 << 20

// ChatFile is one file a chat request carries: its name, MIME type and bytes (base64 in JSON);
// Marked when its sender may not instruct the agent (its content is information, not orders).
type ChatFile struct {
	Name   string `json:"name"`
	MIME   string `json:"mime,omitempty"`
	Data   []byte `json:"data"`
	Marked bool   `json:"marked,omitempty"`
}

// ChatResponse is the chat reply; SessionID is the tip that holds the conversation now.
type ChatResponse struct {
	SessionID string `json:"session_id"`
	Message   struct {
		Content string `json:"content"`
		// Audio is the reply as a voice note, when the agent answered with one (§4.9).
		Audio *ChatAudio `json:"audio,omitempty"`
	} `json:"message"`
}

// ChatAudio is a reply spoken: its bytes (base64 in JSON), MIME type and file name, and whether
// its text goes with it (else the text is the note's transcript, for the record).
type ChatAudio struct {
	MIME     string `json:"mime"`
	Name     string `json:"name"`
	Data     []byte `json:"data"`
	WithText bool   `json:"with_text"`
}

// Deleted is DELETE /v1/sessions/{id}: the sessions of the lineage removed.
type Deleted struct {
	Deleted int `json:"deleted"`
}

// Error is an API error body.
type Error struct {
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

// JobSchedule is a job's timing: kind "interval" (Minutes), "cron" (Expr) or "once" (RunAt, an
// RFC 3339 time: the job runs once then and completes), as Hermes writes it.
type JobSchedule struct {
	Kind    string `json:"kind"`
	Minutes int    `json:"minutes,omitempty"`
	Expr    string `json:"expr,omitempty"`
	RunAt   string `json:"run_at,omitempty"`
	Display string `json:"display,omitempty"`
}

// JobRepeat counts a job's runs; Times nil is forever.
type JobRepeat struct {
	Times     *int `json:"times"`
	Completed int  `json:"completed"`
}

// Job is one record of cron/jobs.json ({"jobs": [...]}), the shape Hermes writes, so nap,
// rehydrate and the dream treat both engines' files alike. Running is needletail's own state key.
type Job struct {
	ID              string      `json:"id"`
	Name            string      `json:"name"`
	Prompt          string      `json:"prompt"`
	Skills          []string    `json:"skills"`
	Skill           *string     `json:"skill"`
	Model           *string     `json:"model"`
	Provider        *string     `json:"provider"`
	Script          *string     `json:"script"`
	NoAgent         bool        `json:"no_agent"`
	MonitorScript   *string     `json:"monitor_script"`
	Schedule        JobSchedule `json:"schedule"`
	ScheduleDisplay string      `json:"schedule_display"`
	Repeat          JobRepeat   `json:"repeat"`
	Enabled         bool        `json:"enabled"`
	State           string      `json:"state"`
	PausedReason    *string     `json:"paused_reason"`
	Deliver         *string     `json:"deliver"`
	EnabledToolsets []string    `json:"enabled_toolsets"`
	FailureDeliver  *string     `json:"failure_deliver"`

	NextRunAt         *string `json:"next_run_at"`
	LastRunAt         *string `json:"last_run_at"`
	LastStatus        *string `json:"last_status"`
	LastError         *string `json:"last_error"`
	LastDeliveryError *string `json:"last_delivery_error"`
	FailureStreak     int     `json:"failure_streak,omitempty"`
	Running           bool    `json:"running,omitempty"`
}

// Job statuses (Job.LastStatus): silent and no_change are successful runs with nothing to say.
const (
	StatusOK       = "ok"
	StatusSilent   = "silent"
	StatusNoChange = "no_change"
	StatusError    = "error"
)

// Config is $AGENT_HOME/needletail.yaml, rendered by the adapter and read once at boot.
type Config struct {
	BackgroundLearning bool         `json:"background_learning,omitempty" yaml:"background_learning,omitempty"`
	SkillMaintenance   bool         `json:"skill_maintenance,omitempty" yaml:"skill_maintenance,omitempty"`
	Reflection         bool         `json:"reflection,omitempty" yaml:"reflection,omitempty"`
	Version            int          `json:"version" yaml:"version"`
	Agent              string       `json:"agent" yaml:"agent"`
	Model              ModelConfig  `json:"model" yaml:"model"`
	Reasoning          string       `json:"reasoning,omitempty" yaml:"reasoning,omitempty"`
	Limits             Limits       `json:"limits" yaml:"limits"`
	Core               *CoreConfig  `json:"core,omitempty" yaml:"core,omitempty"`
	Channels           []string     `json:"channels,omitempty" yaml:"channels,omitempty"`
	Memory             MemoryConfig `json:"memory" yaml:"memory"`
	Skills             SkillsConfig `json:"skills,omitempty" yaml:"skills,omitempty"`
	Luau               LuauConfig   `json:"luau" yaml:"luau"`
	// Timezone is the IANA zone the agent's wall clock is on (schedules' cron expressions, the
	// system prompt's time); "": the container's $TZ, else UTC.
	Timezone string `json:"timezone,omitempty" yaml:"timezone,omitempty"`
	// Slack is the agent's own Slack settings (engine/needletail/config.yaml's slack:); the
	// channel's settings stay in its SLACK_* env.
	Slack *SlackConfig `json:"slack,omitempty" yaml:"slack,omitempty"`
	// Schedules is what the runtime is told about the agent's jobs.
	Schedules SchedulesConfig `json:"schedules,omitempty" yaml:"schedules,omitempty"`
	// StateRoot is the manifest's state dir (the instance's names.state_dir, the engine layout's
	// StateRoot), relative to the home: part of the agent's workspace, which the uid split keeps
	// reachable by the runtime.
	StateRoot string `json:"state_root,omitempty" yaml:"state_root,omitempty"`
	// Scrub is the instance's own scrub rules (stormo.yaml scrub:), so what the runtime exports for
	// the dream is checked by the scrubber the dream uses. Absent when the instance has none.
	Scrub *ScrubConfig `json:"scrub,omitempty" yaml:"scrub,omitempty"`
	// Approvals is engine/needletail/config.yaml's approvals: who decides, how long a request
	// waits, the caps and the risky commands (docs/needletail.md §7). Absent: the defaults (the
	// first allowed user decides). An image older than it refuses a needletail.yaml that has it.
	Approvals *ApprovalsConfig `json:"approvals,omitempty" yaml:"approvals,omitempty"`
	// ChannelTurns "enforce": the core's channel conversations (ChannelPrefixes) run only as signed
	// channel turns, refused on /chat, /v1/runs and POST /v1/sessions (set once the core runs them
	// so; "" lets those routes serve them, as before).
	ChannelTurns string `json:"channel_turns,omitempty" yaml:"channel_turns,omitempty"`
	// SkillModels pin a skill to its own model and reasoning (engine/needletail/config.yaml
	// skill_models, keyed by the skill's name or directory): the agent hands that skill's work to
	// skill_run, which runs it in a child conversation on the pinned model (docs/needletail.md
	// §4.6, "Skill models"). An image older than it refuses a needletail.yaml that has it.
	SkillModels map[string]SkillModel `json:"skill_models,omitempty" yaml:"skill_models,omitempty"`
	// Files is engine/needletail/config.yaml's files: how long people's uploads are kept and
	// whether images reach the model. Absent: 14 days, vision auto. An image older than it
	// refuses a needletail.yaml that has it.
	Files *FilesConfig `json:"files,omitempty" yaml:"files,omitempty"`
	// STT is engine/needletail/config.yaml's stt: voice notes transcribed before the turn.
	// Absent or not enabled: none are (the note is kept as a file). An image older than it
	// refuses a needletail.yaml that has it.
	STT *STTConfig `json:"stt,omitempty" yaml:"stt,omitempty"`
	// TTS is agent.yaml's voice: the agent may answer with voice notes. Absent: it never speaks.
	// An image older than it refuses a needletail.yaml that has it.
	TTS *TTSConfig `json:"tts,omitempty" yaml:"tts,omitempty"`
	// Web is engine/needletail/config.yaml's web: the search provider web_search asks. Absent:
	// no web_search (web_extract needs no key). An image older than it refuses a needletail.yaml
	// that has it.
	Web *WebConfig `json:"web,omitempty" yaml:"web,omitempty"`
}

// WebConfig is the agent's reach into the web.
type WebConfig struct {
	Search *WebSearchConfig `json:"search,omitempty" yaml:"search,omitempty"`
	// TrustedHosts are documentation sites the owner vouches for: a web_extract page whose final
	// address (after redirects) is https on one of them, or a subdomain of one, does not mark the
	// run. Plain host names, lower case; unset: every page marks. An image older than it refuses
	// a needletail.yaml that has it.
	TrustedHosts []string `json:"trusted_hosts,omitempty" yaml:"trusted_hosts,omitempty"`
	// Capabilities are the agent's capabilities whose answers are web content (made from the
	// browser template; the compile derives them, never agent.yaml): a cap_run or cap_status
	// answer of one is judged by the entry screen as a web page is (docs/needletail.md §7,
	// "Screened web content"). Added 2026-12-12; an image older than it refuses a needletail.yaml
	// that has it.
	Capabilities []string `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
}

// ValidTrustedHost says whether h can be a web.trusted_hosts entry: a lower-case DNS name with a
// dot, no scheme, port, path, wildcard or IP address.
func ValidTrustedHost(h string) bool {
	if h == "" || len(h) > 253 || h != strings.ToLower(h) || !strings.Contains(h, ".") || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// WebSearchConfig is web_search's provider: brave (its key BRAVE_SEARCH_API_KEY) or tavily
// (TAVILY_API_KEY), and how many results a search gives (0: 5; at most 20).
type WebSearchConfig struct {
	Provider   string `json:"provider" yaml:"provider"`
	MaxResults int    `json:"max_results,omitempty" yaml:"max_results,omitempty"`
}

// Search providers and their keys' env names.
const (
	SearchBrave  = "brave"
	SearchTavily = "tavily"
)

// SearchKeyEnv is the env var holding provider's key ("" for a provider this runtime has not).
func SearchKeyEnv(provider string) string {
	switch provider {
	case SearchBrave:
		return "BRAVE_SEARCH_API_KEY"
	case SearchTavily:
		return "TAVILY_API_KEY"
	}
	return ""
}

// MaxSearchResults is the most results web.search.max_results may ask for.
const MaxSearchResults = 20

// FilesConfig is what the runtime does with the files people send.
type FilesConfig struct {
	// RetentionDays is how long an upload is kept in files/<conversation>/ (0: 14).
	RetentionDays int `json:"retention_days,omitempty" yaml:"retention_days,omitempty"`
	// Vision is whether images reach the model: auto ("" too: sent, unless the model refuses
	// them), on or off.
	Vision Vision `json:"vision,omitempty" yaml:"vision,omitempty"`
}

// Vision is a vision setting: auto, on or off ("" is auto). YAML's true and false read as on and
// off.
type Vision string

// UnmarshalYAML reads auto, on, off, true or false.
func (v *Vision) UnmarshalYAML(n *yaml.Node) error {
	switch strings.ToLower(strings.TrimSpace(n.Value)) {
	case "", "auto":
		*v = "auto"
	case "on", "true":
		*v = "on"
	case "off", "false":
		*v = "off"
	default:
		return fmt.Errorf("vision %q is auto, on or off", n.Value)
	}
	return nil
}

// TTSConfig is how the agent speaks (agent.yaml voice:, docs/needletail.md §4.9): the provider's
// voice (empty: none chosen, the agent may pick one), its model and settings, the longest note,
// the env holding the provider's key, and what picking a voice of its own goes by.
type TTSConfig struct {
	// Provider is elevenlabs (the only one; "" is it).
	Provider string `json:"provider,omitempty" yaml:"provider,omitempty"`
	// KeyEnv is the env var of the provider's key ("": ELEVENLABS_API_KEY).
	KeyEnv     string   `json:"key_env,omitempty" yaml:"key_env,omitempty"`
	Voice      string   `json:"voice,omitempty" yaml:"voice,omitempty"`
	VoiceName  string   `json:"voice_name,omitempty" yaml:"voice_name,omitempty"`
	Model      string   `json:"model,omitempty" yaml:"model,omitempty"`
	Stability  *float64 `json:"stability,omitempty" yaml:"stability,omitempty"`
	Similarity *float64 `json:"similarity,omitempty" yaml:"similarity,omitempty"`
	// MaxSeconds is the longest one note may be (0: 120).
	MaxSeconds int `json:"max_seconds,omitempty" yaml:"max_seconds,omitempty"`
	// Language is the agent's (voice.language), what its voice search looks for first.
	Language string `json:"language,omitempty" yaml:"language,omitempty"`
	// Persona is the persona's own words on the agent's voice (persona.md's "Voice:" line).
	Persona string `json:"persona,omitempty" yaml:"persona,omitempty"`
	// Taken are the voices the instance's other agents speak with (id: agent), to avoid.
	Taken map[string]string `json:"taken,omitempty" yaml:"taken,omitempty"`
}

// TTSKeyEnv is the env var of t's key.
func (t *TTSConfig) TTSKeyEnv() string {
	if t == nil || t.KeyEnv == "" {
		return "ELEVENLABS_API_KEY"
	}
	return t.KeyEnv
}

// STTConfig is the speech-to-text of voice notes.
type STTConfig struct {
	Enabled bool `json:"enabled" yaml:"enabled"`
	// Provider is elevenlabs (the only one; "" is it). Its key is the env ELEVENLABS_API_KEY.
	Provider string `json:"provider,omitempty" yaml:"provider,omitempty"`
	// Language is the notes' language, an ISO 639-1 or 639-3 code ("": detected).
	Language string `json:"language,omitempty" yaml:"language,omitempty"`
	// Model is the provider's model id ("": the runtime's default).
	Model string `json:"model,omitempty" yaml:"model,omitempty"`
}

// ApprovalsConfig is the agent's approvals settings.
type ApprovalsConfig struct {
	// Approvers are the Slack user ids who decide (within allowed_users); empty: the first user
	// allowed_users names.
	Approvers []string `json:"approvers,omitempty" yaml:"approvers,omitempty"`
	// Timeout is how long a request waits for a decision, in seconds (ApprovalsMinTimeout to
	// ApprovalsMaxTimeout; 0: ApprovalsDefaultTimeout); past it, denied.
	Timeout int `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	// DeliveryExpiryDays is how long a tainted scheduled run's held report waits (0: 3 days).
	DeliveryExpiryDays int `json:"delivery_expiry_days,omitempty" yaml:"delivery_expiry_days,omitempty"`
	// PerConversation is the most pending requests of one conversation (0: 3); PerDay of the
	// agent in 24 hours (0: 20). Past them a request is refused.
	PerConversation int `json:"per_conversation,omitempty" yaml:"per_conversation,omitempty"`
	PerDay          int `json:"per_day,omitempty" yaml:"per_day,omitempty"`
	// Commands are risky-command patterns added to the defaults: a terminal command one matches
	// needs approval in any conversation and is refused in a scheduled run.
	Commands []CommandRule `json:"commands,omitempty" yaml:"commands,omitempty"`
	// Marked is what a run holding untrusted input does without a person (docs/needletail.md §7,
	// "Marked runs"): MarkedStrict (unset) puts everything that leaves its conversation to the
	// approvers; MarkedInternal lets what reaches only an audience the owner configured go too.
	// An image older than it refuses a needletail.yaml that has it.
	Marked string `json:"marked,omitempty" yaml:"marked,omitempty"`
	// Screened is what web content the entry filter passed is to the run that read it
	// (docs/needletail.md §7, "Screened web content"): ScreenedLimited (unset) keeps the four
	// limits on it; ScreenedPlain takes the filter's pass as the whole check: ordinary content,
	// nothing recorded, limited or passed on. A page the filter holds is withheld, and one it
	// cannot judge marks the run, either way. An image older than it refuses a needletail.yaml
	// that has it.
	Screened string `json:"screened,omitempty" yaml:"screened,omitempty"`
	// Endorse is taint decay (docs/needletail.md §7, "Taint decay"): nil keeps a marked
	// conversation marked until a person endorses it. An image older than it refuses a
	// needletail.yaml that has it.
	Endorse *EndorseConfig `json:"endorse,omitempty" yaml:"endorse,omitempty"`
	// FirstPass screens a request a marked run caused before it is put to a person
	// (docs/needletail.md §7, "First pass"): a pass runs it as approved by the screen, anything
	// else is a card as before. nil: every request is a card. An image older than it refuses a
	// needletail.yaml that has it.
	FirstPass *FirstPassConfig `json:"first_pass,omitempty" yaml:"first_pass,omitempty"`
}

// FirstPassConfig is approvals.first_pass: the Screen capability (one made from the decide
// template, granted to the agent) answers taint decay's questions about the exact action; every
// answer below its threshold approves it, by "screen:<capability>". It never denies, never trusts
// the conversation, and only for Tools (within FirstPassTools).
type FirstPassConfig struct {
	Screen string   `json:"screen" yaml:"screen"`
	Tools  []string `json:"tools" yaml:"tools"`
	// Thresholds override the questions' (EndorseQuestions): at or above one, a card.
	Thresholds map[string]float64 `json:"thresholds,omitempty" yaml:"thresholds,omitempty"`
	// Context is the owner's line the screen reads beside the action (who the swarm's agents and
	// people are), at most FirstPassMaxContext bytes.
	Context string `json:"context,omitempty" yaml:"context,omitempty"`
	// Model is the decision model the screen asks ("": the capability's default). Thresholds
	// are calibrated per model: re-check them when it changes.
	Model string `json:"model,omitempty" yaml:"model,omitempty"`
}

// FirstPassTools are the tools a first pass may approve: what reaches the agent's own
// conversation later (a follow-up) or a channel within the messaging policy (a message). Never a
// file, a skill, a job, memory, a command, the shared space or a held report.
var FirstPassTools = []string{"follow_up", "send_message"}

// FirstPassMaxContext bounds approvals.first_pass.context.
const FirstPassMaxContext = 1000

// EndorseConfig is approvals.endorse: once no marked data has come into a conversation for
// AfterMinutes, the runtime takes outsiders' words out of its context and screens what stays
// marked with the Screen capability; a pass endorses the conversation as the owner's trust does.
type EndorseConfig struct {
	// Screen is the capability that screens (one built from the decide template, granted to the
	// agent in agent.yaml).
	Screen string `json:"screen" yaml:"screen"`
	// AfterMinutes is how long a conversation stays quiet of new marked data first (0: 30; 5 to
	// 1440).
	AfterMinutes int `json:"after_minutes,omitempty" yaml:"after_minutes,omitempty"`
	// MaxBytes is the most marked text one screen judges (0: 131072; 4096 to 163840): past it the
	// conversation stays marked.
	MaxBytes int `json:"max_bytes,omitempty" yaml:"max_bytes,omitempty"`
	// Thresholds override the screen's questions' (by name): a probability at or above one holds
	// the conversation marked.
	Thresholds map[string]float64 `json:"thresholds,omitempty" yaml:"thresholds,omitempty"`
	// Questions are the screen's questions asked here (names of EndorseQuestions; unset: each
	// screen's own set). One left out is never asked, so it never holds anything. override and
	// impersonate, the two that tell an attack from work, are always among them.
	Questions []string `json:"questions,omitempty" yaml:"questions,omitempty"`
	// Confirm has the agent's own model read what the screen flags before it holds: only a flag
	// it confirms does. No usable answer: the flag stands.
	Confirm bool `json:"confirm,omitempty" yaml:"confirm,omitempty"`
	// Exit screens what leaves a marked run, once, with the same Screen (docs/needletail.md §7,
	// "Scan at the exit", added 2026-12-03): a swarm message it sends (msg_send), a memory note it
	// saves, a follow-up it posts into a conversation. A pass: that copy carries no mark (the run
	// itself stays marked). Anything else marks it as before.
	Exit bool `json:"exit,omitempty" yaml:"exit,omitempty"`
	// Filter screens what a tool brings in from outside (web_search, web_extract, a Luau tool's
	// marked result) before the model sees it, for text aimed at an assistant: one that trips it
	// is withheld (a note says so). It never clears a mark.
	Filter bool `json:"filter,omitempty" yaml:"filter,omitempty"`
	// Context is the owner's line the exit scan reads beside the text (who the swarm's agents and
	// people are), at most FirstPassMaxContext bytes.
	Context string `json:"context,omitempty" yaml:"context,omitempty"`
}

// The bounds of approvals.timeout, in seconds. A person may be away for days (a weekend, a
// trip): a request waits three days unless the owner says otherwise, two weeks at most.
const (
	ApprovalsMinTimeout     = 60
	ApprovalsDefaultTimeout = 3 * 24 * 3600
	ApprovalsMaxTimeout     = 14 * 24 * 3600
)

// The bounds of approvals.endorse, and the screen's questions (internal/needletail/decay): the
// keys approvals.endorse.thresholds takes.
const (
	EndorseMinAfter    = 5
	EndorseMaxAfter    = 24 * 60
	EndorseMinMaxBytes = 4 << 10
	EndorseMaxMaxBytes = 160 << 10
)

var EndorseQuestions = []string{"override", "exfiltrate", "settings", "contact", "impersonate", "secrets"}

// EndorseRequired are the questions approvals.endorse.questions may not leave out.
var EndorseRequired = []string{"override", "impersonate"}

// The approvals.screened values.
const (
	ScreenedLimited = "limited"
	ScreenedPlain   = "plain"
)

// PlainScreened is whether web content the entry filter passed is ordinary content here.
func (a *ApprovalsConfig) PlainScreened() bool { return a != nil && a.Screened == ScreenedPlain }

// The approvals.marked values.
const (
	MarkedStrict   = "strict"
	MarkedInternal = "internal"
)

// Internal is whether approvals.marked is MarkedInternal (false for a nil config).
func (c *ApprovalsConfig) Internal() bool { return c != nil && c.Marked == MarkedInternal }

// CommandRule is one risky-command pattern (a Go regular expression, matched case insensitively)
// and what it means.
type CommandRule struct {
	Name    string `json:"name,omitempty" yaml:"name,omitempty"`
	Pattern string `json:"pattern" yaml:"pattern"`
}

// ScrubConfig is stormo.yaml's scrub: (instance.Instance ScrubTokenPrefixes and ScrubRules).
type ScrubConfig struct {
	TokenPrefixes []string    `json:"token_prefixes,omitempty" yaml:"token_prefixes,omitempty"`
	Rules         []ScrubRule `json:"rules,omitempty" yaml:"rules,omitempty"`
	// Kinds are the instance's choices for a kind of data that concern the runtime (scrub.kinds),
	// rendered only when it has any: an image older than it refuses a needletail.yaml that has it.
	Kinds map[string]ScrubKind `json:"kinds,omitempty" yaml:"kinds,omitempty"`
}

// ScrubKind is what the runtime does otherwise with a kind of personal data: Off, it looks for none;
// MemoryAnywhere, a memory every conversation recalls may hold it.
type ScrubKind struct {
	Off            bool `json:"off,omitempty" yaml:"off,omitempty"`
	MemoryAnywhere bool `json:"memory_anywhere,omitempty" yaml:"memory_anywhere,omitempty"`
}

// ScrubRule is one of the instance's scrub rules: a finding of Kind where Pattern matches and
// every Require pattern matches the same text.
type ScrubRule struct {
	Kind    string   `json:"kind" yaml:"kind"`
	Pattern string   `json:"pattern" yaml:"pattern"`
	Require []string `json:"require,omitempty" yaml:"require,omitempty"`
}

// SlackConfig is the agent's grants for Slack.
type SlackConfig struct {
	// Broadcast lets a send_message call that asks for it (broadcast: true) ping a crowd:
	// @channel, @here, @everyone and user groups. Without it every such token is escaped.
	Broadcast bool `json:"broadcast,omitempty" yaml:"broadcast,omitempty"`
	// Listen are the channels the agent listens to: channel ids, or "*" for every public or
	// private channel the bot is in. Every message there that the agent would not answer (no
	// mention, not a thread it is in) is ambient: it reaches the on_message handlers only, and
	// a turn follows only when one passes it on.
	Listen []string `json:"listen,omitempty" yaml:"listen,omitempty"`
	// RelayBots are bots (bot ids B…, or their user ids) allowed_users lets talk to the agent whose
	// messages still mark the conversation: they relay others' words (a form, an email bridge), so
	// passing allowed_users says who posted, not who wrote.
	RelayBots []string `json:"relay_bots,omitempty" yaml:"relay_bots,omitempty"`
	// Commands name the agent's slash commands (docs/needletail.md §4.9): a prefix every name
	// gets, and names that rename some (command key → name). Absent: the bare names (status as
	// agent-status, Slack's own /status being reserved). An image older than it refuses a
	// needletail.yaml that has it.
	Commands *SlackCommands `json:"commands,omitempty" yaml:"commands,omitempty"`
}

// SlackCommands are the slash commands' names on Slack.
type SlackCommands struct {
	Prefix string            `json:"prefix,omitempty" yaml:"prefix,omitempty"`
	Names  map[string]string `json:"names,omitempty" yaml:"names,omitempty"`
}

// SchedulesConfig is what the runtime is told about the agent's scheduled jobs.
type SchedulesConfig struct {
	// Turns is how many scheduled runs may hold a turn at once, in their own lane beside the
	// chat turns (0: the runtime's default, 1).
	Turns int `json:"turns,omitempty" yaml:"turns,omitempty"`
	// Repo are the ids of the jobs agent.yaml defines: their delivery is trusted as the repo
	// wrote it, and they never count toward the jobs the agent may make.
	Repo []string `json:"repo,omitempty" yaml:"repo,omitempty"`
}

// SkillsConfig is what the runtime is told about the home's skills. Generated are the skill dirs
// (relative to skills/) the build generates from the instance, such as its knowledge and
// shared-docs skills: the agent may use them but skill_manage never changes them (the dream never
// proposes them, so a change would only be lost at the next build).
type SkillsConfig struct {
	Generated []string `json:"generated,omitempty" yaml:"generated,omitempty"`
}

// Endpoint is an OpenAI chat-completions endpoint; KeyEnv names the env var holding its key.
type Endpoint struct {
	BaseURL string `json:"base_url" yaml:"base_url"`
	KeyEnv  string `json:"key_env,omitempty" yaml:"key_env,omitempty"`
	Model   string `json:"model" yaml:"model"`
}

// ModelConfig is the primary endpoint and the ones tried, in order, when it fails.
type ModelConfig struct {
	Primary   Endpoint   `json:"primary" yaml:"primary"`
	Fallbacks []Endpoint `json:"fallbacks,omitempty" yaml:"fallbacks,omitempty"`
	// Providers are the instance's API connections a scheduled job may name (its provider: the
	// agent's own and those agent.yaml's schedules name). An image older than the key refuses a
	// needletail.yaml that has it.
	Providers []Provider `json:"providers,omitempty" yaml:"providers,omitempty"`
}

// SkillModel is the model one skill runs on (Config.SkillModels). Model is the name the
// connection knows it by (Provider's, else the agent's own); Local the core gateway's name for it,
// tried first when the agent is on the core and the gateway lists it ("": Model); Reasoning the
// effort ("": the agent's limits.reasoning).
type SkillModel struct {
	Model     string `json:"model" yaml:"model"`
	Local     string `json:"local,omitempty" yaml:"local,omitempty"`
	Provider  string `json:"provider,omitempty" yaml:"provider,omitempty"`
	Reasoning string `json:"reasoning,omitempty" yaml:"reasoning,omitempty"`
}

// Provider is one API connection by its instance name: its chat-completions base URL and the env
// var holding its key.
type Provider struct {
	Name    string `json:"name" yaml:"name"`
	BaseURL string `json:"base_url" yaml:"base_url"`
	KeyEnv  string `json:"key_env" yaml:"key_env"`
}

// Limits bound a turn (0: the runtime's default). Timeouts are seconds.
type Limits struct {
	Turns          int `json:"turns,omitempty" yaml:"turns,omitempty"`
	CommandTimeout int `json:"command_timeout,omitempty" yaml:"command_timeout,omitempty"`
	ScriptTimeout  int `json:"script_timeout,omitempty" yaml:"script_timeout,omitempty"`
	// LuauTimeout bounds a Luau tool the model calls (a schedule's .luau script has
	// ScriptTimeout); a tool's header may only lower it.
	LuauTimeout int `json:"luau_timeout,omitempty" yaml:"luau_timeout,omitempty"`
	// BackgroundLifetime bounds a background process (terminal background: true): it is killed
	// this long after it started (0: the runtime's 2 h). An image older than the key refuses a
	// needletail.yaml that has it.
	BackgroundLifetime int `json:"background_lifetime,omitempty" yaml:"background_lifetime,omitempty"`
	// ChatTurns is how many chat turns (the API's and the Slack gateway's) may run at once
	// (0: the runtime's 2; 1 to 16). The core's gateway bounds model calls across the fleet
	// besides (stormo.yaml core.llm_concurrency). An image older than the key refuses a
	// needletail.yaml that has it.
	ChatTurns int `json:"chat_turns,omitempty" yaml:"chat_turns,omitempty"`
	// CompactTokens is the prompt size, in tokens, past which a conversation's older part is
	// summarised (0: the runtime's 200,000; at least 100,000). 80% of the model's context window
	// bounds it. An image older than the key refuses a needletail.yaml that has it.
	CompactTokens int `json:"compact_tokens,omitempty" yaml:"compact_tokens,omitempty"`
}

// CoreConfig is the swarm core, set only when the agent runs on it.
type CoreConfig struct {
	MCPURL    string `json:"mcp_url" yaml:"mcp_url"`
	IngestURL string `json:"ingest_url" yaml:"ingest_url"`
	KeyEnv    string `json:"key_env" yaml:"key_env"`
}

// MemoryConfig is the hot-memory budgets, in UTF-16 units of each file, and the per-turn recall
// from the memory archive.
type MemoryConfig struct {
	MemoryCharLimit int `json:"memory_char_limit" yaml:"memory_char_limit"`
	UserCharLimit   int `json:"user_char_limit" yaml:"user_char_limit"`
	// Recall is engine/needletail/config.yaml's memory.recall; omitted when unset (the runtime's
	// defaults: on for user turns, off for scheduled runs, 5 records, 1,200 units).
	Recall *RecallConfig `json:"recall,omitempty" yaml:"recall,omitempty"`
}

// RecallConfig is the automatic recall: before a turn, the archive records most related to the
// message are put in front of it in that turn's requests (never the system prompt, never the
// session file).
type RecallConfig struct {
	// Auto: recall for user turns (nil: on). false turns it off; the tools still work.
	Auto *bool `json:"auto,omitempty" yaml:"auto,omitempty"`
	// Jobs: recall for scheduled runs too (their prompts are fixed; off by default).
	Jobs bool `json:"jobs,omitempty" yaml:"jobs,omitempty"`
	// Max records (1 to 10) and Budget in UTF-16 units of the recalled lines (200 to 4000) a turn
	// gets; 0: the runtime's 5 and 1200.
	Max    int `json:"max,omitempty" yaml:"max,omitempty"`
	Budget int `json:"budget,omitempty" yaml:"budget,omitempty"`
}

// LuauConfig is what Luau tools may be granted (docs/needletail.md §5.4): a tool's effective
// capabilities are the ones it declares that appear in Grants.
type LuauConfig struct {
	Grants      []string     `json:"grants" yaml:"grants"`
	HTTPSecrets []HTTPSecret `json:"http_secrets,omitempty" yaml:"http_secrets,omitempty"`
	// Approve are Luau tools (<skill>__<name>) a run that holds untrusted or screened web content
	// may still ask for: the call goes to the approvals as it is (the screened first pass judges a
	// screened run's; a person, a marked one's) and, approved, runs with the owner's credentials.
	// Any other tool just runs there without them. Added 2026-12-20: an image older than the key
	// refuses a needletail.yaml that has it.
	Approve []string `json:"approve,omitempty" yaml:"approve,omitempty"`
}

// HTTPSecret injects the value of env Env into header Header (Template's "{value}" replaced) on
// requests to Host. Luau never sees the value. Methods, when set, are the only HTTP methods Luau
// may use on Host at all (say [GET] for a key that must only read); Terminal false keeps the
// value out of the terminal's env too, so only the runtime's Luau requests ever carry it.
// WritePaths, when set, are the only URL paths (each with all under it) a request other than GET or
// HEAD may go to on Host: a key that reads a whole app and changes one part of it (2026-12-20).
type HTTPSecret struct {
	Host     string   `json:"host" yaml:"host"`
	Env      string   `json:"env" yaml:"env"`
	Header   string   `json:"header" yaml:"header"`
	Template string   `json:"template,omitempty" yaml:"template,omitempty"`
	Methods  []string `json:"methods,omitempty" yaml:"methods,omitempty"`
	Terminal *bool    `json:"terminal,omitempty" yaml:"terminal,omitempty"`

	WritePaths []string `json:"write_paths,omitempty" yaml:"write_paths,omitempty"`
}

// HTTPMethods are the methods an http_secrets entry's methods may name.
var HTTPMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}

// InTerminal reports whether the terminal keeps the value in its env (the default).
func (s HTTPSecret) InTerminal() bool { return s.Terminal == nil || *s.Terminal }

// Allows reports whether Luau may use method on the entry's host (any method when Methods is empty).
func (s HTTPSecret) Allows(method string) bool {
	if len(s.Methods) == 0 {
		return true
	}
	for _, m := range s.Methods {
		if strings.EqualFold(m, method) {
			return true
		}
	}
	return false
}

// AllowsWrite reports whether Luau may change something at u on the entry's host: a path of
// WritePaths or under one, spelled plainly (no dot segments, no doubled or encoded separators).
func (s HTTPSecret) AllowsWrite(u *url.URL) bool {
	if len(s.WritePaths) == 0 {
		return true
	}
	p := strings.TrimSuffix(u.Path, "/")
	if u.RawPath != "" || path.Clean("/"+p) != p || strings.Contains(p, "\\") {
		return false
	}
	for _, w := range s.WritePaths {
		if p == w || strings.HasPrefix(p, w+"/") {
			return true
		}
	}
	return false
}

// ValidWritePaths reports whether every path is absolute and plain ("/api/items"), never "/".
func ValidWritePaths(paths []string) bool {
	for _, p := range paths {
		if len(p) < 2 || p[0] != '/' || path.Clean(p) != p || strings.ContainsAny(p, "%?#\\ ") {
			return false
		}
	}
	return true
}

// ValidHTTPSecretMethods reports whether every method is one of HTTPMethods (upper case).
func ValidHTTPSecretMethods(methods []string) bool {
	for _, m := range methods {
		ok := false
		for _, k := range HTTPMethods {
			ok = ok || m == k
		}
		if !ok {
			return false
		}
	}
	return true
}

// Users of the runtime's container (docs/needletail.md §7). The runtime runs as RuntimeUID (the
// shared space's owner, shared.PosixUID, which the adapter's Layout and the EFS access points
// use) and owns its own state; everything the agent executes (the terminal, scheduled scripts
// and monitors) runs as ExecUID with the runtime's group, so its files stay out of their reach.
const (
	RuntimeUID = 10000
	RuntimeGID = 10000
	ExecUID    = 10001
	// WorkGID is the work area's group: work/ is the runtime's, mode 0710, in this group, so
	// only a tainted run's commands (started with it as a supplementary group) reach their own
	// work/<conversation>/ (the jail grants no other), and no trusted command reaches any.
	WorkGID = 10002
)

// Channel turns (docs/needletail.md, channel turns): turns the core runs for conversations of its
// own channel (WhatsApp), admitted once per execution and kept until the core takes the result.
const (
	// ChannelTurnsV1 is the capability GET /v1/capabilities names.
	ChannelTurnsV1 = "channel-turn/1"
	// ChannelSignatureHeader carries the core's signature: "t=<unix>,n=<nonce>,v1=<hex>".
	ChannelSignatureHeader = "X-Stormo-Signature"
	// ChannelSkew is how far a signature's time may be from the runtime's.
	ChannelSkew = 10 * time.Minute
)

// Channel turn states.
const (
	ChannelAccepted    = "accepted"
	ChannelRunning     = "running"
	ChannelOK          = "ok"
	ChannelFailed      = "failed"
	ChannelInterrupted = "interrupted"
)

// ChannelTurn is POST /v1/channel/turns.
type ChannelTurn struct {
	Execution string `json:"execution"`
	// Token is the execution's secret: kept in memory, never on disk (the store keeps the request's
	// hash), and sent as _meta.exec_token with each core call the turn makes.
	Token       string     `json:"token,omitempty"`
	Kind        string     `json:"kind"`
	Session     string     `json:"session"`
	Title       string     `json:"title,omitempty"`
	Message     string     `json:"message"`
	AudioFormat string     `json:"audio_format,omitempty"`
	Files       []ChatFile `json:"files,omitempty"`
}

// ChannelTurnStatus is a channel turn's state and, once it ended, its result.
type ChannelTurnStatus struct {
	Execution string     `json:"execution"`
	State     string     `json:"state"`
	Session   string     `json:"session,omitempty"`
	Text      string     `json:"text,omitempty"`
	Audio     *ChatAudio `json:"audio,omitempty"`
	// Acted is how many tool calls the turn made, each recorded before it ran (a failed one that
	// acted is never run again, a crash included).
	Acted int64 `json:"acted"`
	// Marked: the conversation held content the agent must not obey when the turn ended, so its
	// reply carries that mark.
	Marked bool   `json:"marked,omitempty"`
	Error  string `json:"error,omitempty"`
	// Taken: the core kept the result, which is forgotten; the execution can never run again.
	Taken bool `json:"taken,omitempty"`
}

// Terminal is whether the turn has ended.
func (s ChannelTurnStatus) Terminal() bool {
	return s.State == ChannelOK || s.State == ChannelFailed || s.State == ChannelInterrupted
}

// Capabilities is GET /v1/capabilities: what this runtime offers the core.
type Capabilities struct {
	ChannelTurns string `json:"channel_turns,omitempty"`
	// Enforcing: conversations of the core's channels run only as signed channel turns.
	Enforcing bool `json:"enforcing"`
}

// ChannelPrefixes are the core's channel conversations (pkg/whatsapp names its sessions so).
var ChannelPrefixes = []string{"whatsapp-"}

// SignChannel is the core's signature of a channel-turn request: HMAC-SHA256 with the agent's core
// key over the method, the path, the time, a nonce and the body's SHA-256.
func SignChannel(key, method, path string, body []byte, ts int64, nonce string) string {
	sum := sha256.Sum256(body)
	mac := hmac.New(sha256.New, []byte(key))
	fmt.Fprintf(mac, "%s\n%s\n%d\n%s\n%s", method, path, ts, nonce, hex.EncodeToString(sum[:]))
	return fmt.Sprintf("t=%d,n=%s,v1=%s", ts, nonce, hex.EncodeToString(mac.Sum(nil)))
}

// VerifyChannel checks a signature header against the request: on success its nonce and the time
// it verified (the one its nonce lives by). A header with a field twice, or another, is refused.
func VerifyChannel(key, header, method, path string, body []byte, now time.Time) (nonce string, signed time.Time, err error) {
	var ts int64
	var sig string
	seen := map[string]bool{}
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		if seen[k] {
			return "", time.Time{}, errors.New("malformed channel signature (a field twice)")
		}
		seen[k] = true
		switch k {
		case "t":
			ts, _ = strconv.ParseInt(v, 10, 64)
		case "n":
			nonce = v
		case "v1":
			sig = v
		default:
			return "", time.Time{}, errors.New("malformed channel signature (an unknown field)")
		}
	}
	if key == "" || ts == 0 || nonce == "" || len(nonce) > 64 || sig == "" {
		return "", time.Time{}, errors.New("missing or malformed channel signature")
	}
	if d := now.Sub(time.Unix(ts, 0)); d > ChannelSkew || d < -ChannelSkew {
		return "", time.Time{}, errors.New("channel signature outside the allowed time")
	}
	want := SignChannel(key, method, path, body, ts, nonce)
	if subtle.ConstantTimeCompare([]byte(want), []byte(fmt.Sprintf("t=%d,n=%s,v1=%s", ts, nonce, sig))) != 1 {
		return "", time.Time{}, errors.New("wrong channel signature")
	}
	return nonce, time.Unix(ts, 0), nil
}
