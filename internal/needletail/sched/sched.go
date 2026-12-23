// Package sched is the runtime's scheduler (docs/needletail.md §4.7; the semantics, shared with
// Hermes, are docs/schedules.md): it runs the jobs of cron/jobs.json on their interval or cron
// expression, in the API's turn slots for scheduled runs (their own lane, one turn by default, so
// jobs and chat never starve each other), each run in its own session with source "cron". A
// job's monitor script runs first and decides
// whether the agent runs at all; a script's output goes into the prompt, or with no_agent is the
// job's whole output; a "[SILENT]" reply is not delivered. The agent manages its own jobs with
// the cronjob_manage tool (tool.go).
//
// The scheduler is cron/jobs.json's single writer: the tick, the runs and the tool all change it
// under one lock, re-reading it first, and write it atomically.
package sched

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/camfinc/stormo/internal/needletail/fsx"
	"github.com/camfinc/stormo/internal/needletail/llm"
	"github.com/camfinc/stormo/internal/needletail/loop"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/skills"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// SourceCron is the source of a job run's session (the hooks' platform).
const SourceCron = "cron"

// Defaults.
const (
	DefaultTick          = 30 * time.Second
	DefaultScriptTimeout = time.Hour // Hermes' default for a schedule's script
	keepOutputs          = 10        // run records kept per job
	maxDiff              = 4000      // characters of the monitor's diff in the prompt
	maxShown             = 8000      // characters of the monitor's output in the prompt
	failureNudgeAt       = 3         // failures in a row that add a "worth a review" line
	heldPauseAt          = 3         // reports in a row held for a person that pause the job
	maxScriptPrompt      = 16 << 10  // bytes of a pre-run script's output in the prompt
	// MaxGates is how many job scripts (monitors, pre-run scripts, script-only jobs) run at once.
	MaxGates = 2
)

// Turns hands out turn slots (api.Server.Reserve), shared with the API's turns.
type Turns interface {
	Reserve(session string, create wire.Session) (Slot, error)
}

// Slot is a reserved turn (api.Reservation).
type Slot interface {
	Turn(ctx context.Context, input string, opts loop.Options) (*loop.Result, error)
	Release()
}

// Options configure a Scheduler.
type Options struct {
	// Outbound, when set, is the runtime's outbound screen (messaging.OutboundScreen): a run that
	// took in screened web content has its report screened before it goes (else it is held).
	Outbound func() messaging.OutboundScreen
	// PlainScreened is approvals.screened: plain (messaging.WithPlainScreened) for every run.
	PlainScreened bool
	// OnDelivery records private transport evidence. It must not call back into the scheduler.
	OnDelivery func(DeliveryEvent)

	// Home is the agent's home: cron/jobs.json, scripts/, state/needletail/.
	Home  string
	Turns Turns
	// Skills loads a job's skills as skill_view does (nil: a job's skills are reported missing).
	Skills *skills.Library
	// Tools is every tool's name (the registry's), for a job's enabled_toolsets, asked as each
	// run starts: it must find the Luau tools again first, as a turn's start does, or the first
	// run after a boot (no turn has found them yet) is offered none of them.
	Tools func() []string
	// Env is what a script runs with (tools.CommandEnv) and how its output is redacted.
	Env tools.Env
	// Deliver sends a run's output (nil: Pending, which refuses until the gateway is ready).
	Deliver Deliverer
	// End ends a run's session after its turn (sessions.Store.End).
	End func(session, reason string) error
	// Location is the wall clock cron expressions run on (nil: UTC).
	Location *time.Location
	// Luau runs a .luau script (its real path, and its name as the job gives it): whether it
	// succeeded and its output (nil: .luau scripts fail as unsupported).
	Luau          func(ctx context.Context, real, name string, args []string) (bool, string)
	Now           func() time.Time
	Log           func(string)
	ScriptTimeout time.Duration
	Tick          time.Duration
	// RepoJobs are the ids of the jobs agent.yaml defines (needletail.yaml schedules.repo):
	// their deliveries are trusted, and they never count toward the agent's own jobs.
	RepoJobs []string
	// OnSchedule runs the agent's on_schedule handlers for an agent job's run, after its monitor
	// and pre-run script and before its turn (docs/needletail.md §5.5): those whose jobs name the
	// job (id, name or "*"). A reply is the run's output with no turn, silent a silent run, a
	// pass's notes go into the prompt. nil: none.
	OnSchedule func(ctx context.Context, id, name string, ev map[string]any) messaging.Verdict
	// Model resolves a job's model and provider (both may be empty, not both) into the client its
	// run's turn uses, as the agent's own model resolves (the core's gateway first when it serves
	// the model, else the provider); an error (an unknown or unkeyed provider) is the run's error.
	// nil: jobs run on the agent's model (logged).
	Model func(ctx context.Context, model, provider string) (*llm.Client, error)
	// Owners are the user ids whose DMs a kept report may be repaired to (retry_delivery: the
	// approvers); nil: none.
	Owners func() []string
	// Ready is the network probe due jobs wait on after the host woke (wake.go): no error once
	// the network answers. Unset: the scheduler probes what the agent's model chain needs.
	Ready func(ctx context.Context) error
}

// Scheduler runs one home's jobs. Safe for concurrent use.
type Scheduler struct {
	budget                recheckBudget // rechecks made per run (RecheckTool)
	tombMu                sync.Mutex    // the recheck tombstones' file
	looks                 looks         // what each self-steering run decided (NextLookTool)
	o                     Options
	path, state, tmp, out string
	deliverySendMu        sync.Mutex
	deliverySending       bool
	deliveryMu            sync.Mutex
	mu                    sync.Mutex         // cron/jobs.json
	runMu                 sync.Mutex         // running, claimed, requested, waiting, stopping, lastStart, warned
	running               map[string]string  // id → name
	claimed               map[string]bool    // jobs a start has taken, running or about to (single-flight)
	requested             map[string]bool    // `run` asked while the job was running
	waiting               map[string]*waiter // due jobs that found the jobs' lane busy, in line for it
	stopping              bool               // the ticks ended: a run cut short now is interrupted
	lastStart             time.Time
	warned                map[string]string
	wg                    sync.WaitGroup
	runCtx                context.Context
	cancelRuns            context.CancelFunc
	kick                  chan struct{}
	gates                 chan struct{} // the scripts running before (or as) a job: MaxGates
	// checkTarget is the messaging policy for a deliver or failure_deliver target the tool
	// sets (the gateway's; nil: any)
	checkTarget func(Target) error
	// askDelivery puts a tainted run's report to the approvers (SetApprovals; nil: none)
	askDelivery DeliveryAsker
	// wake is the host's sleep as the loop's ticks see it (wake.go)
	wake wakeState
	// after runs f once d has passed (time.AfterFunc; tests drive every tick themselves)
	after func(d time.Duration, f func())
	// wakePhase is how long this agent's first catch-up waits after a wake's hold (agentPhase)
	wakePhase time.Duration
}

// New builds a scheduler; Start runs it.
func New(o Options) *Scheduler {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Location == nil {
		o.Location = time.UTC
	}
	if o.ScriptTimeout <= 0 {
		o.ScriptTimeout = DefaultScriptTimeout
	}
	if o.Tick <= 0 {
		o.Tick = DefaultTick
	}
	if o.Deliver == nil {
		o.Deliver = Pending{Log: o.Log}
	}
	if o.Env.Redact == nil {
		o.Env.Redact = func(s string) string { return s }
	}
	if o.Env.Home == "" {
		o.Env.Home = o.Home
	}
	s := &Scheduler{o: o, path: filepath.Join(o.Home, "cron", "jobs.json"), state: filepath.Join(o.Home, "state", "needletail"),
		tmp: filepath.Join(o.Home, fsx.TmpDir), running: map[string]string{}, claimed: map[string]bool{}, requested: map[string]bool{}, waiting: map[string]*waiter{}, warned: map[string]string{}, kick: make(chan struct{}, 1), gates: make(chan struct{}, MaxGates)}
	s.out = filepath.Join(s.state, "jobs")
	s.runCtx, s.cancelRuns = context.WithCancel(context.Background())
	s.after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	s.wakePhase = agentPhase(os.Getenv("SWARM_AGENT"), o.Home)
	return s
}

func (s *Scheduler) logf(format string, args ...any) {
	if s.o.Log != nil {
		s.o.Log(s.o.Env.Redact(fmt.Sprintf("cron: "+format, args...)))
	}
}

// warnOnce logs msg for key once until it changes (a busy agent, an override not applied); ""
// clears the key without logging.
func (s *Scheduler) warnOnce(key, msg string) {
	s.runMu.Lock()
	seen := s.warned[key] == msg
	if msg == "" {
		delete(s.warned, key)
	} else {
		s.warned[key] = msg
	}
	s.runMu.Unlock()
	if !seen && msg != "" {
		s.logf("%s", msg)
	}
}

