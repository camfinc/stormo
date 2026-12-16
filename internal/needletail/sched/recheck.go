package sched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/camfinc/stormo/internal/needletail/fsx"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/tools"
)

// RecheckTool lets a scheduled run plan one later check of its own: a one-time job, made only
// in a run of a job agent.yaml allows it (schedules[].rechecks, the owner's opt-in), never in a
// conversation and never from a run that read untrusted input.
const RecheckTool = "schedule_recheck"

// Bounds on run-made rechecks: MaxRunMadePerDay per agent per day on its clock (made, or made and
// removed since), and how long a person's removal keeps a recheck from being made again.
const (
	MaxRunMadePerDay = 3
	TombstoneKeep    = 400 * 24 * time.Hour
	maxPurpose       = 120
)

const recheckDescription = `Set one later check of your own: a one-time run of this job's agent at a date you choose (5 minutes to 400 days ahead), for a finding with a date or condition that needs checking again (a sale opening, an expiry, a launch to recheck). Use it only when the later check changes what someone should do; say in your report that you set it.

The recheck runs with this job's skills, script and delivery, in a fresh session: its prompt must be self-contained (what to check, why, what to report; [SILENT] when nothing changed). It cannot schedule anything itself. The same purpose for the same day is made once (a repeat call answers the existing one); a person's removal is final.`

const recheckSchema = `{"type":"object","properties":{
"at":{"type":"string","description":"When, on your clock: \"2027-03-13 09:00\", \"monday 9am\", \"tomorrow 14:00\" or RFC 3339."},
"purpose":{"type":"string","description":"A short, stable name for what is rechecked (\"Bogota concert ticket sale opening\"): the same purpose on the same day is one recheck."},
"prompt":{"type":"string","description":"The recheck run's whole, self-contained task (at most 4 KB)."}
},"required":["at","purpose","prompt"]}`

type recheckArgs struct {
	At      string `json:"at"`
	Purpose string `json:"purpose"`
	Prompt  string `json:"prompt"`
}

// runJobKey carries the job a scheduled run belongs to and the run's own token (fixed for the
// run, whatever its session becomes on compaction), for RecheckTool and its budget.
type runJobKey struct{}

type runJob struct{ job, run string }

func withRunJob(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, runJobKey{}, runJob{job: id, run: id + ":" + newID()})
}

func runJobOf(ctx context.Context) string { r, _ := ctx.Value(runJobKey{}).(runJob); return r.job }

func runTokenOf(ctx context.Context) string { r, _ := ctx.Value(runJobKey{}).(runJob); return r.run }

// recheckBudget counts the rechecks each run made (by its session).
type recheckBudget struct {
	mu  sync.Mutex
	per map[string]int
}

func (b *recheckBudget) take(session string, max int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.per == nil {
		b.per = map[string]int{}
	}
	if b.per[session] >= max {
		return false
	}
	b.per[session]++
	return true
}

func (b *recheckBudget) give(session string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.per[session] > 0 {
		b.per[session]--
	}
}

func (b *recheckBudget) end(session string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.per, session)
}

// allowsRechecks is how many rechecks a run of j may make: agent.yaml's, for a repo job only.
func (s *Scheduler) allowsRechecks(j *Job) int {
	if !s.trusted(j) {
		return 0
	}
	n := j.Int("rechecks")
	if n > 3 {
		n = 3
	}
	if n < 0 {
		n = 0
	}
	return n
}

// RecheckToolDef is the schedule_recheck tool, offered only by name to the runs of jobs that
// allow it (toolsFor).
func (s *Scheduler) RecheckToolDef() tools.Tool {
	return tools.Tool{Name: RecheckTool, Description: recheckDescription, Schema: json.RawMessage(recheckSchema), JobOnly: true,
		Run: func(ctx context.Context, env *tools.Env, raw json.RawMessage) (any, error) {
			var a recheckArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, fmt.Errorf("bad arguments: %v", err)
			}
			parent := runJobOf(ctx)
			if parent == "" || !messaging.Scheduled(ctx) {
				return nil, errors.New("schedule_recheck works only in a scheduled run of a job that allows rechecks")
			}
			why := messaging.UntrustedWhy(ctx)
			if why == "" && env != nil && env.Untrusted != nil {
				why = env.Untrusted(ctx, env.Session)
			}
			if why != "" {
				// what the run took in could steer a later run: nothing is scheduled from it
				return nil, fmt.Errorf("this run read input you may not obey (%s): it cannot schedule; say in your report what should be checked, and when", why)
			}
			// screened web content does not stop a recheck, but the recheck run keeps it: its own
			// sends are screened and its durable changes checked as this run's are (§7, "Screened
			// web content")
			return s.recheck(parent, runTokenOf(ctx), a, tools.AuthorityWhy(ctx, env))
		}}
}

var spaceRe = regexp.MustCompile(`\s+`)

