// Package cli is the needletail binary's commands (docs/needletail.md §2): serve (the container's
// entrypoint), oneshot (the bench), healthcheck (the image's health check, so it needs no curl)
// and version.
package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/camfinc/stormo/internal/needletail/api"
	"github.com/camfinc/stormo/internal/needletail/approvals"
	"github.com/camfinc/stormo/internal/needletail/attach"
	"github.com/camfinc/stormo/internal/needletail/config"
	"github.com/camfinc/stormo/internal/needletail/followup"
	"github.com/camfinc/stormo/internal/needletail/fsx"
	"github.com/camfinc/stormo/internal/needletail/history"
	"github.com/camfinc/stormo/internal/needletail/jail"
	"github.com/camfinc/stormo/internal/needletail/llm"
	"github.com/camfinc/stormo/internal/needletail/lookback"
	"github.com/camfinc/stormo/internal/needletail/loop"
	"github.com/camfinc/stormo/internal/needletail/luau"
	"github.com/camfinc/stormo/internal/needletail/mcp"
	"github.com/camfinc/stormo/internal/needletail/memory"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/privsep"
	"github.com/camfinc/stormo/internal/needletail/runtimelearn"
	"github.com/camfinc/stormo/internal/needletail/sandbox"
	"github.com/camfinc/stormo/internal/needletail/sched"
	"github.com/camfinc/stormo/internal/needletail/secrets"
	"github.com/camfinc/stormo/internal/needletail/sessions"
	"github.com/camfinc/stormo/internal/needletail/skillrun"
	"github.com/camfinc/stormo/internal/needletail/skills"
	"github.com/camfinc/stormo/internal/needletail/slack"
	"github.com/camfinc/stormo/internal/needletail/stt"
	"github.com/camfinc/stormo/internal/needletail/telegram"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/voice"
	"github.com/camfinc/stormo/internal/needletail/web"
	"github.com/camfinc/stormo/internal/needletail/wire"
	"github.com/camfinc/stormo/pkg/elevenlabs"
)

// Version is set at build time (-ldflags -X).
var Version = "dev"

const usage = `usage: needletail <command>

  serve                                   run the agent: its API on $NEEDLETAIL_API_PORT (default 8642)
  oneshot -q <prompt> [--format stream-json|text]
                                          one turn in a new session, then exit (the bench)
  healthcheck                             exit 0 when the local API answers /health
  luau check <file>                       validate a .luau tool's, handler's or script's header and compile it
  luau reference                          print the Luau functions tools may call (markdown)
  luau run <tool.luau> --home <dir> [--args <json>]
                                          run a tool as luau_test does (reads only) in a home; print its answer
  lookback [--since 7d] [--json] [--home <dir>]
                                          the work the agent repeats by hand: its inline programs by theme, its jobs' runs
  version                                 print the version
`

// Shutdown budget: turns get this long to finish after SIGTERM before they are cancelled.
const drainTurns = 20 * time.Second

// Run runs one command; ctx ends serve (main cancels it on SIGTERM/SIGINT). It returns the exit
// code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	// `docker run <image> needletail oneshot …` (the bench's argv) reaches the entrypoint with the
	// binary's own name first.
	if len(args) > 0 && args[0] == "needletail" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "jail":
		// not in the usage: how the runtime starts the agent's commands (jail.Launcher)
		return jail.Main(args[1:], stderr)
	case "sqlite":
		// not in the usage: sqlite_query's helper, which the runtime starts (luau/sqlite.go)
		return luau.SQLiteChild(os.Stdin, stdout)
	case "serve":
		return serve(ctx, args[1:], stderr)
	case "oneshot":
		return oneshot(ctx, args[1:], stdout, stderr)
	case "healthcheck":
		return healthcheck(stderr)
	case "luau":
		return luauCommand(ctx, args[1:], stdout, stderr)
	case "lookback":
		return lookbackCommand(args[1:], stdout, stderr)
	case "version", "--version":
		fmt.Fprintln(stdout, "needletail", Version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "needletail: unknown command %q\n%s", args[0], usage)
	return 2
}

// runtime is everything a turn needs, built once per process.
type runtime struct {
	cfg   *config.Config
	sec   *secrets.Secrets
	red   *secrets.Redactor
	store *sessions.Store
	agent *loop.Agent
	sched *sched.Scheduler
	// followUps are the agent's one-time follow-ups (followup): its tool works in every command;
	// serve fires them
	followUps *followup.Queue
	luau      *luau.Runtime // nil when the Luau engine could not start
	logger    *log.Logger
	// guide is the system prompt's guide section (guide.go), rendered at boot and again once
	// the Slack gateway runs
	guide     guide
	guideText atomic.Pointer[string]
	// jail is how the agent's commands are confined, as the activity reports it (jailFor)
	jail string
	// dmUsers holds the Slack gateway's KnownDMUser once it runs (the memory's audiences)
	dmUsers *atomic.Pointer[func(channel string) string]
	// operators are the owner's own conversations (the memory's audiences): a oneshot's, marked
	// by this process when it creates it
	operators *operators
	// approvals are serve's human approvals (approvals.go; nil in a oneshot, and until serve
	// starts them): what a tainted run or a risky command needs a person for
	approvals atomic.Pointer[approvals.Service]
	// jobOrigin is a conversation's origin as cronjob_manage stamps it on the jobs made there.
	jobOrigin func(session string) json.RawMessage
	// risky are the risky-command rules (approvals.commands over the defaults)
	risky *approvals.Commands
	// files are people's uploads (files/<conversation>/; view_file, the Slack gateway's)
	files *attach.Store
	// speaker speaks in the agent's voice and voiceReplies are the turns that asked to answer
	// with a voice note (tts:, §4.9); nil: the agent has no voice
	speaker      *voice.Speaker
	voiceReplies *voice.Replies
	// core is the core's MCP client once serve connects (nil: not on a core)
	core atomic.Pointer[mcp.Client]
	// scan is approvals.endorse's exit scan and entry filter (scan.go); nil when off
	scan *scanner
}

// operators are the conversations (their roots) this process started for the owner: a oneshot's.
// Kept in memory only, never read from a session's source, which the API or a file could claim.
type operators struct{ m sync.Map }

func (o *operators) mark(root string) { o.m.Store(root, true) }

func (o *operators) has(root string) bool {
	if o == nil {
		return false
	}
	_, ok := o.m.Load(root)
	return ok
}

// setGuide renders the guide section the turns read.
func (rt *runtime) setGuide() {
	text := rt.guide.render()
	rt.guideText.Store(&text)
}