func stamp(t time.Time) string { return t.Format(time.RFC3339) }

func parseStamp(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

// Running is the names of the jobs running now (as Hermes' activity gives them) and when the
// last one started (the API's activity).
func (s *Scheduler) Running() ([]string, time.Time) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	out := make([]string, 0, len(s.running))
	for _, name := range s.running {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, s.lastStart
}

func (s *Scheduler) isRunning(id string) bool {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	_, ok := s.running[id]
	return ok || s.claimed[id]
}

// claim marks a job running before anything of its run starts: a job never runs twice at once
// (single-flight); false when it already runs.
func (s *Scheduler) claim(id string) bool {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.claimed[id] {
		return false
	}
	s.claimed[id] = true
	return true
}

func (s *Scheduler) unclaim(id string) {
	s.runMu.Lock()
	delete(s.claimed, id)
	s.runMu.Unlock()
}

// request asks for another run of a running job once this one ends (the tool's run); false when
// the job is not running (its next_run_at alone makes it due).
func (s *Scheduler) request(id string) bool {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	_, ok := s.running[id]
	if ok = ok || s.claimed[id]; ok {
		s.requested[id] = true
	}
	return ok
}

// takeRequest reports and clears a run asked for while the job ran.
func (s *Scheduler) takeRequest(id string) bool {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	r := s.requested[id]
	delete(s.requested, id)
	return r
}

// settleRun lets a run's job go (no longer running nor claimed) and takes the runs asked for
// while it ran, in one step: a `run` (which asks under the file's lock) either comes before it
// and is taken here, or after it and finds the job not running, so it makes the job due itself.
// finish calls it under the file's lock, in the change that records the run.
func (s *Scheduler) settleRun(id string) bool {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	r := s.requested[id]
	delete(s.requested, id)
	delete(s.running, id)
	delete(s.claimed, id)
	return r
}

// waiter is a due job in line for the jobs' lane: it found the lane busy (or an older job in
// line). due is its place (its due time when it first found it busy, or an earlier one it was
// due at since: a place is never given up while the job waits); a gated job keeps its gate's
// result, so its scripts do not run again while it waits, until its schedule's next time after
// it found the lane busy (until), when the data may be stale and the gate runs again (keeping
// the job's place).
type waiter struct {
	due, until time.Time
	gate       *gateResult
}

// gateResult is what a gated job's gate left for its turn: the monitor's block, the script's (and
// the handlers' notes), and commit, which stores the monitor's output once the turn's slot is
// held. A recovery (a script-only job's script or a monitor that failed) has its own prompt, in
// place of the job's.
type gateResult struct {
	runContext, scriptBlock string
	untrusted               string
	// screened: screened web content the gate took in (no mark): kept while the job waits
	screened string
	commit   func()
	recover  string
	// acted: a script (a monitor, a pre-run script, a recovery's failed one) or an on_schedule
	// handler ran before the turn: it may have acted (and a monitor's change is stored before the
	// turn), so a failed turn is never run again (outcome.rerun)
	acted bool
}

// wait puts a job in line for the lane (keeping its place when it is already in line).
func (s *Scheduler) wait(id string, due, until time.Time, gate *gateResult) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if w := s.waiting[id]; w != nil && w.due.Before(due) {
		due = w.due
	}
	s.waiting[id] = &waiter{due: due, until: until, gate: gate}
}

// unwait takes a job out of the line (it got a slot, or changed, or is no longer due).
func (s *Scheduler) unwait(id string) {
	s.runMu.Lock()
	delete(s.waiting, id)
	s.runMu.Unlock()
}

// ahead is whether another job waits in line before a job due at due: the lane is theirs first.
// Every job is compared at its place in line: a job in line at the earlier of its recorded place
// and due (which it keeps from then on), the others at their recorded places. So two jobs never
// both see the other ahead of them (a job whose due time moved since it got in line, by a `run`,
// is still at its place), and the line always moves.
func (s *Scheduler) ahead(id string, due time.Time) bool {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if w := s.waiting[id]; w != nil {
		if due.Before(w.due) {
			w.due = due
		}
		due = w.due
	}
	for other, w := range s.waiting {
		if other != id && (w.due.Before(due) || w.due.Equal(due) && other < id) {
			return true
		}
	}
	return false
}

// yield logs (once until it changes) that a due job leaves the lane to an older one in line.
func (s *Scheduler) yield(id string) {
	s.warnOnce("yield:"+id, fmt.Sprintf("job %s is due but an older job waits for the jobs' turn: it goes first", id))
}

// cachedGate is the gate result a waiting job kept, while it is still fresh (before until). An
// expired one is dropped but the job keeps its place in line: its gate runs again (the line
// waits for it, as it would for the turn the job was about to take) and it takes the lane, or
// comes back to its place if the lane is busy again.
func (s *Scheduler) cachedGate(id string, now time.Time) *gateResult {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	w := s.waiting[id]
	if w == nil || w.gate == nil {
		return nil
	}
	if !now.Before(w.until) {
		w.gate, w.until = nil, time.Time{}
		return nil
	}
	return w.gate
}

func (s *Scheduler) setStopping() {
	s.runMu.Lock()
	s.stopping = true
	s.runMu.Unlock()
}

func (s *Scheduler) isStopping() bool {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	return s.stopping
}

