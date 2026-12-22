// Package engine is the contract between Stormo and an agent runtime (Hermes today): how to
// compile a baseline home from a manifest, run it, and classify every runtime file for naps.
package engine

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/camfinc/stormo/pkg/env"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/manifest"
)

// FileClass is how a runtime file is treated by naps:
//   - learning: what the agent taught itself; harvested by dream into git proposals after scrub+review.
//   - state:    durable tool/app state; persisted and restored, never harvested into git.
//   - raw:      conversation history (PII); persisted under a separate prefix, restored on boot,
//     never readable by dream.
type FileClass string

const (
	Learning FileClass = "learning"
	State    FileClass = "state"
	Raw      FileClass = "raw"
)

// SnapshotRule classifies runtime files; the first matching rule wins.
type SnapshotRule struct {
	Class FileClass `json:"class"`
	// Glob relative to the engine home (doublestar: `**`, `{a,b}`, `[!.]`).
	Glob string `json:"glob"`
	// SQLite database: snapshot with VACUUM INTO (consistent under WAL), skip -wal/-shm siblings.
	SQLite bool `json:"sqlite,omitempty"`
	// Except are globs this rule does not claim (caches inside a tree it does); such a path falls
	// through to the next rule.
	Except []string `json:"except,omitempty"`
}

// Layout is where things live inside the engine home.
type Layout struct {
	// Engine home inside the agent container (shared task volume).
	Home  string         `json:"home"`
	Rules []SnapshotRule `json:"rules"`
	// Hot-memory files relative to home: the agent's memory and its user profile (Stormo's two hot
	// tiers); the engine's Memory format reads and writes them.
	Memory struct{ Memory, User string } `json:"memory"`
	// Skills root relative to home.
	SkillsDir string `json:"skillsDir"`
	// ScriptsDir is where Compile ships agents/<id>/scripts/ (the files schedules run), relative to
	// home; empty when the engine has none. A file the agent adds there at runtime is its own: a
	// learning rule must snapshot it, rehydrate restores it (never over a repo file) and the dream
	// proposes it with the schedules, so a job never outlives the script it runs.
	ScriptsDir string `json:"scriptsDir,omitempty"`
	// SkillUsage is the engine's skill usage file relative to home, if it keeps one (the dream
	// copies it next to the learnings).
	SkillUsage string `json:"skillUsage,omitempty"`
	// Managed are home dirs rehydrate rebuilds from baseline and nap on every boot (skills and
	// whatever else Compile writes whole); other runtime dirs (logs, caches) are left alone.
	Managed []string `json:"managed"`
	// NotRestored are files a nap keeps that rehydrate never puts back: the engine rebuilds them,
	// and an old copy would mislead it.
	NotRestored []string `json:"notRestored,omitempty"`
	// Placeholders are files rehydrate creates empty (0600) when missing, before the engine starts.
	Placeholders []string `json:"placeholders,omitempty"`
	// Schedules is the engine's scheduled-jobs file relative to home (Compile renders it from
	// agent.yaml schedules:); ScheduleSource is format 0's copy of it in the agent's directory.
	// Empty when the engine has none.
	Schedules      string `json:"schedules,omitempty"`
	ScheduleSource string `json:"scheduleSource,omitempty"`
	// Config is the engine's config file relative to home, which Compile writes from the repo and
	// the agent can change at runtime (RuntimeSettings reads it). Empty when the engine has none.
	Config string `json:"config,omitempty"`
	// Root for manifest `state:` entries relative to home; each gets <StateRoot>/<name>.
	StateRoot string `json:"stateRoot"`
	// uid/gid the engine runs as; rehydrate (root) hands the home to it so the agent can write.
	RuntimeUID, RuntimeGID int
	// ReadOnlyRoot runs the engine's container with a read-only root filesystem (compose
	// read_only, ECS readonlyRootFilesystem): only its mounts (the home, the shared layers) are
	// writable. For an engine that writes nowhere else; off by default.
	ReadOnlyRoot bool `json:"readOnlyRoot,omitempty"`
}