// boot loads the config, takes the secrets out of the env (§4.2) and builds the agent.
func boot(home string, stderr io.Writer) (*runtime, error) {
	cfg, err := config.Load(home, os.Getenv)
	if err != nil {
		return nil, err
	}
	environ := os.Environ()
	sec := secrets.Load(&cfg.Config, environ)
	red := secrets.NewRedactor(sec, environ)
	sec.Scrub()
	// uid 10000 has no passwd entry: everything the runtime starts lives in the agent's home
	_ = os.Setenv("HOME", cfg.Home)
	logger := log.New(red.Writer(stderr), "", log.LstdFlags|log.LUTC)
	logf := func(s string) { logger.Println(s) }
	self := executable()
	// Started as root (the image), the runtime lays the home out and drops to its own user before
	// anything else touches the home; the agent's commands then run as another (§7).
	split, err := privsep.Enter(cfg.Home, cfg.StateRoot, logf)
	if err != nil {
		return nil, err
	}
	// Scrub changes only this process' own copy of the env: the kernel still shows the env it
	// started with in /proc/<pid>/environ, which a terminal command (same uid) could read.
	if err := undumpable(); err != nil {
		logf(fmt.Sprintf("could not hide the process from same-user readers (prctl): %v", err))
	}

	eps := []llm.Endpoint{}
	for _, e := range cfg.Endpoints() {
		eps = append(eps, llm.Endpoint{BaseURL: e.BaseURL, Key: sec.Get(e.KeyEnv), Model: e.Model})
	}
	client := &llm.Client{Endpoints: eps, Reasoning: cfg.Reasoning, Log: logf, Vision: cfg.VisionMode()}
	store, err := sessions.Open(cfg.SessionsDir(), red.Redact)
	if err != nil {
		return nil, err
	}
	plain := cfg.Approvals.PlainScreened()
	store.PlainScreened = plain
	// The memory (§4.6): RECORDS.md read and reconciled with the hot files rehydrate wrote, before
	// the first turn. Secret values are refused in it, as in skills.
	mem := &memory.Store{Home: cfg.Home, Limits: map[string]int{memory.TargetMemory: cfg.Memory.MemoryCharLimit, memory.TargetUser: cfg.Memory.UserCharLimit},
		Anywhere: cfg.MemoryAnywhere(), Off: cfg.ScrubOff(), Check: tools.SecretCheck(red.Redact), Log: logf}
	dmUser := &atomic.Pointer[func(channel string) string]{}
	ops := &operators{}
	knownDM := func(channel string) string {
		if f := dmUser.Load(); f != nil {
			return (*f)(channel)
		}
		return ""
	}
	mem.Where = audiences(store, knownDM, ops)
	if err := mem.Open(); err != nil {
		logf(fmt.Sprintf("memory: %v", err))
	}
	scrubber := cfg.Scrubber()
	env := tools.Env{
		Home:           cfg.Home,
		Sandbox:        sandbox.Sandbox{Home: cfg.Home, Shared: cfg.SharedRoots()},
		CommandTimeout: cfg.CommandTimeout(),
		Environ:        func() []string { return sec.Clean(os.Environ()) },
		Memory:         mem,
		Skills:         &skills.Library{Home: cfg.Home, Generated: cfg.Skills.Generated, Check: tools.SecretCheck(red.Redact)},
		Redact:         red.Redact,
		Flag:           func(text string) []string { _, found := scrubber.Scrub(text); return found },
		LongestSecret:  red.Longest,
		// a run that may not obey what it handles, or a conversation that took such words in,
		// defers no work (docs/needletail.md §7)
		Untrusted: untrustedRun(store),
		// a conversation that took in web content the entry screen passed makes no durable change
		// on its own (docs/needletail.md §7, "Screened web content")
		Screened: func(_ context.Context, session string) string { return store.Screened(session) },
		// SharedWrite (the core's fs_note after a /shared write) is set by connectCore.
	}
	// A tainted run's commands get neither the core's credentials (they would write to the core
	// directly) nor the Luau http_secrets (docs/needletail.md §7).
	env.TaintedDrop = append([]string{}, secrets.Passthrough...)
	for _, h := range cfg.Luau.HTTPSecrets {
		env.TaintedDrop = append(env.TaintedDrop, h.Env)
	}
	// Background processes (terminal background: true): the conversation's (its root), killed
	// when it is deleted or ends for good, at their lifetime, and at shutdown.
	procs := &tools.Processes{Lifetime: cfg.BackgroundLifetime(), Log: logf}
	env.Processes = procs
	conv := conversationOf(store)
	env.Conversation = func(session string) string {
		root, _, _ := conv(session)
		return root
	}
	store.OnGone(procs.EndConversation)
	if split.Exec != nil {
		env.Agent = &tools.User{UID: uint32(split.Exec.ExecUID), GID: uint32(split.Exec.RuntimeGID)}
		// /tmp is outside the jail and, with a read-only root filesystem, not writable
		env.TmpDir = filepath.Join(cfg.Home, jail.TmpDir)
	}
	// The jail (§7): the agent's commands confined to the home and the shared layers.
	js := jailFor(split.Exec != nil, jailSpec(cfg), jail.ABI, self, os.Getenv, logf)
	env.Jail = js.launcher
	agent := &loop.Agent{Learning: &runtimelearn.Store{Home: cfg.Home, Trusted: store.WithTrusted}, Cfg: cfg, LLM: client, Store: store, Tools: tools.NewRegistry(tools.Builtins()...), Env: env, Log: logf}
	recall := recaller(cfg.Memory.Recall, mem, store, logf)
	agent.Recall = recall.BlockWeb
	// One-time follow-ups (§4.12): in the conversation they are made in, as the runtime knows it.
	fu := followup.New(followup.Options{Home: cfg.Home, Location: cfg.Location, Log: logf, Redact: red.Redact,
		Check: tools.SecretCheck(red.Redact), ScanPrompt: sched.ScanPrompt, Origin: followUpOrigin(store, mem.Where), MinDelay: followUpMinDelay, Backoff: followUpBackoff})
	agent.Tools.Add(fu.Tool())
	// session_search (§4.5): the agent's past conversations, in the turn's audience; indexed at
	// the first search, then only what was appended since
	agent.Tools.Add(history.Tool(&history.Index{Dir: cfg.SessionsDir(), Log: logf}, searchable(mem.Where, conv, knownDM, ops), store.MarkUntrusted))
	lr := startLuau(cfg, sec, red, mem, env.Skills, agent, logf)
	if lr != nil {
		lr.FollowUps = fu // follow_up and nt.followup, in the run's conversation
	}
	// The scheduler (§4.7): its tool works in every command; serve gives it turns and ticks it.
	// Cron expressions run on the agent's wall clock: needletail.yaml's timezone, else TZ, else UTC.
	// A run's tool list is taken once the Luau tools are found again: the registry holds what the
	// last turn found, nothing before the first turn after a boot.
	jobTools := func() []string {
		if agent.Refresh != nil {
			agent.Refresh(context.Background())
		}
		return agent.Tools.Names()
	}
	agent.PlainScreened = plain
	opts := sched.Options{Outbound: func() messaging.OutboundScreen { return agent.Outbound }, PlainScreened: plain, Home: cfg.Home, Skills: env.Skills, Tools: jobTools, Env: env,
		End: store.End, Location: cfg.Location, Log: logf, RepoJobs: cfg.Schedules.Repo, OnDelivery: deliveryLearning(agent, logf),
		Model: jobModels(cfg, sec, client)}
	if lr != nil {
		opts.Luau = lr.RunScript
		opts.OnSchedule = luau.Events{RT: lr}.OnSchedule // the agent's on_schedule handlers (§5.5)
	}
	s := sched.New(opts)
	agent.MaintenancePolicy = func() (skills.MaintenancePolicy, error) {
		refs, err := s.SkillReferences()
		if err != nil {
			return skills.MaintenancePolicy{}, err
		}
		policy := skills.MaintenancePolicy{StaleAfter: 14 * 24 * time.Hour, ArchiveAfter: 30 * 24 * time.Hour}
		for _, name := range refs {
			skill, err := env.Skills.Find(name)
			if err != nil {
				return policy, fmt.Errorf("scheduled skill reference cannot be resolved")
			}
			policy.Protected = append(policy.Protected, skill.Dir)
		}
		return policy, nil
	}
	agent.Tools.Add(s.Tool(origin(store)))
	agent.Tools.Add(s.NextLookToolDef()) // job-only: offered to the runs of a self-steering job
	agent.Tools.Add(s.RecheckToolDef())  // job-only: offered to the runs of jobs agent.yaml allows (rechecks)
	// skill_models (§4.6): a pinned skill's work runs on its own model, handed over by skill_run;
	// skill_view tells the agent so, except in the hand-off's own run
	if len(cfg.SkillModels) > 0 {
		sr := skillrun.Options{Pins: cfg.SkillModels, Skills: env.Skills, Client: skillModels(cfg, sec, client), Store: store, Run: agent.Run,
			Exclude: []string{followup.ToolName, voice.ToolName}, Log: logf}
		env.Skills.Pinned = func(session string, sk skills.Skill) string {
			if handOff(store, session) {
				return ""
			}
			return sr.Note(sk)
		}
		agent.Tools.Add(sr.Tool())
	}
	// people's uploads (§4.9, §6): the gateway keeps them, view_file looks at a conversation's own
	files := &attach.Store{Home: cfg.Home, Retention: cfg.FileRetention(), Log: logf}
	agent.Tools.Add(files.Tool(slack.Neutralise))
	// …and file_share hands one to another agent through the shared space (never a marked one)
	agent.Tools.Add(files.ShareTool())
	// the public web (§4.5): a page's readable text; what it says marks the run (§7)
	agent.Tools.Add(web.ExtractTool(&web.Fetcher{CoreURLs: coreURLs(cfg)}, slack.Neutralise, trustedHosts(cfg)))
	if s := startSearch(cfg, sec, os.Getenv, logf); s != nil {
		agent.Tools.Add(web.SearchTool(s, slack.Neutralise))
	}
	// the agent's voice (§4.9): voice notes it may answer with, and picking a voice of its own
	speaker, replies := startVoice(cfg, sec, os.Getenv, logf), &voice.Replies{Root: store.Root}
	if speaker != nil {
		agent.Tools.Add(voice.Tool(speaker, replies, voice.Picking{Language: cfg.TTS.Language, Persona: cfg.TTS.Persona, Taken: cfg.TTS.Taken, Neutralise: slack.Neutralise}))
	}
	rt := &runtime{cfg: cfg, sec: sec, red: red, store: store, agent: agent, sched: s, followUps: fu, luau: lr, logger: logger, dmUsers: dmUser, operators: ops,
		jail: js.state, files: files, speaker: speaker, voiceReplies: replies,
		guide: guide{Home: cfg.Home, Shared: cfg.SharedRoots(), Split: split.Exec != nil, Jailed: js.launcher != nil, TmpDir: env.TmpDir, Luau: lr != nil, Grants: cfg.Luau.Grants, LuauTimeout: cfg.Limits.LuauTimeout,
			ScriptTimeout: cfg.Limits.ScriptTimeout, Recall: recall.Auto, Voice: speaker != nil, VoiceSeconds: voiceSeconds(speaker),
			CommandTimeout: cfg.Limits.CommandTimeout, BackgroundLifetime: cfg.BackgroundLifetime(), Machine: machineProbe(cfg.Home),
			MarkedInternal: cfg.Approvals.Internal(), TaintedCommands: js.launcher != nil && js.abi >= jail.TaintedABI,
			ScreenedWeb: webFilter(cfg.Approvals) && !plain, PlainWeb: webFilter(cfg.Approvals) && plain, ScreenedMinutes: screenedMinutes(cfg.Approvals),
			Agent: cfg.Agent, Unit: cfg.Unit, Core: cfg.Core != nil, Clock: cfg.Location.String(), TerminalTZ: os.Getenv("TZ"),
			StateRoot: stateRoot(cfg.StateRoot)}}
	rt.jobOrigin = origin(store)
	agent.Waiting = rt.turnNotes // approvals' waiting requests (once they start) and jobs' health
	// the manual first (manual.go): the guide names only the pages written
	written, err := writeManual(cfg.Home, manualPages(rt.guide), logf)
	if err != nil {
		logf(fmt.Sprintf("manual: %v: the guide names the pages written", err))
	}
	rt.guide.Manual = written
	// the exit scan and the entry filter (approvals.endorse.exit, .filter): set before any turn
	if rt.scan = startScanner(rt); rt.scan != nil {
		rt.agent.Env.ScreenIn = rt.scan.entry
		rt.agent.Env.ScreenNote = rt.scan.screenNote
		rt.agent.Outbound = rt.scan.outbound
	}
	rt.setGuide()
	// what a gate holds for a person goes to the approvals (serve's; refused without them), and a
	// risky command needs one in any conversation (docs/needletail.md §7)
	rt.risky = riskyCommands(cfg.Approvals, logf)
	agent.Env.Approve = rt.approve
	agent.Env.Risky = rt.risky.Match
	if lr != nil {
		// a script's core write or send from a tainted run, put to a person as the same call
		lr.Approve = func(ctx context.Context, session, tool string, args json.RawMessage, need *messaging.ApprovalNeeded) (any, error) {
			env := rt.agent.Env
			env.Session = session
			return rt.approve(ctx, &env, tool, args, need)
		}
	}
	// the guide comes first among the sections, before a channel's guidance
	agent.Sections = append([]func() string{func() string { return *rt.guideText.Load() }}, agent.Sections...)
	return rt, nil
}