// mutate changes cron/jobs.json under the lock: read, change (write when change says so).
func (s *Scheduler) mutate(change func(f *File) (bool, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := ReadFile(s.path)
	if err != nil {
		return err
	}
	write, err := change(f)
	if err != nil || !write {
		return err
	}
	return f.Write(s.path, s.tmp)
}

// nextRun is the job's next run after from: an interval after from, or its cron expression's
// next match on the scheduler's wall clock.
func (s *Scheduler) nextRun(j *Job, from time.Time) (time.Time, error) {
	sch := j.Schedule()
	switch sch.Kind {
	case "interval":
		if sch.Minutes <= 0 {
			return time.Time{}, errors.New("schedule: an interval needs minutes")
		}
		if sch.Minutes > MaxIntervalMinutes {
			return time.Time{}, fmt.Errorf("schedule: an interval of %d minutes is longer than %d days", sch.Minutes, MaxIntervalMinutes/1440)
		}
		return from.Add(time.Duration(sch.Minutes) * time.Minute), nil
	case "cron":
		c, err := ParseCron(sch.Expr)
		if err != nil {
			return time.Time{}, err
		}
		n := c.Next(from, s.o.Location)
		if n.IsZero() {
			return time.Time{}, fmt.Errorf("cron %q has no run in the next %d years", sch.Expr, searchYears)
		}
		return n, nil
	case "once":
		t, err := time.Parse(time.RFC3339, sch.RunAt)
		if err != nil {
			return time.Time{}, fmt.Errorf("schedule: a one-time job needs run_at as an RFC 3339 time (%q)", sch.RunAt)
		}
		return t, nil // its one run: the run's finish completes it (repeat 1)
	}
	return time.Time{}, fmt.Errorf("schedule kind %q is not run here (interval, cron or once)", sch.Kind)
}

// expireOnce completes a one-time job that never ran and whose time passed more than OnceExpiry
// ago (the runtime was down, or its run state was lost and the definition came back): it was
// for that moment, so it does not run weeks late. True when it changed the job.
func (s *Scheduler) expireOnce(j *Job, now time.Time) bool {
	sch := j.Schedule()
	if sch.Kind != "once" || steered(j) || !j.Enabled() || j.Bool("running") || rerunPending(j) { // a goal outlives a late look
		return false
	}
	if _, done := j.Repeat(); done > 0 {
		return false
	}
	t, err := time.Parse(time.RFC3339, sch.RunAt)
	if err != nil || now.Sub(t) <= OnceExpiry {
		return false
	}
	j.Set("enabled", false)
	j.Set("state", "completed")
	j.Set("next_run_at", nil)
	j.Set("last_status", "expired")
	j.Set("last_error", fmt.Sprintf("expired: due %s, more than %d days ago, and never ran", s.at(t), int(OnceExpiry/(24*time.Hour))))
	return true
}

func (s *Scheduler) at(t time.Time) string { return stamp(t.In(s.o.Location)) }

// definitionKeys are what a job's gate result depends on: what it runs and how (its scripts,
// prompt, skills, schedule), and what its on_schedule handlers are told about it.
var definitionKeys = []string{"name", "prompt", "skills", "skill", "script", "script_args", "monitor_script", "no_agent", "schedule",
	"enabled_toolsets", "deliver", "failure_deliver", "model", "provider", "goal"}

// sameDefinition is whether a and b are the same job definition (definitionKeys, as stored).
func sameDefinition(a, b *Job) bool {
	for _, k := range definitionKeys {
		if string(a.raw[k]) != string(b.raw[k]) {
			return false
		}
	}
	return true
}

// Boot settles the file at start: a run a crash or restart cut short (running still set) is
// recorded as failed, and a job with no next run gets one.
func (s *Scheduler) Boot() error {
	now := s.o.Now()
	return s.mutate(func(f *File) (bool, error) {
		changed := pruneOnce(f, now)
		// a recheck whose removal was recorded but not written (a stop between the two) goes now
		if tomb, err := s.readTombstones(); err != nil {
			s.logf("recheck tombstones: %v", err)
		} else {
			kept := f.Jobs[:0]
			for _, j := range f.Jobs {
				if _, gone := tomb.Removed[j.Str("recheck_key")]; gone && j.Str("recheck_key") != "" {
					changed = true
					continue
				}
				kept = append(kept, j)
			}
			f.Jobs = kept
		}
		for _, j := range f.Jobs {
			if j.Bool("running") {
				j.Set("running", false)
				j.Set("last_status", wire.StatusError)
				j.Set("last_error", "interrupted: the runtime stopped before the run finished")
				j.Set("failure_streak", j.Int("failure_streak")+1)
				if steered(j) {
					s.cutLook(j, now)
				} else if j.Schedule().Kind == "once" {
					// a one-time job runs at most once: its run may have acted or reported before
					// the stop, so it is not run again (the health note tells; a person reruns it)
					interruptOnce(j, "interrupted: the runtime stopped during its one run; not run again (it may have acted)")
				}
				changed = true
			}
			if s.settleNext(j, now) {
				changed = true
			}
		}
		return changed, nil
	})
}

// settleNext checks an enabled job's schedule, even when it has a next run (a schedule this
// engine cannot run, or one changed under a stored time, must not keep a past time that fires
// every tick): a job whose schedule gives no next run gets none, state "error" and why
// (noNext); one with no (or an unreadable) next run gets its next run after now, and a job in
// state "error" whose schedule works again is scheduled again (Hermes' recoverable error
// jobs). True when it changed the job.
func (s *Scheduler) settleNext(j *Job, now time.Time) bool {
	if s.expireOnce(j, now) {
		return true
	}
	if !j.Enabled() {
		return false
	}
	if _, err := s.nextRun(j, now); err != nil {
		return s.noNext(j, err.Error())
	}
	if next, ok := parseStamp(j.Str("next_run_at")); ok {
		return s.reanchor(j, next, now)
	}
	base := now
	if last, ok := parseStamp(j.Str("last_run_at")); ok && j.Schedule().Kind == "interval" {
		base = last // an interval keeps its rhythm across a restart
	}
	n, err := s.nextRun(j, base)
	if err != nil {
		return s.noNext(j, err.Error())
	}
	if n.Before(now) {
		n = now // overdue since before the restart: due now
	}
	j.Set("next_run_at", s.at(n))
	if j.Str("state") == "error" {
		j.Set("state", "scheduled")
	}
	return true
}

// reanchor moves a future next run that the job's schedule would not give (the repo changed the
// schedule under it: rehydrate keeps the run state, the repo's definition wins) to the schedule's
// own next time, without firing, as Hermes' _reanchor_stale_cron does for a cron job; a past one is
// left due (a `run`, an overdue time), so it fires once and its finish follows the new schedule.
// A cron time is kept when its own wall clock matches the expression (stamped in another zone:
// Hermes' timezone-migration case); an interval's when it is at most one interval away. True
// when it changed the job.
func (s *Scheduler) reanchor(j *Job, next, now time.Time) bool {
	if rerunPending(j) {
		return false // the re-run of a run that reached no model (finish): its time stands
	}
	if sch := j.Schedule(); sch.Kind == "once" {
		// one occurrence: a stored time the repo moved (past or future) follows the new time,
		// unless a person asked for it now (cronjob_manage run): that stands
		if j.Bool("run_now") {
			return false
		}
		t, err := time.Parse(time.RFC3339, sch.RunAt)
		if err != nil || t.Equal(next) || !t.After(now) && !next.After(now) {
			return false // unchanged, or both passed: it stays due
		}
		if t.Before(now) {
			t = now
		}
		j.Set("next_run_at", s.at(t))
		return true
	}
	if !next.After(now) {
		return false
	}
	sch := j.Schedule()
	from := now
	switch sch.Kind {
	case "cron":
		c, err := ParseCron(sch.Expr)
		if err != nil || c.Matches(next.In(s.o.Location)) || c.Matches(next) {
			return false
		}
	case "interval":
		if !next.After(now.Add(time.Duration(sch.Minutes) * time.Minute)) {
			return false
		}
		if last, ok := parseStamp(j.Str("last_run_at")); ok && last.Before(now) {
			from = last
		}
	default:
		return false
	}
	n, err := s.nextRun(j, from)
	if err != nil {
		return false
	}
	if n.Before(now) {
		n = now
	}
	s.logf("job %s: next run %s does not follow its schedule (%s): re-anchored to %s", j.ID(), s.at(next), orDefault(sch.Display, sch.Expr), s.at(n))
	j.Set("next_run_at", s.at(n))
	return true
}

// noNext records that a job has no next run: next_run_at null, state "error", last_error why
// (as Hermes leaves a recurring job whose next run it cannot compute: enabled, so a fixed
// schedule recovers it), and last_status error unless a run just recorded its own. False when
// the job already said so (the file is not rewritten every tick).
func (s *Scheduler) noNext(j *Job, why string) bool {
	if j.Str("state") == "error" && j.Str("next_run_at") == "" && j.Str("last_error") == why {
		return false
	}
	j.Set("next_run_at", nil)
	j.Set("state", "error")
	if !j.Bool("running") {
		j.Set("last_status", wire.StatusError)
	}
	j.Set("last_error", why)
	s.logf("job %s has no next run: %s", j.ID(), why)
	return true
}

// advanceNext moves a job's next run to its schedule's next time after from, which must lie
// after now; a schedule that gives none (or a time not after now) leaves it with no next run
// (noNext) and false.
func (s *Scheduler) advanceNext(j *Job, from, now time.Time) bool {
	if j.Schedule().Kind == "once" {
		// its one run starts: no time after it (the finish completes it; a run the runtime cut
		// short is completed as interrupted at boot)
		j.Set("next_run_at", nil)
		j.Set("run_now", nil)
		return true
	}
	n, err := s.nextRun(j, from)
	if err == nil && !n.After(now) {
		err = fmt.Errorf("schedule: the next run (%s) is not after now", s.at(n))
	}
	if err != nil {
		s.noNext(j, err.Error())
		return false
	}
	j.Set("next_run_at", s.at(n))
	return true
}

// SetTurns gives the scheduler its turn slots (the API server's); before Start.
func (s *Scheduler) SetTurns(t Turns) { s.o.Turns = t }

// SetDeliverer gives the scheduler its deliverer (the Slack gateway's); before Start.
func (s *Scheduler) SetDeliverer(d Deliverer) { s.o.Deliver = d }

// SetTargetCheck gives cronjob_manage the messaging policy its deliver and failure_deliver
// targets must meet (the Slack gateway's); before Start.
func (s *Scheduler) SetTargetCheck(check func(Target) error) { s.checkTarget = check }

// trusted is a job agent.yaml defines: listed in RepoJobs, or never stamped created_at (the
// render never sets it; cronjob_manage always does). Its delivery targets are the repo's.
func (s *Scheduler) trusted(j *Job) bool {
	return !agentMade(j) || slices.Contains(s.o.RepoJobs, j.ID())
}

// runContext is the context a run of j runs in: marked (messaging.WithUntrusted) for a job of the
// agent's own whose file says untrusted, so nothing in its run (an on_schedule handler, a script,
// the turn) defers work. No job is made so today (a run or conversation that may not obey what it
// took in makes none); a job without the key, as every job made before it, is trusted as before,
// and a repo job always is.
func (s *Scheduler) runContext(j *Job) context.Context {
	// no person is in the loop of a scheduled run: what would need approval is refused there
	ctx := withRunJob(messaging.WithScheduled(s.runCtx), j.ID())
	if s.o.PlainScreened {
		ctx = messaging.WithPlainScreened(ctx)
	}
	if s.o.Outbound != nil {
		ctx = messaging.WithOutboundScreen(ctx, s.o.Outbound())
	}
	if !s.trusted(j) && j.Bool("untrusted") {
		return messaging.WithQuarantine(messaging.WithUntrusted(ctx, "this scheduled run's job was made from words you may not obey"), nil)
	}
	ctx = messaging.WithQuarantine(ctx, nil)
	if why := j.Str("screened"); why != "" {
		// a recheck made by a run that held screened web content keeps it (its sends screened,
		// its durable changes checked); the loop records it on the run's session
		_ = messaging.MarkScreened(ctx, why)
	}
	return ctx
}

// Start ticks until ctx ends: at once, then every Tick, and when the tool asks for a run. A tick
// after a wall-clock gap of many ticks is the host waking: the due jobs wait for the network
// first (loopTick, wake.go).
func (s *Scheduler) Start(ctx context.Context) {
	if err := s.Boot(); err != nil {
		s.logf("cron/jobs.json: %v", err)
	}
	go func() {
		t := time.NewTicker(s.o.Tick)
		defer t.Stop()
		for {
			s.loopTick()
			select {
			case <-ctx.Done():
				s.setStopping()
				return
			case <-t.C:
			case <-s.kick:
			}
		}
	}()
}

// Shutdown waits for running jobs until ctx ends, then cancels them and waits a moment more.
func (s *Scheduler) Shutdown(ctx context.Context) {
	s.setStopping()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return
	case <-ctx.Done():
	}
	s.cancelRuns()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		s.logf("shutdown: jobs still running after cancellation; not waiting for them")
	}
}