// recheckKey is a recheck's identity: its parent, its purpose (case and spacing aside) and its
// day on the agent's clock.
func recheckKey(parent, purpose string, at time.Time) string {
	p := strings.ToLower(spaceRe.ReplaceAllString(strings.TrimSpace(purpose), " "))
	return parent + "|" + p + "|" + at.Format("2006-01-02")
}

func (s *Scheduler) recheck(parent, run string, a recheckArgs, screened string) (any, error) {
	a.Purpose = strings.TrimSpace(a.Purpose)
	switch {
	case a.Purpose == "" || len(a.Purpose) > maxPurpose:
		return nil, fmt.Errorf("purpose is required, at most %d bytes", maxPurpose)
	case strings.TrimSpace(a.Prompt) == "":
		return nil, errors.New("prompt is required: the recheck run's whole task")
	case len(a.Prompt) > 4<<10:
		return nil, errors.New("the prompt is at most 4 KB")
	}
	if why := ScanPrompt(a.Prompt); why != "" {
		return nil, errors.New(why)
	}
	now := s.o.Now()
	at := strings.TrimSpace(a.At)
	if !IsOnce(at) {
		at = "once at " + at
	}
	sch, err := ParseOnce(at, now, s.o.Location)
	if err != nil {
		return nil, err
	}
	runAt, _ := time.Parse(time.RFC3339, sch.RunAt)
	key := recheckKey(parent, a.Purpose, runAt.In(s.loc()))
	// the parent's delivery, checked against the policy before anything is made (a refused
	// target would make a child whose every report is refused)
	var deliver, failure string
	var origin json.RawMessage
	if err := s.mutate(func(f *File) (bool, error) {
		p := f.Find(parent)
		if p == nil {
			return false, fmt.Errorf("no job %s", parent)
		}
		deliver, failure = orDefault(p.Str("deliver"), "origin"), p.Str("failure_deliver")
		if p.Has("origin") {
			origin = append(json.RawMessage{}, p.raw["origin"]...)
		}
		return false, nil
	}); err != nil {
		return nil, err
	}
	lanes := cronArgs{Deliver: &deliver}
	if failure != "" {
		lanes.FailureDeliver = &failure
	}
	if err := s.checkLanes(lanes, origin); err != nil {
		return nil, fmt.Errorf("this job's delivery cannot take a recheck (%v): say in your report what should be checked", err)
	}
	var made *Job
	existing, took := false, false
	err = s.mutate(func(f *File) (bool, error) {
		p := f.Find(parent)
		if p == nil {
			return false, fmt.Errorf("no job %s", parent)
		}
		max := s.allowsRechecks(p)
		if max == 0 {
			return false, errors.New("this job does not allow rechecks (agent.yaml schedules[].rechecks)")
		}
		if orDefault(p.Str("deliver"), "origin") != deliver || p.Str("failure_deliver") != failure {
			return false, errors.New("this job's delivery changed while the recheck was being set: try again")
		}
		// under the jobs' lock, as a removal records its tombstone: a removal and this never cross
		tomb, err := s.readTombstones()
		if err != nil {
			return false, fmt.Errorf("the removed rechecks cannot be read (%v): nothing is set", err)
		}
		if _, gone := tomb.Removed[key]; gone {
			return false, errors.New("a person removed this recheck: it is not made again (say in your report if it still matters)")
		}
		for _, j := range f.Jobs {
			if j.Str("recheck_key") == key {
				made, existing = j, true
				return false, nil
			}
		}
		if !s.budget.take(run, max) {
			return false, fmt.Errorf("this run has set the %d recheck(s) its job allows", max)
		}
		took = true
		day := now.In(s.loc()).Format("2006-01-02")
		today, own := tomb.createdOn(day, s.loc()), 0
		for _, j := range f.Jobs {
			if strings.HasPrefix(j.Str("made_by"), "job:") {
				if c, ok := parseStamp(j.Str("created_at")); ok && c.In(s.loc()).Format("2006-01-02") == day {
					today++
				}
			}
			if !s.trusted(j) && !finishedOnce(j) {
				own++
			}
		}
		if today >= MaxRunMadePerDay {
			return false, fmt.Errorf("%d rechecks were set by scheduled runs today, the most there may be: say in your report what should be checked", MaxRunMadePerDay)
		}
		if own >= MaxAgentJobs {
			return false, fmt.Errorf("you have %d jobs of your own, the most there may be: say in your report what should be checked", MaxAgentJobs)
		}
		j := NewJob()
		j.Set("id", newID())
		j.Set("name", clip("Recheck: "+a.Purpose, 80))
		j.Set("prompt", a.Prompt)
		if screened != "" {
			j.Set("screened", screened) // the run keeps the screened web content it was made from
		}
		j.Set("skills", orEmptyList(p.Skills()))
		j.Set("script", nullable(p.Str("script")))
		if p.Str("script") != "" && len(p.Strings("script_args")) > 0 {
			j.Set("script_args", p.Strings("script_args")) // the parent's script as it runs it
		}
		j.Set("no_agent", false)
		j.Set("schedule", sch)
		j.Set("schedule_display", sch.Display)
		j.Set("repeat", json.RawMessage(`{"times":1,"completed":0}`))
		j.Set("enabled", true)
		j.Set("state", "scheduled")
		j.Set("created_at", s.at(now))
		j.Set("running", false)
		for _, k := range []string{"deliver", "failure_deliver", "origin", "enabled_toolsets", "model", "provider"} {
			if p.Has(k) {
				j.Set(k, json.RawMessage(append([]byte{}, p.raw[k]...)))
			}
		}
		if !j.Has("deliver") {
			j.Set("deliver", "origin")
		}
		j.Set("made_by", "job:"+parent)
		j.Set("recheck_key", key)
		j.Set("next_run_at", nil)
		s.settleNext(j, now)
		f.Jobs = append(f.Jobs, j)
		made = j
		return true, nil
	})
	if err != nil {
		if took {
			s.budget.give(run) // nothing was made: the run keeps its allowance
		}
		return nil, err
	}
	if existing {
		return map[string]any{"job": view(made), "note": "Already set: the same purpose on the same day is one recheck."}, nil
	}
	s.logf("job %s: run %s set recheck %s for %s", parent, run, made.ID(), made.Str("next_run_at"))
	return map[string]any{"job": view(made), "note": "Set. It runs once then, with this job's skills and delivery; say in your report that you set it."}, nil
}