// webFilter is whether the owner's screen judges what the web brings in (approvals.endorse.filter).
func webFilter(a *wire.ApprovalsConfig) bool { return a != nil && a.Endorse != nil && a.Endorse.Filter }

// recaller is the per-turn recall (§4.6) as needletail.yaml's memory.recall sets it: on for user
// turns and off for scheduled runs unless it says otherwise.
func recaller(c *wire.RecallConfig, mem *memory.Store, store *sessions.Store, logf func(string)) *memory.Recaller {
	rc := &memory.Recaller{Store: mem, Root: store.Root, Auto: true, Log: logf,
		NoWeb: func(session string) bool {
			return !store.PlainScreened && handOff(store, session) && store.Screened(session) == ""
		}}
	if c != nil {
		rc.Auto = c.Auto == nil || *c.Auto
		rc.Jobs, rc.Max, rc.Budget = c.Jobs, c.Max, c.Budget
	}
	return rc
}

// audiences is the memory's audience of a session's turns (memory.Audience, docs/needletail.md
// §4.6), from the runtime's own records, never the model's words: the session's root and source.
// A Slack thread's is its channel's scope, a Slack DM's its person's (the gateway's, dmUser: ""
// while it does not know them, and then nothing is saved "here"): only the gateway makes them,
// the API refusing the slack- ids and any conversation of source slack (api.Reserved). A
// oneshot's (the owner at the command line) is the operator's, known from ops, which this process
// marks when it creates the oneshot, never from a session's source ("cli" in a file is no one's).
// Every other turn (the API's runs, which the owner's chat and the core's wakes share; a
// scheduled job; a schedule's script) has none: the agent-wide records only. A session the store
// does not know yet (a message's handlers run before its turn creates it) is read from its id
// when it is a Slack one.
func audiences(store *sessions.Store, dmUser func(channel string) string, ops *operators) func(session string) memory.Audience {
	return func(session string) memory.Audience {
		root, source, ok := conversationOf(store)(session)
		if !ok {
			root, source = session, sourceFromID(session)
		}
		return audienceOf(root, source, dmUser, ops)
	}
}

// sourceFromID is the source of a chat conversation the store does not know yet (a message's
// handlers run before its turn creates it), read from its id: slack-…, telegram-…; "" for others.
func sourceFromID(session string) string {
	switch {
	case strings.HasPrefix(session, "slack-"):
		return slack.Source
	case strings.HasPrefix(session, "telegram-"):
		return telegram.Source
	}
	return ""
}

// chatSource: a source whose conversations are a chat gateway's (Slack, Telegram).
func chatSource(source string) bool { return source == slack.Source || source == telegram.Source }