// Wait waits for the runs started so far (tests).
func (s *Scheduler) Wait() { s.wg.Wait() }

// Tick starts every due job, the longest due first (jobs.json's order between equals), so a job
// the busy lane left due goes before the ones that came due after it. After a wake (loopTick) it
// starts none until the network answers, then the catch-ups a few seconds apart (wake.go).
func (s *Scheduler) Tick() {
	if !s.holding() {
		s.recoverDeliveries() // after a wake, the kept reports wait for the network too
	}
	now := s.o.Now()
	type dueJob struct {
		id  string
		at  time.Time
		pos int
	}
	due := []dueJob{}
	err := s.mutate(func(f *File) (bool, error) {
		changed := false
		for i, j := range f.Jobs {
			id := j.ID()
			if id == "" || !j.Enabled() || j.Bool("delivery_hold") || s.isRunning(id) {
				continue
			}
			if s.settleNext(j, now) {
				changed = true
				continue
			}
			if next, ok := parseStamp(j.Str("next_run_at")); ok && !now.Before(next) {
				due = append(due, dueJob{id, next, i})
			}
		}
		// a job in line that is no longer due (paused, removed, rescheduled) leaves the line;
		// under the file's lock, as a busy run's finish puts its job in line, so the two never
		// cross (a job let go after the loop above passed it is not dropped)
		s.runMu.Lock()
		for id := range s.waiting {
			if !s.claimed[id] && !slices.ContainsFunc(due, func(d dueJob) bool { return d.id == id }) {
				delete(s.waiting, id)
			}
		}
		s.runMu.Unlock()
		return changed, nil
	})
	if err != nil {
		s.logf("cron/jobs.json: %v", err)
		return
	}
	sort.SliceStable(due, func(a, b int) bool { return due[a].at.Before(due[b].at) })
	ids := make([]string, len(due))
	for i, d := range due {
		ids[i] = d.id
	}
	if s.holdDue(now, ids) {
		return
	}
	for _, d := range due {
		if s.deliveryBlocked(d.id) || !s.catchUpReady(d.id, now) {
			continue
		}
		if s.start(d.id, now) {
			s.caughtUp(d.id, now)
		}
	}
	s.dropCatchUps(ids)
}

var unsafeID = regexp.MustCompile(`[^A-Za-z0-9_-]`)

func safeID(id string) string { return unsafeID.ReplaceAllString(id, "_") }

// start reserves a turn for an agent job, marks the job running and advances its next run (so a
// crash mid-run never runs it twice), then runs it in the background. A busy agent leaves the
// job due for the next tick. True when the run started.
func (s *Scheduler) start(id string, now time.Time) bool {
	var job *Job
	_ = s.mutate(func(f *File) (bool, error) {
		if j := f.Find(id); j != nil {
			job = &Job{keys: append([]string{}, j.keys...), raw: map[string]json.RawMessage{}}
			for k, v := range j.raw {
				job.raw[k] = v
			}
		}
		return false, nil
	})
	if job == nil || !s.claim(id) {
		return false
	}
	claimed := true
	defer func() {
		if claimed {
			s.unclaim(id)
		}
	}()
	session := fmt.Sprintf("cron-%s-%s", safeID(id), now.UTC().Format("20060102T150405"))
	agent, gated := !job.Bool("no_agent"), hasGate(job)
	if agent && s.o.Turns == nil {
		s.warnOnce("turns:"+id, fmt.Sprintf("job %s: no agent to run it", id))
		return false
	}
	// a gated job that waits in line with its gate's result takes its slot here, as a job with no
	// gate does: its scripts already ran (a script-only job waits so only for a recovery's turn)
	cached := (*gateResult)(nil)
	if gated {
		if cached = s.cachedGate(id, now); cached != nil {
			gated = false
		}
	}
	var slot Slot
	if (agent || cached != nil) && !gated {
		due := dueAt(job, now)
		if s.ahead(id, due) {
			s.yield(id)
			return false // an older job waits for the lane: it goes first, this one stays due
		}
		r, err := s.o.Turns.Reserve(session, wire.Session{Source: SourceCron, Title: job.Name()})
		if err != nil {
			s.warnOnce("busy:"+id, fmt.Sprintf("job %s is due but not started: %v; next tick tries again", id, err))
			if cached == nil { // a job with a kept gate result is in line already
				s.wait(id, due, time.Time{}, nil)
			}
			return false
		}
		s.warnOnce("busy:"+id, "")
		s.warnOnce("yield:"+id, "")
		s.unwait(id)
		slot = r
	}
	started := false
	_ = s.mutate(func(f *File) (bool, error) {
		j := f.Find(id)
		if j == nil || !j.Enabled() {
			return false, nil
		}
		if !s.advanceNext(j, now, now) {
			return true, nil // no next run: it does not run either
		}
		started = true
		j.Set("running", true)
		s.takeRequest(id) // a run asked for since the claim is this one
		return true, nil
	})
	if !started {
		if slot != nil {
			slot.Release()
		}
		return false
	}
	// The run joins the WaitGroup under the lock setStopping takes: once Shutdown has set stopping
	// it waits on wg, and an Add racing that Wait would be a misuse. A run that lost that race is
	// settled as interrupted, due again at the next start.
	s.runMu.Lock()
	if s.stopping {
		s.runMu.Unlock()
		if slot != nil {
			slot.Release()
		}
		claimed = false // finish settles it
		s.finish(s.runCtx, job, interrupted(""))
		return false
	}
	s.running[id] = job.Name()
	s.lastStart = now
	s.wg.Add(1)
	s.runMu.Unlock()
	claimed = false // the run's finish lets it go (settleRun)
	go func() {
		defer s.wg.Done()
		// A job with a script (a monitor, a pre-run script, a script-only job) runs it under
		// the gates' own cap, holding no turn slot: a script may take an hour, and the agent's
		// turn slots are for turns. Its turn slot is taken once the gate says the agent runs
		// (execute).
		release := func() {}
		if gated {
			select {
			case s.gates <- struct{}{}:
				var once sync.Once
				release = func() { once.Do(func() { <-s.gates }) }
			case <-s.runCtx.Done():
				s.finish(s.runCtx, job, interrupted(""))
				return
			}
		}
		ctx := s.runContext(job)
		o := s.execute(ctx, job, &slot, session, release, cached)
		release()
		if slot != nil {
			slot.Release()
		}
		s.finish(ctx, job, o)
		if o.status == statusBusy {
			return // no turn was free: it waits in line with its gate's result for the next tick
		}
		// a slot is free again: a job the busy agent left due starts now, not a tick later
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}()
	return true
}

// outcome is one run's result.
type outcome struct {
	status  string // wire.Status*
	err     string // why it failed
	text    string // what is delivered (the reply, the script's output, or the failure notice)
	pause   string // the job cannot run: pause it with this reason
	session string
	doc     string      // the run's record
	gate    *gateResult // statusBusy: the gate's result, kept while the job waits for the lane
	// rerun: the turn reached no model before its first step (llm.Unreachable) and nothing ran
	// before it that may have acted: the run did nothing, so it may run again once (finish)
	rerun bool
}

func (o outcome) failed() bool { return o.status == wire.StatusError }

// Outcomes never written as last_status: a run the runtime's shutdown cut short, and a gated
// job whose gate said to run the agent when no turn slot was free.
const (
	statusInterrupted = "interrupted"
	statusBusy        = "busy"
)

// hasGate is a job that runs a script before (or instead of) a turn.
func hasGate(j *Job) bool {
	return strings.TrimSpace(j.Str("script")) != "" || !j.Bool("no_agent") && strings.TrimSpace(j.Str("monitor_script")) != ""
}

// dueAt is a job's due time (its next_run_at; now when it has none).
func dueAt(j *Job, now time.Time) time.Time {
	if t, ok := parseStamp(j.Str("next_run_at")); ok {
		return t
	}
	return now
}

// nextAfter is the job's schedule's next time after now (now when it has none): how long a
// waiting job's gate result stays fresh.
func (s *Scheduler) nextAfter(j *Job, now time.Time) time.Time {
	if j.Schedule().Kind == "once" {
		// its one occurrence: the gate's result holds until it runs (or its definition changes)
		return now.Add(MaxOnceAhead)
	}
	n, err := s.nextRun(j, now)
	if err != nil {
		return now
	}
	return n
}