func orEmptyList(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func (s *Scheduler) loc() *time.Location {
	if s.o.Location == nil {
		return time.UTC
	}
	return s.o.Location
}

// tombstones: the rechecks a person removed (their keys, when each was made and removed), so a
// recurring parent's later run does not make them again, and a removed one still counts toward
// the day it was made. state/needletail/recheck-tombstones.json.
type tombstones struct {
	V       int                  `json:"v"`
	Removed map[string]tombEntry `json:"removed"`
}

type tombEntry struct {
	Created string `json:"created"`
	Removed string `json:"removed"`
}

// UnmarshalJSON also reads an entry written as its removal time alone.
func (e *tombEntry) UnmarshalJSON(b []byte) error {
	var at string
	if json.Unmarshal(b, &at) == nil {
		*e = tombEntry{Removed: at}
		return nil
	}
	type plain tombEntry
	return json.Unmarshal(b, (*plain)(e))
}

// createdOn counts the removed rechecks made on day (loc's clock).
func (t tombstones) createdOn(day string, loc *time.Location) int {
	n := 0
	for _, e := range t.Removed {
		if c, ok := parseStamp(e.Created); ok && c.In(loc).Format("2006-01-02") == day {
			n++
		}
	}
	return n
}

func (s *Scheduler) tombstonePath() string { return filepath.Join(s.state, "recheck-tombstones.json") }

// readTombstones reads the file (none yet: empty); an unreadable one is an error, so nothing is
// made from a removal that cannot be checked.
func (s *Scheduler) readTombstones() (tombstones, error) {
	s.tombMu.Lock()
	defer s.tombMu.Unlock()
	t := tombstones{V: 1, Removed: map[string]tombEntry{}}
	b, err := os.ReadFile(s.tombstonePath())
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal(b, &t); err != nil {
		return t, err
	}
	if t.Removed == nil {
		t.Removed = map[string]tombEntry{}
	}
	return t, nil
}

// tombstone records a removed recheck (a person's removal is final), pruning old ones; the
// removal waits for it (an unrecorded removal would let the recheck come back).
func (s *Scheduler) tombstone(key, created string, now time.Time) error {
	if key == "" {
		return nil
	}
	t, err := s.readTombstones()
	if err != nil {
		return err
	}
	s.tombMu.Lock()
	defer s.tombMu.Unlock()
	for k, e := range t.Removed {
		if ts, ok := parseStamp(e.Removed); !ok || now.Sub(ts) > TombstoneKeep {
			delete(t.Removed, k)
		}
	}
	t.Removed[key] = tombEntry{Created: created, Removed: s.at(now)}
	b, _ := json.MarshalIndent(t, "", " ")
	if err := os.MkdirAll(s.state, 0o750); err != nil {
		return err
	}
	return fsx.WriteAtomic(s.tombstonePath(), b, 0o640)
}

// recheckHint opens a run's prompt when its job allows rechecks.
func (s *Scheduler) recheckHint(j *Job) string {
	n := s.allowsRechecks(j)
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("[This job allows you to set up to %d later recheck(s) of your own with %s: a one-time run at a date you choose, "+
		"for a finding with a date or a condition that needs checking again and changes what someone should do. Set one only then, "+
		"and say in your report that you did.]\n\n", n, RecheckTool)
}