// audienceOf is the audience of the conversation whose root and source these are (audiences).
func audienceOf(root, source string, dmUser func(channel string) string, ops *operators) memory.Audience {
	if ops.has(root) {
		return memory.Audience{Operator: true}
	}
	if source == telegram.Source {
		// a private chat is its person's (its id is theirs), a group (or a topic of it) the chat's
		chat, topic, ok := telegram.Origin(root)
		switch {
		case !ok:
			return memory.Audience{}
		case chat > 0 && topic == 0:
			return memory.Audience{Scope: memory.DMScope(telegram.UserID(chat)), Conv: root}
		}
		return memory.Audience{Scope: memory.ChannelScope("telegram:" + strconv.FormatInt(chat, 10)), Conv: root}
	}
	if source != slack.Source {
		return memory.Audience{}
	}
	channel, thread, ok := slack.Origin(root)
	if !ok {
		return memory.Audience{}
	}
	if thread != "" {
		return memory.Audience{Scope: memory.ChannelScope(channel), Conv: root}
	}
	a := memory.Audience{Conv: root}
	if p := dmUser(channel); p != "" {
		a.Scope = memory.DMScope(p)
	}
	return a
}

// conversationOf is the conversation a session speaks for: its root and that root's source; for a
// hand-off's session (skill_run) its caller's, so what it saves, searches, schedules and sends
// "here" is as the caller's would be. ok is false for a session the store does not know; a
// hand-off whose caller is gone is its own (no one's audience, no origin).
func conversationOf(store *sessions.Store) func(session string) (root, source string, ok bool) {
	return func(session string) (string, string, bool) {
		root, ok := store.Root(session)
		if !ok {
			return "", "", false
		}
		h, _ := store.Get(root)
		if h.Caller != "" {
			if c, ok := store.Get(h.Caller); ok {
				return c.ID, c.Source, true
			}
		}
		return root, h.Source, true
	}
}

// handOff is whether session is a hand-off's (skill_run): a run with no person and no later turn.
func handOff(store *sessions.Store, session string) bool {
	root, ok := store.Root(session)
	if !ok {
		return false
	}
	h, _ := store.Get(root)
	return h.Source == skillrun.Source
}

// searchable is session_search's audience (docs/needletail.md §4.5): which past conversations a
// turn in session may see, by the memory's audiences (the runtime's, never the model's words).
// The owner's own turn (a oneshot) sees every one. A Slack DM or thread sees the conversations
// of its scope (this DM's person, this channel's threads) and itself (a DM whose person the
// gateway has not seen yet: only itself). A turn with no audience sees conversations with none of
// its own kind, never a Slack one: a scheduled run (source cron) the scheduled runs' only, any other
// (the API's runs: the owner's chat and the core's wakes) the API's, never a scheduled run's.
// An earlier oneshot's conversation (source cli: the owner's, which may have searched every
// scope) is only the owner's. conv is a session's conversation (conversationOf): a hand-off's is
// its caller's, whether it searches or is found; one whose caller is gone is only the owner's.
func searchable(who func(session string) memory.Audience, conv func(session string) (root, source string, ok bool), dmUser func(channel string) string, ops *operators) func(session string) history.Visible {
	return func(session string) history.Visible {
		me := who(session)
		_, mine, _ := conv(session)
		cron := mine == followup.SourceCron
		return func(root, source string) bool {
			if me.Operator {
				return true
			}
			if source == skillrun.Source {
				r, s, ok := conv(root)
				if !ok || s == skillrun.Source {
					return false
				}
				root, source = r, s
			}
			if source == followup.SourceOneshot || ops.has(root) {
				return false
			}
			if _, _, ok := slack.Origin(root); source == slack.Source && !ok {
				return false // a Slack conversation whose channel cannot be told: no one's but the owner's
			}
			if _, _, ok := telegram.Origin(root); source == telegram.Source && !ok {
				return false
			}
			a := audienceOf(root, source, dmUser, ops)
			switch {
			case me.Scope != "":
				return a.Scope == me.Scope || a.Conv == me.Conv
			case me.Conv != "":
				return a.Conv == me.Conv
			}
			return a.Scope == "" && a.Conv == "" && (source == followup.SourceCron) == cron
		}
	}
}

// startSearch is web_search's provider (needletail.yaml web.search): nil when there is none, its
// key is missing, or the test override (web.SearchURLEnv) is not a loopback address.
func startSearch(cfg *config.Config, sec *secrets.Secrets, getenv func(string) string, logf func(string)) *web.Searcher {
	if cfg.Web == nil || cfg.Web.Search == nil {
		return nil
	}
	p := cfg.Web.Search.Provider
	key := sec.Get(wire.SearchKeyEnv(p))
	if key == "" {
		logf(fmt.Sprintf("web search: no web_search: %s is missing", wire.SearchKeyEnv(p)))
		return nil
	}
	base := getenv(web.SearchURLEnv)
	if err := web.CheckSearchURL(base); err != nil {
		logf(fmt.Sprintf("web search: no web_search: %v", err))
		return nil
	}
	return &web.Searcher{Provider: p, Key: key, BaseURL: base, MaxResults: cfg.Web.Search.MaxResults}
}

// voiceSeconds is the longest note the speaker makes (0 without one).
func voiceSeconds(sp *voice.Speaker) int {
	if sp == nil {
		return 0
	}
	return sp.Limit()
}

// VoiceURLEnv overrides the voice provider's URL for tests only: it must be a loopback address.
const VoiceURLEnv = "NEEDLETAIL_VOICE_API_URL"

// startVoice is the agent's voice (needletail.yaml tts, §4.9): nil when it has none, its key is
// missing, or the test override is not a loopback address.
func startVoice(cfg *config.Config, sec *secrets.Secrets, getenv func(string) string, logf func(string)) *voice.Speaker {
	t := cfg.TTS
	if t == nil {
		return nil
	}
	key := sec.Get(t.TTSKeyEnv())
	if key == "" {
		logf(fmt.Sprintf("voice: the agent does not speak: %s is missing", t.TTSKeyEnv()))
		return nil
	}
	base := getenv(VoiceURLEnv)
	if err := elevenlabs.CheckURL(base); err != nil {
		logf(fmt.Sprintf("voice: the agent does not speak: %v", err))
		return nil
	}
	sp := &voice.Speaker{Client: &elevenlabs.Client{BaseURL: base, Key: key}, Voice: t.Voice, VoiceName: t.VoiceName, Model: t.Model,
		Stability: t.Stability, Similarity: t.Similarity, MaxSeconds: t.MaxSeconds, Home: cfg.Home,
		Logf: func(format string, a ...any) { logf(fmt.Sprintf(format, a...)) }}
	sp.Load()
	return sp
}

// coreURLs are the core's and its relay's addresses (SWARM_CORE_URL, the MCP and ingest URLs):
// the agent's outbound HTTP (Luau's, web_extract's) never reaches them.
func coreURLs(cfg *config.Config) []string {
	var out []string
	if u := os.Getenv("SWARM_CORE_URL"); u != "" {
		out = append(out, u)
	}
	if cfg.Core != nil {
		out = append(out, cfg.Core.MCPURL, cfg.Core.IngestURL)
	}
	return out
}

// trustedHosts are the documentation sites whose pages web_extract reads without marking the run
// (web.trusted_hosts; none unless the owner lists them).
func trustedHosts(cfg *config.Config) []string {
	if cfg.Web == nil {
		return nil
	}
	return cfg.Web.TrustedHosts
}

// luauGroup is the registry group of the Luau tools (found again every turn).
const luauGroup = "luau"