// interrupted is the outcome of a run the shutdown cut short.
func interrupted(session string) outcome {
	return outcome{status: statusInterrupted, err: "interrupted: the runtime stopped during the run", session: session}
}

// execute runs one job: its script alone (no_agent), or its monitor, script and turn. A gated job
// (hasGate) comes with no slot: once its gate says the agent runs, it releases the gates' cap
// and takes a turn slot into *slot (the caller releases it); none free (or an older job waiting
// for one) is statusBusy with the gate's result, which the job keeps while it waits, and the
// monitor's new output is stored only once the slot is held. cached is such a kept result: the
// job comes with its slot, and its gate does not run again.
func (s *Scheduler) execute(ctx context.Context, j *Job, slot *Slot, session string, release func(), cached *gateResult) (o outcome) {
	ctx = messaging.WithQuarantine(ctx, nil)
	if cached != nil && cached.untrusted != "" {
		_ = messaging.MarkUntrusted(ctx, cached.untrusted)
	}
	if cached != nil && cached.screened != "" {
		_ = messaging.MarkScreened(ctx, cached.screened)
	}
	name, id := j.Name(), j.ID()
	defer func() {
		if p := recover(); p != nil {
			o = outcome{status: wire.StatusError, err: fmt.Sprintf("the run crashed: %v", p)}
		}
		if o.failed() && o.text == "" {
			o.text = fmt.Sprintf("⚠ Job '%s' failed\n\n%s", name, capPrompt(o.err))
		}
	}()
	prompt := j.Str("prompt")
	if cached != nil {
		return s.turn(ctx, j, slot, session, prompt, cached)
	}
	if j.Bool("no_agent") {
		script := strings.TrimSpace(j.Str("script"))
		if script == "" {
			return outcome{status: wire.StatusError, err: "a no_agent job needs a script", pause: "a no_agent job needs a script"}
		}
		ok, out := s.runScript(ctx, script, j.Strings("script_args"))
		switch {
		case !ok && s.isStopping():
			return interrupted("")
		case !ok:
			if gate := s.recovery(j, "script", script, out); gate != nil {
				return s.lane(ctx, j, slot, session, prompt, release, gate)
			}
			// the notice (and last_error) carry at most capPrompt's share: one post, not dozens
			return outcome{status: wire.StatusError, err: capPrompt(out), text: fmt.Sprintf("⚠ Job '%s' script failed\n\n%s", name, capPrompt(out)), doc: out}
		case !wakes(out) || out == "":
			return outcome{status: wire.StatusSilent, doc: out}
		}
		return outcome{status: wire.StatusOK, text: out, doc: out}
	}
	if strings.TrimSpace(prompt) == "" && len(j.Skills()) == 0 && strings.TrimSpace(j.Str("script")) == "" {
		return outcome{status: wire.StatusError, err: "the job has no prompt, skills or script", pause: "the job has no prompt, skills or script"}
	}
	runContext, commit := "", func() {}
	acted := hasGate(j) // its scripts run before the turn (a handler that runs counts too)
	if mon := strings.TrimSpace(j.Str("monitor_script")); mon != "" {
		ok, out := s.runScript(ctx, mon, j.Strings("script_args"))
		if !ok && s.isStopping() {
			return interrupted("")
		}
		if !ok {
			if gate := s.recovery(j, "monitor", mon, out); gate != nil {
				return s.lane(ctx, j, slot, session, prompt, release, gate) // the stored hash stays as it was
			}
			return outcome{status: wire.StatusError, err: "monitor: " + capPrompt(out), text: fmt.Sprintf("⚠ Job '%s' monitor failed\n\n%s", name, capPrompt(out))}
		}
		block, changed, store := s.monitorGate(j, out)
		if !changed {
			return outcome{status: wire.StatusNoChange}
		}
		runContext = block
		// A baseline becomes future model context. Quarantined observations may
		// be used in this run, but must never become a clean run's previous text.
		commit = func() {
			// nor screened web content: a baseline is a later run's trusted context
			if messaging.UntrustedWhy(ctx) == "" && messaging.ScreenedWhy(ctx) == "" {
				store()
			}
		}
	}
	scriptBlock, scriptOut := "", ""
	if sc := strings.TrimSpace(j.Str("script")); sc != "" {
		ok, out := s.runScript(ctx, sc, j.Strings("script_args"))
		scriptOut = out
		switch {
		case !ok && s.isStopping():
			return interrupted("")
		case ok && !wakes(out):
			return outcome{status: wire.StatusSilent, doc: "the script's wake gate said not to wake the agent"}
		case ok && out == "":
			return outcome{status: wire.StatusSilent, doc: "the script printed nothing"}
		case ok:
			scriptBlock = fence("Script Output", "The following data was collected by the job's script before this run. Use it as context.", capPrompt(out))
		default:
			scriptBlock = fence("Script Error", "The job's script `"+sc+"` failed before this run. Try to set it right first: "+
				rerunHint(sc)+" Then do the task on its output. If it still fails, say in plain words what failed and what you "+
				"tried, without the raw output.", capPrompt(out))
		}
	}
	if s.o.OnSchedule != nil {
		ev := map[string]any{"job": map[string]any{"id": id, "name": j.Str("name"), "schedule": scheduleDisplay(j), "prompt": prompt,
			"skills": j.Skills(), "deliver": j.Str("deliver"), "repo": s.trusted(j)}, "script_output": scriptOut, "run_context": runContext,
			"time": s.at(s.o.Now())}
		v := s.o.OnSchedule(ctx, id, j.Str("name"), ev)
		acted = acted || v.Ran > 0
		if v.Untrusted != "" {
			_ = messaging.MarkUntrusted(ctx, v.Untrusted)
		}
		switch {
		case s.isStopping() && v.Action != "pass":
			return interrupted("")
		case v.Action == "reply":
			commit() // the monitor's change was handled
			return outcome{status: wire.StatusOK, text: v.Text, doc: v.Text + "\n\n(answered by the handler " + v.By + ", no turn)"}
		case v.Action == "silent":
			commit()
			return outcome{status: wire.StatusSilent, doc: "the handler " + v.By + " kept the run silent"}
		case len(v.Context) > 0:
			scriptBlock += fence("Handler Notes", "Your on_schedule handlers noted this for the run.", strings.Join(v.Context, "\n\n"))
		}
	}
	return s.lane(ctx, j, slot, session, prompt, release, &gateResult{runContext: runContext, scriptBlock: scriptBlock, commit: commit, acted: acted})
}

// lane runs a gated job's turn once its gate says the agent runs: it releases the gates' cap and
// takes a turn slot into *slot. None free, or an older job waiting for one, is statusBusy with
// the gate's result, which the job keeps while it waits.
func (s *Scheduler) lane(ctx context.Context, j *Job, slot *Slot, session, prompt string, release func(), gate *gateResult) outcome {
	release()
	gate.untrusted, gate.screened = messaging.UntrustedWhy(ctx), messaging.ScreenedWhy(ctx)
	if *slot == nil {
		id := j.ID()
		if s.ahead(id, dueAt(j, s.o.Now())) {
			// an older job waits for the lane: it goes first (the kick lets it try now, the lane
			// may be free), and this one waits behind it with its gate's result
			s.yield(id)
			select {
			case s.kick <- struct{}{}:
			default:
			}
			return outcome{status: statusBusy, err: "an older job waits for the jobs' turn", gate: gate}
		}
		r, err := s.o.Turns.Reserve(session, wire.Session{Source: SourceCron, Title: j.Name()})
		if err != nil {
			return outcome{status: statusBusy, err: err.Error(), gate: gate}
		}
		*slot = r
	}
	return s.turn(ctx, j, slot, session, prompt, gate)
}

// recovery is the gate of a run whose script-only script or monitor failed: instead of posting
// the raw failure, the agent gets a turn to set the run right (run it again, fix the script) and
// to say plainly what is wrong when it cannot. nil, so the failure is posted as it is, when no
// agent runs here or the job has failed failureNudgeAt runs in a row: a job that keeps failing
// does not spend a turn on every run.
func (s *Scheduler) recovery(j *Job, what, script, out string) *gateResult {
	if s.o.Turns == nil || j.Int("failure_streak") >= failureNudgeAt {
		return nil
	}
	return &gateResult{scriptBlock: fence("Script Error", "The job's "+what+" `"+script+"` failed:", capPrompt(out)),
		commit: func() {}, recover: recoverPrompt(what, script, j.Bool("no_agent")), acted: true}
}