// Classify returns the first rule matching path (relative to the home), or nil.
func Classify(path string, rules []SnapshotRule) *SnapshotRule {
	for i := range rules {
		if Match(rules[i].Glob, path) && !slices.ContainsFunc(rules[i].Except, func(g string) bool { return Match(g, path) }) {
			return &rules[i]
		}
	}
	return nil
}

// Match is a glob match where a trailing "/**" needs at least one more path segment: "skills/x/**"
// claims files inside skills/x/, never a file named skills/x. (doublestar alone lets "**" match
// zero segments; the rules are written for the stricter meaning, pinned by testdata/classify.json.)
func Match(glob, path string) bool {
	if strings.HasSuffix(glob, "/**") {
		glob = strings.TrimSuffix(glob, "**") + "*/**"
	}
	ok, _ := doublestar.Match(glob, path)
	return ok
}

// CompileContext is what the build hands an engine.
type CompileContext struct {
	Instance *instance.Instance
	// Where the baseline will run; local applies the manifest's engine.local model.
	Target manifest.Target
	// Placement names where exactly (instance placements:); "" is the target's default.
	Placement string
	// Hot-tier seed entries, ranked, already within budget.
	Seed struct{ Memory, User []string }
	// Cold-tier knowledge skill files (path relative to the skills dir → content).
	Knowledge map[string]string
	// Skill dirs (relative to the agent's skills/) left out: an optional secret they need is absent.
	SkipSkills []string
}