// startLuau gives the agent its Luau tools (§5): found in its skills every turn, checked when
// skill_manage writes one, dry-run by luau_test, and run by schedules. Without the engine the
// agent runs without them.
func startLuau(cfg *config.Config, sec *secrets.Secrets, red *secrets.Redactor, mem *memory.Store, lib *skills.Library,
	agent *loop.Agent, logf func(string)) *luau.Runtime {
	eng, err := luau.Shared()
	if err != nil {
		logf(fmt.Sprintf("luau: the engine did not start, no Luau tools: %v", err))
		return nil
	}
	layers := []string{"group"}
	if cfg.Unit != "" {
		layers = append(layers, cfg.Unit)
	}
	lr := &luau.Runtime{Runner: eng, PlainScreened: cfg.Approvals.PlainScreened(), Home: cfg.Home, SharedDir: cfg.SharedDir, Layers: layers, Grants: cfg.Luau.Grants,
		HTTPSecrets: cfg.Luau.HTTPSecrets, AskFor: cfg.Luau.Approve, Secret: sec.Get, Memory: mem, Redact: red.Redact, Log: logf,
		Agent: cfg.Agent, Untrusted: agent.Env.Untrusted, Screened: agent.Env.Screened, Conversation: agent.Env.Conversation,
		LuauTimeout: time.Duration(cfg.Limits.LuauTimeout) * time.Second, ScriptTimeout: time.Duration(cfg.Limits.ScriptTimeout) * time.Second}
	lr.CoreURLs = coreURLs(cfg)
	lr.SQLite = sqliteHelper(agent.Env.Agent)
	// handler runs are hooked like tool calls, to whatever observes the turns (the core's hooks
	// connect after boot)
	lr.Observer = func() luau.HookObserver { return agent.Observer }
	reserved := func(name string) bool { return agent.Tools.Taken(luauGroup, name) }
	lib.CheckLuau = func(rel string, body []byte) error { return lr.CheckFile(context.Background(), rel, body) }
	lib.LuauTools = func(dir string) []skills.ToolStatus {
		return append(lr.Status(context.Background(), dir, reserved), lr.HandlerStatus(context.Background(), dir)...)
	}
	agent.Refresh = func(ctx context.Context) { agent.Tools.SetGroup(luauGroup, lr.Tools(ctx, reserved)) }
	agent.Tools.Add(lr.TestTool(reserved), luau.ReferenceTool())
	return lr
}

// luauRun is `needletail luau run <tool.luau> --home <dir> [--args <json>]`: the tool run as
// luau_test runs it (its own caps granted; writes, http, core calls and sends refused: reads and
// sqlite_query work) against the home given, printing its answer as JSON (exit 0) or its error
// (exit 1). For a developer trying a tool on a fixture home, and the instance's tests.
func luauRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("needletail luau run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	home := fs.String("home", "", "the home the tool runs in (required)")
	in := fs.String("args", "{}", "the tool's arguments, a JSON object")
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: needletail luau run <tool.luau> --home <dir> [--args <json>]")
		return 2
	}
	file := args[0]
	if err := fs.Parse(args[1:]); err != nil || *home == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: needletail luau run <tool.luau> --home <dir> [--args <json>]")
		return 2
	}
	if !json.Valid([]byte(*in)) || !strings.HasPrefix(strings.TrimSpace(*in), "{") {
		fmt.Fprintln(stderr, "needletail luau run: --args must be a JSON object")
		return 2
	}
	body, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintf(stderr, "needletail luau run: %v\n", err)
		return 1
	}
	h, err := luau.ParseHeader(body, true)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", file, err)
		return 1
	}
	dir, err := filepath.Abs(*home)
	if err != nil {
		fmt.Fprintf(stderr, "needletail luau run: %v\n", err)
		return 1
	}
	eng, err := luau.Shared()
	if err != nil {
		fmt.Fprintf(stderr, "needletail luau run: %v\n", err)
		return 1
	}
	lr := &luau.Runtime{Runner: eng, Home: dir, Grants: h.Caps, SQLite: sqliteHelper(nil), NoAudit: true}
	res, _, err := lr.Exec(ctx, luau.Exec{Name: h.Name, Session: "luau-run", Source: body, Header: h, Args: json.RawMessage(*in), DryRun: true})
	if err != nil {
		fmt.Fprintf(stderr, "needletail luau run: %v\n", err)
		return 1
	}
	if res.Stdout != "" {
		fmt.Fprint(stderr, res.Stdout)
	}
	if res.Err != nil {
		fmt.Fprintf(stderr, "%s: %s: %s\n", file, res.Err.Code, res.Err.Msg)
		return 1
	}
	fmt.Fprintln(stdout, string(res.Value))
	return 0
}

// lookbackCommand is `needletail lookback`: the inline programs the agent's conversations wrote
// since --since (a duration in days or hours, or a date), by theme, and its jobs' runs
// (lookback.Scan; read only, beside a serving runtime too).
func lookbackCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("needletail lookback", flag.ContinueOnError)
	fs.SetOutput(stderr)
	home := fs.String("home", "", "agent home (default $AGENT_HOME, else /opt/data)")
	sinceArg := fs.String("since", "7d", "how far back: 7d, 36h, or a date (2026-12-01)")
	asJSON := fs.Bool("json", false, "the report as JSON")
	all := fs.Bool("all", false, "every theme, not only those repeated")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	since, err := sinceTime(*sinceArg, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "needletail lookback: %v\n", err)
		return 2
	}
	dir := *home
	if dir == "" {
		dir = os.Getenv("AGENT_HOME")
	}
	if dir == "" {
		dir = "/opt/data"
	}
	rep, err := lookback.Scan(filepath.Join(dir, "sessions"), since)
	if err != nil {
		fmt.Fprintf(stderr, "needletail lookback: %v\n", err)
		return 1
	}
	if !*all {
		rep.Themes = slices.DeleteFunc(rep.Themes, func(t lookback.Theme) bool { return !t.Repeated() })
	}
	if *asJSON {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	fmt.Fprintf(stdout, "since %s: %d conversations read (%d marked, left out), %d inline programs\n", rep.Since, rep.Sessions, rep.Marked, rep.Programs)
	for _, t := range rep.Themes {
		fmt.Fprintf(stdout, "\n%s: %d programs (%d different) in %d conversations, %d jobs, %d days; %d failed",
			t.Key, t.Programs, t.Distinct, t.Roots, t.Jobs, t.Days, t.Failed)
		if t.Screened > 0 {
			fmt.Fprintf(stdout, ", %d with screened web content", t.Screened)
		}
		fmt.Fprintf(stdout, "\n  ops: %s\n  first %s, last %s\n", strings.Join(t.Ops, ", "), t.First, t.Last)
	}
	if len(rep.Themes) == 0 {
		fmt.Fprintln(stdout, "\nno theme repeated (three conversations, two jobs or three days)")
	}
	if len(rep.Jobs) > 0 {
		fmt.Fprintln(stdout, "\njobs: runs, runs with a program, programs a run, median tool calls a run")
		for _, j := range rep.Jobs {
			fmt.Fprintf(stdout, "  %s: %d runs, %d with a program, %.2f a run, %.1f calls\n", j.ID, j.Runs, j.RunsWithPrograms, j.ProgramsPerRun, j.MedianCalls)
		}
	}
	return 0
}

// sinceTime reads --since: Nd, Nh, or a date (UTC).
func sinceTime(s string, now time.Time) (time.Time, error) {
	if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && strings.HasSuffix(s, "d") && n > 0 {
		return now.Add(-time.Duration(n) * 24 * time.Hour), nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("--since %q: 7d, 36h or a date (2026-12-01)", s)
}

// sqliteHelper makes the command of sqlite_query's helper: the runtime's own binary as
// `needletail sqlite`, with no environment, from /, as the agent's commands' user when the uid
// split is on (the helper confines itself further: luau/sqlite_child.go). nil when the binary is
// not found.
func sqliteHelper(user *tools.User) func() *exec.Cmd {
	path, err := os.Executable()
	if err != nil {
		return nil
	}
	return func() *exec.Cmd {
		cmd := exec.Command(path, "sqlite")
		cmd.Env, cmd.Dir = []string{}, "/"
		if user != nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: user.UID, Gid: user.GID, Groups: []uint32{}}}
		}
		return cmd
	}
}