// rerunHint is how the agent runs a job's script again from its home, as the scheduler runs it:
// from the script's own directory.
func rerunHint(script string) string {
	if filepath.IsAbs(script) {
		script = filepath.Base(script)
	}
	dir, name := filepath.Split(filepath.ToSlash(script))
	run := "python3 "
	switch strings.ToLower(filepath.Ext(name)) {
	case ".sh", ".bash":
		run = "bash "
	case ".luau":
		return "a .luau script runs in the scheduler's sandbox, not the terminal: if it is wrong, fix it in scripts/ (your change is reviewed like any other); its next run uses the fix."
	}
	return "if the failure looks transient (a network error, a timeout, a response cut short), run it again with the terminal (`cd " +
		strings.TrimSuffix("scripts/"+dir, "/") + " && " + run + name + "`); if the script is wrong, fix it in scripts/ (your change is " +
		"reviewed like any other) and run it again."
}

// recoverPrompt is a recovery's task, in place of the job's prompt (a script-only job has none).
func recoverPrompt(what, script string, scriptOnly bool) string {
	done := "If it works now, reply exactly [SILENT]: the job's next run goes on as usual."
	if scriptOnly {
		done = "If it works now, reply with exactly what it printed and nothing else, as the job delivers its " +
			"script's output; reply exactly [SILENT] if it printed nothing or its last line is {\"wakeAgent\": false}."
	}
	return "This run is a recovery: the job's " + what + " `" + script + "` failed (above), and you have this turn to set it " +
		"right before anyone is told. Find out why: " + rerunHint(script) + " If running it again could repeat something " +
		"the failed run already did, such as a post or a paid call, check that first. Do not do the job's work another " +
		"way and do not change its schedule.\n\n" + done + " If it still fails, put [CRON_FAILURE] alone on the first " +
		"line, then say in two or three plain sentences what failed, what you tried and what someone needs to do; no " +
		"stack traces or raw output (the run's record keeps them)."
}

// turn runs an agent job's turn in *slot, once its gate (if any) has run: the monitor's output is
// stored first (commit), then the prompt is built with the gate's blocks. A recovery's turn runs
// its own prompt, and its record keeps the failure it was given.
func (s *Scheduler) turn(ctx context.Context, j *Job, slot *Slot, session, prompt string, gate *gateResult) outcome {
	if gate.recover == "" {
		return s.runTurn(ctx, j, slot, session, prompt, gate)
	}
	o := s.runTurn(ctx, j, slot, session, gate.recover, gate)
	o.doc = gate.scriptBlock + o.doc
	return o
}

func (s *Scheduler) runTurn(ctx context.Context, j *Job, slot *Slot, session, prompt string, gate *gateResult) outcome {
	id := j.ID()
	defer s.budget.end(runTokenOf(ctx)) // the run's recheck count ends with it
	s.unwait(id)
	s.warnOnce("busy:"+id, "")
	s.warnOnce("yield:"+id, "")
	if messaging.UntrustedWhy(ctx) == "" && messaging.ScreenedWhy(ctx) == "" {
		gate.commit()
	}
	runContext, scriptBlock := gate.runContext, gate.scriptBlock
	opts := loop.Options{Tools: s.toolsFor(j), Job: true, Screened: j.Str("screened")}
	if model, provider := j.Str("model"), j.Str("provider"); model != "" || provider != "" {
		if s.o.Model == nil {
			s.warnOnce("model:"+id, fmt.Sprintf("job %s pins model %q (provider %q): not applied, it runs on the agent's model", id, model, provider))
		} else {
			client, err := s.o.Model(ctx, model, provider)
			if err != nil {
				return outcome{status: wire.StatusError, err: s.o.Env.Redact("the job's model: " + err.Error()), session: session}
			}
			opts.LLM = client
		}
	}
	input := s.buildPrompt(j, session, prompt, scriptBlock, runContext)
	res, err := (*slot).Turn(ctx, input, opts)
	if res != nil {
		session = res.Session
		if s.o.End != nil {
			_ = s.o.End(res.Session, "cron_complete")
		}
	}
	if err != nil {
		if ctx.Err() != nil || s.isStopping() {
			return interrupted(session)
		}
		// a model out of the network's reach is reported in plain words (the turn logged the dial
		// error); before the first step, with nothing before the turn that may have acted, the run
		// did nothing and may go again (finish)
		return outcome{status: wire.StatusError, err: s.o.Env.Redact(llm.Plain(err)), session: session,
			rerun: !gate.acted && llm.Unreachable(err) && (res == nil || res.Steps == 0)}
	}
	reply := strings.TrimSpace(res.Text)
	doc := res.Text
	if lines := strings.Split(reply, "\n"); strings.TrimRight(lines[0], " \t\r") == "[CRON_FAILURE]" {
		why := strings.TrimSpace(strings.Join(lines[1:], "\n"))
		if why == "" {
			why = "the agent reported the run as failed"
		}
		return outcome{status: wire.StatusError, err: why, session: session, doc: doc}
	}
	switch {
	case reply == "":
		return outcome{status: wire.StatusError, err: "the agent's reply was empty", session: session}
	case Silent(reply):
		return outcome{status: wire.StatusSilent, session: session, doc: doc}
	}
	return outcome{status: wire.StatusOK, text: res.Text, session: session, doc: doc}
}

// capPrompt cuts a script's output (or its failure) to maxScriptPrompt bytes for the prompt or a
// failure notice, with a note of its size.
func capPrompt(out string) string {
	if len(out) <= maxScriptPrompt {
		return out
	}
	return strings.ToValidUTF8(out[:maxScriptPrompt], "") + fmt.Sprintf("\n... [script output truncated: %d bytes, the first %d shown]", len(out), maxScriptPrompt)
}

// fence is a "## heading" data block before the prompt.
func fence(heading, intro, body string) string {
	return fmt.Sprintf("## %s\n%s\n\n```\n%s\n```\n\n", heading, intro, body)
}

// wakes is the script's wake gate: false only when its last non-empty line is JSON
// {"wakeAgent": false}.
func wakes(out string) bool {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		var gate map[string]any
		if json.Unmarshal([]byte(l), &gate) != nil {
			return true
		}
		return gate["wakeAgent"] != false
	}
	return true
}

var silentTokens = map[string]bool{"[silent]": true, "silent": true, "no_reply": true, "no reply": true, "[no_reply]": true}

// Silent is a reply that asks for no delivery: "[SILENT]" (or SILENT, NO_REPLY, NO REPLY) as the
// whole reply, or as its own first or last line; case and surrounding space do not matter. The
// token inside a sentence is content.
func Silent(reply string) bool {
	r := strings.TrimSpace(reply)
	if silentTokens[strings.ToLower(r)] {
		return true
	}
	lines := strings.Split(r, "\n")
	first, last := strings.TrimSpace(lines[0]), strings.TrimSpace(lines[len(lines)-1])
	return silentTokens[strings.ToLower(first)] || silentTokens[strings.ToLower(last)]
}

// cronHint opens every agent run's prompt: what a scheduled run is and how to stay silent.
const cronHint = "[Scheduled job: you are running as a scheduled job, not in a conversation. Your final reply is " +
	"delivered as the job's output: do not send it yourself. If there is genuinely nothing new to report, reply " +
	"with exactly \"[SILENT]\" and nothing else; it is a control token, so never translate it or add to it. If " +
	"the run cannot do its task and must count as failed, put [CRON_FAILURE] alone on the first line and say why " +
	"below it. This is one run of an existing job: do not create or change scheduled jobs because the task " +
	"below mentions a schedule. If what you find calls for a later check (a date, a condition), say in your report " +
	"what to check, when, and who should.]\n\n"

// lateGrace is how late a one-time job's run may start before its prompt says so.
const lateGrace = 15 * time.Minute

// lateNote tells a one-time job's run that it starts late (the runtime was not running at its
// time), so a reminder or a check says so instead of pretending to be on time; "" otherwise.
func lateNote(j *Job, now time.Time, loc *time.Location) string {
	sch := j.Schedule()
	if sch.Kind != "once" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, sch.RunAt)
	if err != nil || now.Sub(t) <= lateGrace {
		return ""
	}
	return "[This one-time job was due " + Local(t, loc) + " and runs late: the runtime was not running then. " +
		"Say so if the lateness matters to what you report.]\n\n"
}

// buildPrompt is the run's input: the hint, the script's block, the prompt and the monitor's run
// context, after the job's skills (each loaded as skill_view does, for this session).
func (s *Scheduler) buildPrompt(j *Job, session, prompt, scriptBlock, runContext string) string {
	p := prompt
	if runContext != "" {
		p += "\n\n## Run Context\n" + runContext
	}
	p = cronHint + s.recheckHint(j) + s.steerHint(j) + lateNote(j, s.o.Now(), s.o.Location) + scriptBlock + p
	names := j.Skills()
	if len(names) == 0 {
		return p
	}
	parts, missing := []string{}, []string{}
	for _, n := range names {
		if s.o.Skills == nil {
			missing = append(missing, n)
			continue
		}
		v, err := s.o.Skills.View(session, n, "")
		if err != nil {
			missing = append(missing, n)
			s.logf("job %s: skill %s: %v", j.ID(), n, err)
			continue
		}
		parts = append(parts, fmt.Sprintf("[The job loads the %q skill: follow its instructions. Its SKILL.md (directory %s) follows.]\n\n%s", v.Name, v.SkillDir, strings.TrimSpace(v.Content)))
	}
	if len(missing) > 0 {
		parts = append([]string{fmt.Sprintf("[The job lists skills that were not found and are skipped: %s. Start your reply with a one-line notice of it.]", strings.Join(missing, ", "))}, parts...)
	}
	return strings.Join(append(parts, p), "\n\n")
}