// BenchRun is one bench turn's parsed result.
type BenchRun struct {
	Text     string   `json:"text"`
	Tools    []string `json:"tools"`
	ExitCode int      `json:"exitCode"`
	Tokens   *int     `json:"tokens,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// MemoryFormat is how an engine keeps hot-memory entries in a file. Budgets count the UTF-16
// length of File's output, so they depend on the format.
type MemoryFormat interface {
	// Entries splits a file into its entries (untrimmed; empty ones are dropped by the caller).
	Entries(raw string) []string
	File(entries []string) string
}

// Delimited is a MemoryFormat whose entries are joined by a separator.
type Delimited string

func (d Delimited) Entries(raw string) []string  { return strings.Split(raw, string(d)) }
func (d Delimited) File(entries []string) string { return strings.Join(entries, string(d)) }

// ScheduleStatus is one scheduled job as the engine's schedules file records it.
type ScheduleStatus struct {
	ID, Name string
	Enabled  bool
	// LastStatus is the engine's word for the last run ("" before the first); Failed when it was not
	// a success.
	LastStatus    string
	Failed        bool
	LastError     string
	DeliveryError string
	FailureStreak int
	// NextRunAt is zero when unknown.
	NextRunAt time.Time
	// What the review counts of initiative (zero where an engine does not say): the job's state
	// (scheduled, paused, completed…) and why it was paused, whether the agent made it at runtime
	// (AgentMade; CreatedAt when), who (MadeBy: "job:<id>" for a scheduled run's recheck), whether
	// it runs once (OneTime) and its reports held for a person in a row (HeldStreak).
	State        string
	PausedReason string
	AgentMade    bool
	CreatedAt    time.Time
	MadeBy       string
	OneTime      bool
	HeldStreak   int
}

// LogNoise is engine log output already understood, which a review counts but does not flag.
type LogNoise struct {
	Re  *regexp.Regexp
	Why string
}

// LogLevel is the shape of an engine's log line that is an error or a warning though its logger
// writes no level (ERROR, WARNING): a review counts such a line in that engine's agents' logs.
type LogLevel struct {
	Level  string // "error" or "warning"
	Re     *regexp.Regexp
	Unless *regexp.Regexp // optional: a line it also matches is neither
}

// FormatZero is an engine whose format-0 agents kept files that agent.yaml format 1 replaces
// (docs/agent-standard.md); `stormo migrate agent` asks it what they become.
type FormatZero interface {
	MigrateFormatZero(agentDir string) (*Migration, error)
}

// Migration is what an agent's format-0 engine files become: files to write and directories to
// move (relative to the agent's directory), files and directories to remove afterwards, and the
// settings lifted into agent.yaml.
type Migration struct {
	Write  map[string][]byte
	Rename map[string]string
	Remove []string
	Limits manifest.Limits
	// Comments are the engine file's comments on a lifted limit, by limits key.
	Comments map[string]string
	// Schedules from the engine's own schedules file; nil when it had none.
	Schedules []manifest.Schedule
}

// Setting is one setting an agent can change at runtime, read from its engine's config file.
type Setting struct {
	// Key is stable across naps (e.g. home_channel.slack); Value is canonical text (JSON when
	// structured), so two readings of the same setting compare equal.
	Key   string `json:"key"`
	Value string `json:"value"`
	// Sensitive: the setting widens what the agent may do (commands it runs unasked, tools it
	// reaches). It is never accepted automatically.
	Sensitive bool `json:"sensitive,omitempty"`
	// Opaque: the value is a platform identifier (a chat id), not text; the dream does not run the
	// PII scrubber over it (a numeric chat id reads as a phone number).
	Opaque bool `json:"opaque,omitempty"`
}

// RuntimeSettings is an engine whose agents change settings at runtime (a home channel, an
// approved command). Rehydrate rebuilds the config file from the repo on every boot, so the dream
// proposes such changes for review instead (docs/core.md §6); accepting one writes it to the repo.
type RuntimeSettings interface {
	// Settings reads the runtime-changeable settings from the config file (Layout.Config).
	Settings(config []byte) ([]Setting, error)
	// RepoSettings are the same settings as the repo sets them now (agentDir is agents/<id>).
	RepoSettings(a *manifest.Agent, agentDir string) ([]Setting, error)
	// SettingEdit is what accepting s changes in the repo.
	SettingEdit(a *manifest.Agent, s Setting) (*SettingEdit, error)
}

// SettingEdit sets one value in an agent's files: File is "agent.yaml" or an engine file relative
// to the agent's directory (engine/<kind>/…); Path walks mapping keys, and "[k=v]" picks the item of
// a sequence whose k is v (channels: [kind=slack]).
type SettingEdit struct {
	File  string
	Path  []string
	Value any
}

// ScheduleDropper is an engine that can remove jobs from its schedules file by id: rehydrate drops
// the runtime-created jobs a reviewer rejected before merging (Info.RejectedJobs).
type ScheduleDropper interface {
	DropSchedules(body []byte, ids []string) ([]byte, error)
}

// MemoryArchive is an engine that keeps its own copy of the memories beside the hot files (an
// archive the nap carries): rehydrate reads it from the nap to name, in its memory merge report,
// every entry a reviewer rejected that the nap holds, archived as well as hot.
type MemoryArchive interface {
	// ArchivedMemories are the archive's entries, read with read (a path in the home → the nap's
	// body, nil when absent). Never an error: an archive it cannot read has none.
	ArchivedMemories(read func(path string) []byte) []ArchivedMemory
}

// OutcomeEvidence exposes the metadata-only outcome export a dream may ingest.
// The path must be classified Learning; raw conversations are never evidence input.
type OutcomeEvidence interface {
	OutcomePath() string
}

// LearningProposals exposes explicitly selected, scrubbed procedural proposals.
// Private reflection queues remain Raw and are never read by the dream.
type LearningProposals interface {
	LearningProposalsPath() string
}

// PrivateLearningState identifies runtime-owned learning files whose restore must
// remain private even before the runtime applies its permission preparation.
type PrivateLearningState interface {
	PrivateLearningPaths() []string
}

// PrivateLearningTrees identifies private archive data directories. Restored files
// are data (0600), not executable skill bundles; engines restore reviewed modes
// from their own archive manifest when an owner explicitly restores a skill.
type PrivateLearningTrees interface {
	PrivateLearningDirectories() []string
}

// ArchivedMemory is one archive entry: the hot file it belongs to ("memory" or "user") and its
// text as the agent saved it.
type ArchivedMemory struct {
	Target string
	Text   string
}

// Engine turns a manifest into a baseline home directory and knows its runtime layout.
type Engine interface {
	Kind() string
	Layout() *Layout
	// Memory is the format of the hot-memory files (Layout.Memory).
	Memory() MemoryFormat
	// Runtime is how Stormo talks to the running engine.
	Runtime() Runtime
	// Reasoning is the reasoning levels the engine accepts for limits.reasoning.
	Reasoning() []string
	Image(a *manifest.Agent) string
	// Compile returns baseline files relative to the engine home (SOUL, config, skills, plugins,
	// cron, seed memory).
	Compile(a *manifest.Agent, ctx CompileContext) (map[string][]byte, error)
	// Env for the agent container (non-secret), for ECS or a local container, in a stable order.
	Env(a *manifest.Agent, target manifest.Target) *env.Env
	Command(a *manifest.Agent) []string
	Port() int
	HealthCheck() []string
	// EngineOwnedSkills are the skills (by directory name) the engine's image ships itself, as a
	// home records them; read returns a home file's content (path relative to the home) or nil.
	// Naps keep them, but rehydrate and the dream leave them to the image.
	EngineOwnedSkills(read func(path string) []byte) map[string]bool
	// MergeSchedules is the schedules file rehydrate writes: the baseline's jobs (the repo is the
	// source of truth) and the jobs the agent made at runtime (live, from the nap).
	MergeSchedules(baseline, live []byte) ([]byte, error)
	// Schedules reads the engine's schedules file as run status; ReadSchedules as the agent's
	// schedules (definitions only), the inverse of what Compile renders from agent.yaml.
	Schedules(body []byte) ([]ScheduleStatus, error)
	ReadSchedules(body []byte) ([]manifest.Schedule, error)
	LogNoise() []LogNoise
	// LogLevels are the shapes of the engine's lines that are errors or warnings without saying so;
	// nil when its logs carry their level.
	LogLevels() []LogLevel
	// BenchArgv is one bench turn executed inside the agent image; ParseBench reads its output.
	BenchArgv(prompt string) []string
	ParseBench(stdout string, exitCode int) BenchRun
}

// PublishedImage is an engine whose image runs under a local name (Image) and is also published
// to a registry under another. A local start that does not find the image pulls it from there and
// tags it with the local name, so a local build and a published one are the same to compose.
// An engine without one names a registry image in Image, which compose pulls itself.
type PublishedImage interface {
	PublishedImage(a *manifest.Agent) string
}

// VersionValidator is an engine with its own rule for agent.yaml's engine.version and
// engine.image_tag (each is checked when set). An engine without one accepts any non-empty
// version, which manifest loading already requires.
type VersionValidator interface {
	ValidVersion(v string) error
}

// CheckVersion applies e's version rule, if it has one, to the agent's engine.version and
// engine.image_tag.
func CheckVersion(e Engine, a *manifest.Agent) error {
	vv, ok := e.(VersionValidator)
	if !ok {
		return nil
	}
	if err := vv.ValidVersion(a.Engine.Version); err != nil {
		return fmt.Errorf("agents/%s: engine.version %q: %w", a.ID, a.Engine.Version, err)
	}
	if a.Engine.ImageTag != "" {
		if err := vv.ValidVersion(a.Engine.ImageTag); err != nil {
			return fmt.Errorf("agents/%s: engine.image_tag %q: %w", a.ID, a.Engine.ImageTag, err)
		}
	}
	return nil
}

// IsTempSibling reports SQLite journal files that naps never copy.
func IsTempSibling(path string) bool {
	return strings.HasSuffix(path, "-wal") || strings.HasSuffix(path, "-shm") || strings.HasSuffix(path, "-journal")
}