// luauCommand is `needletail luau check <file>`, `needletail luau run …` and `needletail luau reference`.
func luauCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "reference" {
		fmt.Fprint(stdout, luau.Reference())
		return 0
	}
	if len(args) > 0 && args[0] == "run" {
		return luauRun(ctx, args[1:], stdout, stderr)
	}
	if len(args) != 2 || args[0] != "check" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	file := args[1]
	body, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintf(stderr, "needletail luau check: %v\n", err)
		return 1
	}
	eng, err := luau.Shared()
	if err != nil {
		fmt.Fprintf(stderr, "needletail luau check: %v\n", err)
		return 1
	}
	lr := &luau.Runtime{Runner: eng}
	// A tool (…/tools/<name>.luau) needs a tool's header, a handler (…/handlers/<name>.luau) a
	// handler's; any other file a script's.
	slash := filepath.ToSlash(file)
	tool := strings.Contains("/"+slash, "/tools/") && strings.HasSuffix(slash, ".luau")
	handler := strings.Contains("/"+slash, "/"+luau.HandlerDir+"/") && strings.HasSuffix(slash, ".luau")
	var h *luau.Header
	switch {
	case handler:
		err = lr.CheckHandler(ctx, luau.HandlerDir+"/"+filepath.Base(file), body)
		if err == nil {
			h, err = luau.ParseHeaderOf(body, luau.KindHandler)
		}
	case tool:
		err = lr.CheckTool(ctx, "tools/"+filepath.Base(file), body)
		if err == nil {
			h, err = luau.ParseHeader(body, true)
		}
	default:
		if h, err = luau.ParseHeader(body, false); err == nil {
			err = eng.Check(ctx, body)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", file, err)
		return 1
	}
	what := "script"
	switch {
	case handler:
		what = "handler " + h.Name + " for " + strings.Join(h.Events, ", ")
	case tool:
		what = "tool " + h.Name
	}
	fmt.Fprintf(stdout, "%s: ok (%s; caps: %s)\n", file, what, strings.Join(h.Caps, ", "))
	return 0
}

// origin is the chat a session belongs to, as a job's "origin" (Hermes' {platform, chat_id,
// thread_id}): a Slack thread's session (slack-<channel>-<thread_ts>), or a DM's
// (slack-<channel>-dm, no thread: the DM itself); none for the API's.
func origin(store *sessions.Store) func(session string) json.RawMessage {
	return func(session string) json.RawMessage {
		root, source, ok := conversationOf(store)(session)
		if !ok {
			return nil
		}
		if chat, topic, ok := telegram.Origin(root); ok && source == telegram.Source {
			o := map[string]any{"platform": telegram.Source, "chat_id": strconv.FormatInt(chat, 10), "thread_id": nil}
			if topic != 0 {
				o["thread_id"] = strconv.Itoa(topic)
			}
			b, _ := json.Marshal(o)
			return b
		}
		channel, thread, ok := slack.Origin(root)
		if source != slack.Source || !ok {
			return nil
		}
		o := map[string]any{"platform": "slack", "chat_id": channel, "thread_id": nil}
		if thread != "" {
			o["thread_id"] = thread
		}
		b, _ := json.Marshal(o)
		return b
	}
}

// reservations are the API server's turn slots as the scheduler takes them: its jobs' lane.
type reservations struct{ srv *api.Server }

func (r reservations) Reserve(session string, create wire.Session) (sched.Slot, error) {
	res, err := r.srv.ReserveJob(session, create) // the jobs' own lane, beside the chat's
	if err != nil {
		return nil, err
	}
	return res, nil
}

// slackTurns are the same slots as the Slack gateway takes them.
type slackTurns struct{ srv *api.Server }

func (r slackTurns) Reserve(session string, create wire.Session) (slack.Slot, error) {
	res, err := r.srv.Reserve(session, create)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// SlackAPIEnv overrides Slack's Web API URL; tests only: it must be a loopback address.
const SlackAPIEnv = "NEEDLETAIL_SLACK_API_URL"

// startSlack is the Slack gateway (§4.9), when needletail.yaml names the channel and both tokens
// are there; nil otherwise. Its settings are the channel's, in Hermes' SLACK_* env.
func startSlack(rt *runtime, srv *api.Server) *slack.Gateway {
	if !slices.Contains(rt.cfg.Channels, "slack") {
		return nil
	}
	bot, app := rt.sec.Get(secrets.SlackBot), rt.sec.Get(secrets.SlackApp)
	if bot == "" || app == "" {
		rt.logger.Printf("slack: the agent has a Slack channel but %s or %s is missing: the gateway is off", secrets.SlackBot, secrets.SlackApp)
		return nil
	}
	users := slackAllowedUsers()
	store := rt.store
	var handlers messaging.Handlers // the agent's on_message, on_mention and before_send (§5.5)
	if rt.luau != nil {
		handlers = luau.Events{RT: rt.luau}
	}
	gw, err := slack.New(slack.Options{
		Web:       &slack.Web{BaseURL: os.Getenv(SlackAPIEnv), BotToken: bot, AppToken: app},
		Turns:     slackTurns{srv},
		Exists:    func(session string) bool { _, ok := store.Root(session); return ok },
		Root:      store.Root,
		Untrusted: store.Untrusted,
		Quarantine: func(session string) error {
			if _, ok := store.Root(session); !ok {
				if _, err := store.Create(wire.Session{ID: session, Source: slack.Source, Title: "Slack conversation", Untrusted: true}); err != nil {
					if _, exists := store.Root(session); !exists {
						return err
					}
				}
			}
			// what the gateway marks it for (a marked post, a handler's result) is not among its rows
			return store.MarkOutside(session)
		},
		Posted:       newPostedRows(rt, srv).record,
		Channels:     func() []string { return slackChannels(store) },
		AllowedUsers: users,
		AllowAll:     strings.EqualFold(os.Getenv("SLACK_ALLOW_ALL_USERS"), "true"),
		AllowBots:    os.Getenv("SLACK_ALLOW_BOTS"),
		HomeChannel:  os.Getenv("SLACK_HOME_CHANNEL"),
		Broadcast:    rt.cfg.Slack != nil && rt.cfg.Slack.Broadcast,
		Internal:     rt.cfg.Approvals.Internal(),
		Redact:       rt.red.Redact,
		Log:          func(s string) { rt.logger.Println(s) },
		Handlers:     handlers,
		Listen:       slackListen(rt.cfg.Slack),
		RelayBots:    slackRelayBots(rt.cfg.Slack),
		Files:        rt.files,
		STT:          startSTT(rt),
		Speaker:      rt.speaker,
		Voice:        rt.voiceReplies,
		Sees:         func() bool { return rt.agent.LLM.Sees(0) },
		Forward:      coreForward(rt.core.Load),
		Approve: func(ctx context.Context, session, tool string, args json.RawMessage, need *messaging.ApprovalNeeded) (any, error) {
			env := rt.agent.Env
			env.Session = session
			return rt.approve(ctx, &env, tool, args, need)
		},
		ScreenOut: rt.screenOut(),
		Rescreen:  rt.rescreen,
		Taint: func(session string, t wire.Taint) error {
			if _, ok := store.Root(session); !ok {
				if _, err := store.Create(wire.Session{ID: session, Source: slack.Source, Title: "Slack conversation", Untrusted: true}); err != nil {
					if _, exists := store.Root(session); !exists {
						return err
					}
				}
			}
			return store.AddTaint(session, t)
		},
	})
	if err != nil {
		rt.logger.Printf("slack: %v: the gateway is off", err)
		return nil
	}
	rt.agent.Tools.Add(gw.Tools()...)
	rt.agent.Sections = append(rt.agent.Sections, gw.Guidance)
	rt.guide.Slack, rt.guide.Broadcast = true, rt.cfg.Slack != nil && rt.cfg.Slack.Broadcast
	rt.setGuide()
	// the scheduler's deliveries, the follow-ups and Luau's send_message go through the gateways
	// (wirePlatforms), each under its platform's messaging policy
	known := gw.KnownDMUser
	rt.dmUsers.Store(&known) // the memory's DM audiences
	gw.Start()
	return gw
}

// startSTT is the speech-to-text of voice notes (needletail.yaml stt, §4.9): nil when it is off,
// its key is missing, or the test override (stt.URLEnv) is not a loopback address.
func startSTT(rt *runtime) slack.Transcriber {
	if !rt.cfg.STTEnabled() {
		return nil
	}
	key := rt.sec.Get(secrets.STTKey)
	if key == "" {
		rt.logger.Printf("stt: voice notes are not transcribed: %s is missing", secrets.STTKey)
		return nil
	}
	base := os.Getenv(stt.URLEnv)
	if err := stt.CheckURL(base); err != nil {
		rt.logger.Printf("stt: voice notes are not transcribed: %v", err)
		return nil
	}
	return &stt.Client{BaseURL: base, Key: key, Model: rt.cfg.STT.Model, Language: rt.cfg.STT.Language}
}

// sweepFiles removes the uploads past their retention (files.retention_days), now and every hour
// until ctx ends.
func sweepFiles(ctx context.Context, rt *runtime) {
	sweep := func() {
		if n, err := rt.files.Sweep(); err != nil {
			rt.logger.Printf("files: sweep: %v", err)
		} else if n > 0 {
			rt.logger.Printf("files: %d upload(s) past their retention removed", n)
		}
	}
	sweep()
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sweep()
		}
	}
}