// monitorGate compares the monitor's output with the one that last woke the agent (its exact
// bytes' hash, Hermes' monitor_state). Unchanged: false. Changed, or the first run: the block
// for the prompt (the diff and the current output), and store, which keeps the new output and
// hash; execute calls it once the run holds its turn slot and before the turn, so a failed run
// does not alert on the same output again, and a run the busy agent could not take does.
func (s *Scheduler) monitorGate(j *Job, out string) (string, bool, func()) {
	sum := sha256.Sum256([]byte(out))
	hash := hex.EncodeToString(sum[:])
	prev, had := j.monitor()
	if had && prev.LastOutputHash == hash {
		return "", false, nil
	}
	snap := filepath.Join(s.state, "monitor", safeID(j.ID())+".out")
	shown := out
	if len([]rune(shown)) > maxShown {
		shown = string([]rune(shown)[:maxShown]) + "\n... [output truncated]"
	}
	current := "### Current output\n\n```\n" + shown + "\n```"
	block := "## Monitor Baseline (first run)\n\nThis is the first observation of the monitored source: there is no previous output to compare with.\n\n" + current
	if had {
		old, _ := os.ReadFile(snap)
		diff := unifiedDiff(string(old), out)
		if len([]rune(diff)) > maxDiff {
			diff = string([]rune(diff)[:maxDiff]) + "\n... [diff truncated]"
		}
		block = "## MONITOR CHANGE DETECTED\n\nThe monitored source's output changed since the last run.\n\n### Diff (previous → current)\n\n```diff\n" + diff + "\n```\n\n" + current
	}
	id := j.ID()
	return block, true, func() {
		if err := fsx.WriteAtomicIn(snap, s.tmp, []byte(out), 0o600); err != nil {
			s.logf("job %s: monitor snapshot: %v", id, err)
		}
		state := monitorState{LastOutputHash: hash, LastChangedAt: s.at(s.o.Now())}
		if err := s.mutate(func(f *File) (bool, error) {
			if live := f.Find(id); live != nil {
				live.Set("monitor_state", state)
				return true, nil
			}
			return false, nil
		}); err != nil {
			s.logf("job %s: monitor state: %v", id, err)
		}
	}
}

// finish delivers a run's output and records it on the job: last run, status, error, failure
// streak (one more on a failure, reset by any success), runs completed, and the next run
// (re-anchored on the end of the run; none once repeat.times runs are done).
func (s *Scheduler) finish(ctx context.Context, j *Job, o outcome) {
	id, now := j.ID(), s.o.Now()
	decision, decided := s.looks.take(runTokenOf(ctx))
	settled := false
	settle := func() bool { settled = true; return s.settleRun(id) }
	defer func() {
		if !settled { // the file could not be read: the job is let go all the same
			s.settleRun(id)
		}
	}()
	if o.status == statusBusy {
		// the gate ran but no turn was free: due again as it was, nothing recorded (a run asked
		// for meanwhile is that same due run), in line for the lane with its gate's result
		s.warnOnce("busy:"+id, fmt.Sprintf("job %s: its gate wants a turn but none is free (%s); it waits for one with its gate's result", id, o.err))
		if err := s.mutate(func(f *File) (bool, error) {
			settle()
			if live := f.Find(id); live != nil {
				live.Set("running", false)
				due := j.Str("next_run_at")
				if _, ok := parseStamp(due); !ok {
					due = s.at(now)
				}
				live.Set("next_run_at", due)
				// the gate's result is kept only for the definition it ran on: a job changed (or
				// paused) while its gate ran runs its gate again
				if o.gate != nil && live.Enabled() && sameDefinition(live, j) {
					s.wait(id, dueAt(j, now), s.nextAfter(j, now), o.gate)
				} else {
					s.unwait(id)
				}
				return true, nil
			}
			return false, nil
		}); err != nil {
			s.logf("job %s: %v", id, err)
		}
		return
	}
	if o.status == statusInterrupted {
		s.record(j, o, now)
		if err := s.mutate(func(f *File) (bool, error) {
			settle()
			if live := f.Find(id); live != nil {
				live.Set("running", false)
				if steered(live) {
					s.cutLook(live, now)
					return true, nil
				}
				if live.Schedule().Kind == "once" {
					interruptOnce(live, "interrupted: the runtime stopped during its one run; not run again (it may have acted)")
					return true, nil
				}
				live.Set("next_run_at", s.at(now)) // due again at the next start
				return true, nil
			}
			return false, nil
		}); err != nil {
			s.logf("job %s: %v", id, err)
		}
		s.logf("job %s: interrupted by the shutdown; due again at the next start", id)
		return
	}
	if o.rerun && j.Str(rerunKey) == "" {
		s.rerun(j, o, now, settle)
		return
	}
	streak := j.Int("failure_streak")
	if o.failed() {
		streak++
		if streak >= failureNudgeAt {
			o.text += fmt.Sprintf("\n\nThis job has failed %d runs in a row: worth a review. Fix its prompt or script, or pause it (cronjob_manage, action pause).", streak)
		}
	}
	if o.pause != "" {
		o.text = fmt.Sprintf("⚠ Job '%s' was paused: %s", j.Name(), o.pause)
	}
	report := o          // what is delivered: a look that closes its job adds why
	var failure *outcome // and its failure, when failures have their own lane
	var seen *Job
	if steered(j) && o.pause == "" {
		// settled on the job as it is now: a conversation may have changed it meanwhile
		if err := s.mutate(func(f *File) (bool, error) { seen = f.Find(id); return false, nil }); err != nil {
			s.logf("job %s: %v", id, err)
		}
		if seen == nil || !steered(seen) {
			seen = nil
		} else if decision = settleLook(seen, j, decision, decided, o.failed(), now); decision.done {
			report, failure = closing(j, o, decision)
		}
	}
	deliveryErr, heldNote := "", ""
	reported := report.text != "" && (report.status == wire.StatusOK || report.failed())
	if reported {
		deliveryErr, heldNote = s.deliver(ctx, j, report)
	}
	if failure != nil && deliveryErr == "" && heldNote == "" {
		deliveryErr, heldNote = s.deliver(ctx, j, *failure)
	}
	// only a job the agent made pauses on held reports: a repo job's state is agent.yaml's (a
	// rehydrate would undo the pause), and under marked: internal its reports are not held
	ownJob := !s.trusted(j)
	s.record(j, o, now)
	// Detailed diagnostics stay in the private Raw run record. The public job
	// metadata is read by cronjob_manage in later, potentially trusted turns.
	publicError, publicPause, publicDeliveryError := o.err, o.pause, deliveryErr
	if messaging.UntrustedWhy(ctx) != "" {
		if publicError != "" {
			publicError = "The quarantined run failed; detailed output is retained in its private run record."
		}
		if publicPause != "" {
			publicPause = "The quarantined run could not continue; review its private run record."
		}
		if publicDeliveryError != "" {
			publicDeliveryError = "Scheduled forwarding was refused because this run is quarantined."
		}
	}
	err := s.mutate(func(f *File) (bool, error) {
		requested := settle() // with the record, so a `run` asked meanwhile is neither lost nor run twice
		live := f.Find(id)
		if live == nil {
			return false, nil // removed while it ran
		}
		live.Set("last_run_at", s.at(now))
		status := o.status
		if !o.failed() && deliveryErr != "" {
			status = "delivery_failed" // the run worked: the streak stands
		}
		live.Set("last_status", status)
		live.Set("last_execution_status", o.status)
		live.Set("delivery_hold", deliveryErr != "")
		if o.failed() {
			live.Set("last_error", publicError)
			live.Set("failure_streak", streak)
		} else {
			live.Set("last_error", nil)
			live.Set("failure_streak", 0)
		}
		switch {
		case deliveryErr != "":
			live.Set("last_delivery_error", publicDeliveryError)
		case heldNote != "":
			live.Set("last_delivery_error", heldNote) // held for approval: the job keeps its schedule
		default:
			live.Set("last_delivery_error", nil)
		}
		// reports held for a person in a row: nobody sees the job's work, so it stops spending runs
		held := live.Int("held_streak")
		switch {
		case heldNote != "":
			held++
		case reported:
			held = 0 // a report went (or failed to go): a run with nothing to say keeps the count
		}
		if held > 0 || live.Has("held_streak") {
			live.Set("held_streak", held)
		}
		times, completed := live.Repeat()
		completed++
		live.SetCompleted(completed)
		stillSteers := steered(live) && o.pause == ""
		if stillSteers {
			if seen == nil {
				// given its goal while it ran as an ordinary job: that run was no look
				seen, decision = live, look{at: now.Add(lookFallback), check: live.Str("next_check")}
			}
			s.applyLook(live, j, seen, decision, requested, now)
		}
		closed := stillSteers && live.Str("state") == "completed"
		switch {
		case o.pause == "" && ownJob && held >= heldPauseAt && !closed:
			live.Set("enabled", false)
			live.Set("state", "paused")
			live.Set("paused_at", s.at(now))
			live.Set("paused_reason", fmt.Sprintf("Auto-paused by the scheduler: its last %d reports waited for a person's approval. "+
				"Resume it once they are seen, or make it deliver where its reports can go.", held))
		case o.pause != "":
			live.Set("enabled", false)
			live.Set("state", "paused")
			live.Set("paused_at", s.at(now))
			live.Set("paused_reason", "Auto-paused by the scheduler: "+publicPause)
		case stillSteers: // applyLook set its next look, or closed it
		case times > 0 && completed >= times:
			live.Set("enabled", false)
			live.Set("state", "completed")
			live.Set("next_run_at", nil)
		default:
			live.Set("running", true) // the run's own status stands (noNext)
			if s.advanceNext(live, now, now) && requested {
				live.Set("next_run_at", s.at(now)) // `run` was asked while it ran
			}
		}
		live.Set("running", false)
		if live.Has(rerunKey) {
			live.Set(rerunKey, nil) // this run was the re-run (or came first): its outcome stands
		}
		if k, _ := healthState(live); k == "" {
			clearHealthNoted(live) // healthy again: a later failure is told again
		}
		return true, nil
	})
	if err != nil {
		s.logf("job %s: %v", id, err)
	}
	line := fmt.Sprintf("job %s: %s", id, statusLine(o, deliveryErr))
	s.logf("%s", line)
}