// slackAllowedUsers is SLACK_ALLOWED_USERS, as a list.
func slackAllowedUsers() []string {
	users := []string{}
	for _, u := range strings.Split(os.Getenv("SLACK_ALLOWED_USERS"), ",") {
		if u = strings.TrimSpace(u); u != "" {
			users = append(users, u)
		}
	}
	return users
}

// slackListen are the channels the agent listens to (needletail.yaml slack.listen).
func slackListen(c *wire.SlackConfig) []string {
	if c == nil {
		return nil
	}
	return c.Listen
}

// slackRelayBots are the bots whose messages mark the conversation (needletail.yaml
// slack.relay_bots).
func slackRelayBots(c *wire.SlackConfig) []string {
	if c == nil {
		return nil
	}
	return c.RelayBots
}

// slackChannels are the channels the agent has Slack conversations in (send_message's targets).
func slackChannels(store *sessions.Store) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range store.List(1000) {
		id := s.ID
		if s.Root != "" {
			id = s.Root
		}
		if ch, _, ok := slack.Origin(id); ok && !seen[ch] {
			seen[ch] = true
			out = append(out, ch)
		}
	}
	return out
}

func serve(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	home := fs.String("home", "", "agent home (default $AGENT_HOME, else /opt/data)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rt, err := boot(*home, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "needletail serve: %v\n", err)
		return 1
	}
	// Nothing writes through the temp dir yet: what a crash left there goes (oneshot, which may
	// run beside a serving runtime, never sweeps).
	if err := fsx.Sweep(rt.cfg.Home); err != nil {
		rt.logger.Printf("could not empty %s: %v", fsx.TmpDir, err)
	}
	// the commands' .tmp too: a scratch file one run left is no channel to the next run (a tainted
	// run writes only its own work/<conversation>/, docs/needletail.md §7)
	if err := fsx.SweepIn(rt.cfg.Home, jail.TmpDir); err != nil {
		rt.logger.Printf("could not empty %s: %v", jail.TmpDir, err)
	}
	key := rt.sec.Get(secrets.APIKey)
	if len(key) < api.MinKey {
		rt.logger.Printf("%s is missing or shorter than %d characters: the API answers only /health", secrets.APIKey, api.MinKey)
	}
	link := connectCore(rt)
	defer link.close(3 * time.Second)
	// taint decay (approvals.endorse, docs/needletail.md §7): set before any turn can start
	dec := startDecay(rt)
	plat := &platforms{}
	srv, err := api.New(api.Options{Files: rt.files, STT: startSTT(rt), Sees: func() bool { return rt.agent.LLM.Sees(0) }, Neutralise: slack.Neutralise,
		Speaker: rt.speaker, Voice: rt.voiceReplies,
		Key: key, LearningKey: rt.sec.Get(secrets.LearningKey), ChannelKey: rt.sec.Get(secrets.CoreKey), ChannelEnforce: rt.cfg.ChannelTurns == "enforce", Store: rt.store, Agent: rt.agent, StateDir: rt.cfg.StateDir(), TmpDir: rt.cfg.TmpDir(),
		Log: func(s string) { rt.logger.Println(s) }, Redact: rt.red.Redact, Jobs: rt.sched.Running, JobTurns: rt.cfg.Schedules.Turns, MaxTurns: rt.cfg.ChatTurns(), Jail: rt.jail,
		Approvals: func() []wire.OpenApproval { return rt.approvals.Load().Open() },
		Trust: func(conv, by string) error {
			// the owner (the API's key is theirs) endorses a conversation, or the core does for a
			// person of a channel it runs (WhatsApp's /trust): kept with an audit record
			if by == "" {
				return rt.trustConversation(conv, "owner (API)")
			}
			return rt.trustConversation(conv, by+" (/trust, through the core)")
		},
		Restart: func(conv, by string) error {
			if by == "" {
				by = "owner (API)"
			}
			return rt.restartConversation(conv, by)
		},
		Platforms: func() map[string]wire.Platform {
			if states := plat.states(); len(states) > 0 {
				return states
			}
			return nil
		}})
	if err != nil {
		fmt.Fprintf(stderr, "needletail serve: %v\n", err)
		return 1
	}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(rt.cfg.Port))
	if err != nil {
		fmt.Fprintf(stderr, "needletail serve: %v\n", err)
		return 1
	}
	rt.sched.SetTurns(reservations{srv})
	fu := newFollowUps(rt, srv)
	gw := startSlack(rt, srv)
	tg := startTelegram(rt, srv)
	plat.slack, plat.telegram = gw, tg
	wirePlatforms(rt, plat, fu)
	ticks, stopTicks := context.WithCancel(context.Background())
	defer stopTicks()
	learningDone := make(chan struct{})
	go func() {
		defer close(learningDone)
		rt.agent.RunBackgroundLearning(ticks)
	}()
	defer func() { stopTicks(); <-learningDone }()
	filesDone := make(chan struct{})
	go func() { defer close(filesDone); sweepFiles(ticks, rt) }()
	defer func() { stopTicks(); <-filesDone }()
	maintenanceDone := make(chan struct{})
	go func() { defer close(maintenanceDone); rt.agent.RunSkillMaintenance(ticks) }()
	defer func() { stopTicks(); <-maintenanceDone }()
	if dec != nil {
		decayDone := make(chan struct{})
		go func() { defer close(decayDone); sweepDecay(ticks, rt, srv, dec) }()
		defer func() { stopTicks(); <-decayDone }()
	}
	if rt.scan != nil {
		notesDone := make(chan struct{})
		go func() { defer close(notesDone); rt.scan.sweepNotes(ticks) }()
		defer func() { stopTicks(); <-notesDone }()
	}
	// approvals (docs/needletail.md §7): the cards go through the gateway, which takes their buttons
	out := newOutcomes(ticks, rt, srv, fu)
	defer func() { stopTicks(); out.wait() }() // their waits end with the ticks; a running turn drained with the API's
	svc := startApprovals(ticks, rt, srv, plat, out)
	if svc != nil && gw != nil {
		gw.SetDecider(svc)
	}
	// the chat commands (§4.9, §4.14): /new, /status, /memory, /jobs, /stop, /trust, /help
	backend := rt.commandBackend(srv, func() map[string]string {
		out := map[string]string{}
		for name, p := range plat.states() {
			out[name] = p.State
		}
		return out
	})
	if tg != nil {
		tg.SetCommands(telegram.Commands{Backend: backend})
	}
	approverIDs := func() []string {
		if svc == nil {
			return nil
		}
		return svc.Approvers()
	}
	if gw != nil {
		if names, err := rt.cfg.SlackCommandNames(); err == nil {
			gw.SetCommands(slack.Commands{Names: names, Backend: backend, Approvers: approverIDs})
		}
	}
	rt.sched.Start(ticks)
	rt.followUps.Start(fu) // what fell due while the agent was down fires now, marked late
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: rt.logger}
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	rt.logger.Printf("needletail %s serving agent %s on :%d (model endpoints: %d)", Version, rt.cfg.Agent, rt.cfg.Port, len(rt.cfg.Endpoints()))
	select {
	case <-ctx.Done():
	case err := <-errc:
		rt.logger.Printf("server stopped: %v", err)
		return 1
	}
	rt.logger.Printf("shutting down")
	stopTicks()         // no job starts from here on
	rt.followUps.Stop() // nor a follow-up
	if gw != nil {
		gw.BeginShutdown() // no Slack message starts a turn; new events are left for Slack to resend
	}
	if tg != nil {
		tg.BeginShutdown() // no Telegram update is taken; those not confirmed go to the next runtime
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = hs.Shutdown(sctx)
	cancel()
	dctx, cancel := context.WithTimeout(context.Background(), drainTurns)
	srv.Shutdown(dctx) // jobs' and Slack's turns drain (or are cancelled) with the API's
	cancel()
	jctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rt.sched.Shutdown(jctx) // and script-only jobs get a few seconds more (deliveries included)
	cancel()
	fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rt.followUps.Shutdown(fctx) // a follow-up's post under way finishes (its turn drained above)
	cancel()
	if gw != nil {
		gctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		gw.Shutdown(gctx) // the drained turns' replies are posted, then the socket closes
		cancel()
	}
	if tg != nil {
		tctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		tg.Shutdown(tctx) // the drained turns' replies are posted, the taken updates confirmed
		cancel()
	}
	pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rt.agent.Env.Processes.Shutdown(pctx) // the background processes go with the runtime
	cancel()
	rt.agent.Env.Memory.Flush() // the memory's use counts
	return 0
}

// streamJSON writes oneshot's events as Hermes' stream-json lines (pkg/engine/needletail ParseBench).
type streamJSON struct{ enc *json.Encoder }

func (s streamJSON) ToolStart(_ string, c wire.ToolCall) {
	_ = s.enc.Encode(map[string]any{"type": "tool_use", "name": c.Name, "id": c.ID})
}
func (s streamJSON) ToolDone(string, wire.ToolCall, string, bool, time.Duration) {}
func (s streamJSON) Text(_ string, text string) {
	_ = s.enc.Encode(map[string]any{"type": "text", "text": text})
}

func oneshot(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("oneshot", flag.ContinueOnError)
	fs.SetOutput(stderr)
	prompt := fs.String("q", "", "the prompt")
	format := fs.String("format", "text", "output: text or stream-json")
	home := fs.String("home", "", "agent home (default $AGENT_HOME, else /opt/data)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*prompt) == "" || (*format != "text" && *format != "stream-json") {
		fmt.Fprint(stderr, usage)
		return 2
	}
	rt, err := boot(*home, stderr)
	if err != nil {
		return oneshotResult(stdout, stderr, *format, nil, err)
	}
	h, err := rt.store.Create(wire.Session{ID: "oneshot-" + sessions.NewID(), Source: followup.SourceOneshot})
	if err != nil {
		return oneshotResult(stdout, stderr, *format, nil, err)
	}
	rt.operators.mark(h.ID) // the owner's own turn: every scope (§4.6)
	if slices.Contains(rt.cfg.Channels, "slack") || slices.Contains(rt.cfg.Channels, telegram.Source) {
		// no gateway runs here: a follow-up's target meets the policy as far as it is known
		// without one, and serve checks it again when it fires
		rt.followUps.SetTargetCheck(oneshotFollowUpCheck(rt.store))
	}
	opts := loop.Options{}
	if *format == "stream-json" {
		opts.Observer = streamJSON{json.NewEncoder(stdout)}
	}
	res, err := rt.agent.Run(ctx, h.ID, *prompt, opts)
	if err == nil {
		_ = rt.store.End(res.Session, "oneshot")
	}
	pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rt.agent.Env.Processes.Shutdown(pctx) // nothing comes back to poll them
	cancel()
	rt.agent.Env.Memory.Flush()
	return oneshotResult(stdout, stderr, *format, res, err)
}

func oneshotResult(stdout, stderr io.Writer, format string, res *loop.Result, err error) int {
	code := 0
	if err != nil {
		code = 1
	}
	if format == "stream-json" {
		out := map[string]any{"type": "result", "exit_code": code, "error": ""}
		if res != nil {
			out["text"] = res.Text
			out["tokens"] = map[string]int{"total": res.Tokens}
			out["session_id"] = res.Session
		}
		if err != nil {
			out["error"] = err.Error()
		}
		_ = json.NewEncoder(stdout).Encode(out)
		return code
	}
	if err != nil {
		fmt.Fprintf(stderr, "needletail oneshot: %v\n", err)
		return code
	}
	fmt.Fprintln(stdout, res.Text)
	return code
}

func healthcheck(stderr io.Writer) int {
	port := strconv.Itoa(config.DefaultPort)
	if p := os.Getenv("NEEDLETAIL_API_PORT"); p != "" {
		port = p
	}
	c := &http.Client{Timeout: 3 * time.Second}
	res, err := c.Get("http://127.0.0.1:" + port + "/health")
	if err != nil {
		fmt.Fprintf(stderr, "unhealthy: %v\n", err)
		return 1
	}
	defer res.Body.Close()
	var body struct {
		Status string `json:"status"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&body) != nil || body.Status != "ok" {
		fmt.Fprintf(stderr, "unhealthy: HTTP %d\n", res.StatusCode)
		return 1
	}
	return 0
}

// stateRoot is the manifest's state dir as the guide names it, relative to the home ("" when there
// is none, or it is not below the home).
func stateRoot(dir string) string {
	dir = strings.Trim(filepath.ToSlash(filepath.Clean(dir)), "/")
	if dir == "." || dir == "" || dir == ".." || strings.HasPrefix(dir, "../") {
		return ""
	}
	return dir
}

// screenedMinutes is how long screened web content lasts without a new web read: taint decay's
// wait (approvals.endorse.after_minutes; 0 for the default).
func screenedMinutes(a *wire.ApprovalsConfig) int {
	if a == nil || a.Endorse == nil {
		return 0
	}
	return a.Endorse.AfterMinutes
}