// rerun settles a run whose model could not be reached before its first step, with nothing
// before the turn that may have acted (outcome.rerun; a host that woke before its network, a link
// that dropped): it did nothing, so nobody is told yet and nothing counts (no status, streak or
// completed run; a one-time job is not completed). The job is due again rerunAfter from now (its
// own next run when that comes sooner; a `run` asked meanwhile: now), and rerunKey keeps that time
// in cron/jobs.json, across a restart: the next run to finish is the re-run, whose outcome is
// recorded and reported as any run's, a second unreachable failure too. The run's record says so.
func (s *Scheduler) rerun(j *Job, o outcome, now time.Time, settle func() bool) {
	id, at := j.ID(), now.Add(rerunAfter)
	if err := s.mutate(func(f *File) (bool, error) {
		requested := settle()
		live := f.Find(id)
		if live == nil {
			return false, nil // removed while it ran
		}
		live.Set("running", false)
		if next, ok := parseStamp(live.Str("next_run_at")); requested {
			at = now
		} else if ok && next.Before(at) {
			at = next
		}
		if steered(live) && rescheduled(live, j) && !requested {
			if next, ok := parseStamp(live.Str("next_run_at")); ok {
				at = next
				return true, nil // a conversation set its next look meanwhile: that stands
			}
		}
		live.Set("next_run_at", s.at(at))
		live.Set(rerunKey, s.at(at))
		return true, nil
	}); err != nil {
		s.logf("job %s: %v", id, err)
	}
	o.doc = fmt.Sprintf("No step ran: the job runs again at %s, once, before the failure is reported.", s.at(at))
	s.record(j, o, now)
	s.logf("job %s: %s; no step ran: it runs again at %s, once, before anyone is told (session=%s)", id, o.err, s.at(at), o.session)
}

func statusLine(o outcome, deliveryErr string) string {
	s := o.status
	if o.err != "" {
		s += " (" + clip(o.err, 200) + ")"
	}
	if deliveryErr != "" {
		s += "; delivery: " + clip(deliveryErr, 200)
	}
	if o.session != "" {
		s += " session=" + o.session
	}
	return s
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// deliver sends the output to the lane's targets: failure_deliver for a failure when the job has
// one, else deliver. "" when every target took it (or there is none: a local job's report is its
// run record). A tainted run's report is held for the owner's approval instead (hold): held is
// then the job's public note, and the job keeps its schedule.
func (s *Scheduler) deliver(ctx context.Context, j *Job, o outcome) (errText, held string) {
	lane := j.Str("deliver")
	if o.failed() {
		if fd := strings.TrimSpace(j.Str("failure_deliver")); fd != "" {
			lane = fd
		}
	}
	var origin json.RawMessage
	if j.Has("origin") {
		origin = j.raw["origin"]
	}
	targets, err := Targets(lane, origin)
	if err != nil {
		return err.Error(), ""
	}
	if len(targets) == 0 {
		return "", "" // local: the run record is the delivery, tainted or not
	}
	if messaging.ScreenedWhy(ctx) != "" && !Silent(o.text) {
		// a run that took in screened web content (a mark beside it or not): its report goes only
		// as the screen passes it, else it is held for a person (docs/needletail.md §7, "Screened
		// web content"); each deliverer screens it again as its handlers leave it (Delivery.Screened)
		if messaging.ScreenOutbound(ctx, "the report of scheduled job "+j.Name(), o.text) != nil {
			return "", s.hold(ctx, j, o, targets)
		}
	}
	if messaging.UntrustedWhy(ctx) != "" {
		if !s.admits(ctx, j, o, targets) {
			return "", s.hold(ctx, j, o, targets)
		}
		return s.enqueue(ctx, j, o, targets, true), ""
	}
	return s.enqueueDelivery(ctx, j, o, targets), ""
}

// admits is whether the deliverer lets a marked run's report reach every one of targets without
// a person (Admitter; none: it is held). One target outside holds the whole report.
func (s *Scheduler) admits(ctx context.Context, j *Job, o outcome, targets []Target) bool {
	a, ok := s.o.Deliver.(Admitter)
	if !ok {
		return false
	}
	for _, t := range targets {
		if !a.Admits(ctx, Delivery{JobID: j.ID(), JobName: j.Name(), Target: t, Text: o.text, Failure: o.failed(), Session: o.session, Trusted: s.trusted(j)}) {
			return false
		}
	}
	return true
}

// record keeps the run's output in state/needletail/jobs/<id>/<time>.md (the newest
// keepOutputs per job): what a "local" job delivers to, and what any run left. A run that had
// nothing to do (no_change) leaves none.
func (s *Scheduler) record(j *Job, o outcome, at time.Time) {
	if o.status == wire.StatusNoChange {
		return
	}
	dir := filepath.Join(s.out, safeID(j.ID()))
	var b strings.Builder
	fmt.Fprintf(&b, "# Job: %s\n\n- id: %s\n- run: %s\n- status: %s\n", j.Name(), j.ID(), s.at(at), o.status)
	if o.session != "" {
		fmt.Fprintf(&b, "- session: %s\n", o.session)
	}
	if o.err != "" {
		fmt.Fprintf(&b, "- error: %s\n", o.err)
	}
	body := o.doc
	if body == "" {
		body = o.text
	}
	if body != "" {
		fmt.Fprintf(&b, "\n## Response\n\n%s\n", body)
	}
	name := at.UTC().Format("20060102T150405.000") + ".md"
	if err := fsx.WriteAtomicIn(filepath.Join(dir, name), s.tmp, []byte(s.o.Env.Redact(b.String())), 0o600); err != nil {
		s.logf("job %s: run record: %v", j.ID(), err)
		return
	}
	entries, _ := os.ReadDir(dir)
	names := []string{}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".md") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for len(names) > keepOutputs {
		_ = os.Remove(filepath.Join(dir, names[0]))
		names = names[1:]
	}
}

// newID is a job id: 12 hex digits, like Hermes'.
func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// scheduleDisplay is how a job's schedule reads (its display, else its expression or interval).
func scheduleDisplay(j *Job) string {
	sc := j.Schedule()
	switch {
	case sc.Display != "":
		return sc.Display
	case sc.Expr != "":
		return sc.Expr
	case sc.Minutes > 0:
		return fmt.Sprintf("every %dm", sc.Minutes)
	}
	return j.Str("schedule_display")
}

// interruptOnce completes a one-time job whose one run the runtime cut short: at most once.
func interruptOnce(j *Job, why string) {
	_, done := j.Repeat()
	j.SetCompleted(done + 1)
	j.Set("enabled", false)
	j.Set("state", "completed")
	j.Set("next_run_at", nil)
	j.Set("last_status", wire.StatusError)
	j.Set("last_error", why)
}
