package sched

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

type steerRig struct {
	*rig
	cron func(map[string]any) map[string]any
	id   string
	last map[string]any // the last next_look result
	bad  bool           // it was refused
	then func()         // runs after the look decided, before it ends
}

// newSteerRig has one self-steering job, its first look 2026-10-22 09:00.
func newSteerRig(t *testing.T, more map[string]any) *steerRig {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := &steerRig{rig: bareRig(t, t0)}
	r.s.o.Tools = func() []string { return append(slices.Clone(allTools), NextLookTool, RecheckTool) }
	r.cron = onceTool(t, r.rig)
	args := map[string]any{"action": "create", "name": "Concert trip", "goal": "Tell Dana when a trip can be sold; finished when they decide.",
		"notes": "Announced in October.", "schedule": "once at 2026-10-22 09:00", "deliver": "slack:C0000000009"}
	for k, v := range more {
		args[k] = v
	}
	out := r.cron(args)
	if out["failed"] == true {
		t.Fatalf("create: %v", out)
	}
	r.id = out["job"].(map[string]any)["job_id"].(string)
	return r
}

func (k *sink) texts() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for _, d := range k.got {
		out = append(out, d.Text)
	}
	return out
}

// look runs the job's due look, which calls next_look with args (nil: it does not) and replies.
func (r *steerRig) look(args map[string]any, reply string) string {
	r.t.Helper()
	next, ok := parseStamp(r.job(r.id).Str("next_run_at"))
	if !ok {
		r.t.Fatal("no next look")
	}
	r.advance(next.Sub(r.s.o.Now()))
	reg := tools.NewRegistry(r.s.NextLookToolDef())
	r.turns.onCtx = func(ctx context.Context) {
		if r.then != nil {
			defer r.then()
		}
		if args == nil {
			return
		}
		b, _ := json.Marshal(args)
		out, failed := reg.Call(ctx, &tools.Env{Session: "s"}, NextLookTool, string(b))
		r.last, r.bad = map[string]any{}, failed
		_ = json.Unmarshal([]byte(out), &r.last)
	}
	r.turns.reply(r.id, reply)
	r.tick()
	calls := r.turns.taken()
	if len(calls) != 1 {
		r.t.Fatalf("%d turns", len(calls))
	}
	return calls[0].input
}

func (r *steerRig) wantNext(at string) {
	r.t.Helper()
	j := r.job(r.id)
	next, _ := parseStamp(j.Str("next_run_at"))
	run, _ := time.Parse(time.RFC3339, j.Schedule().RunAt)
	if want, _ := time.Parse(time.RFC3339, at); !next.Equal(want) || !run.Equal(want) || !j.Enabled() {
		r.t.Fatalf("next look %s (run_at %s, enabled %v), want %s", next, run, j.Enabled(), at)
	}
}

// A job's whole life: a look plans the next one and leaves notes, the next reads them, a silent
// close still reaches the reader, and a new date opens it again.
func TestSteeredJobLife(t *testing.T) {
	r := newSteerRig(t, nil)
	in := r.look(map[string]any{"at": "2026-11-20 10:00", "check": "are the May dates sold out", "notes": "On sale since today; Dana told."}, "On sale.")
	if r.bad || !strings.Contains(in, "Goal: Tell Dana") || !strings.Contains(in, "Announced in October.") || !strings.Contains(in, "Look 1 of at most 8") {
		t.Fatalf("first look: %v\n%s", r.last, in)
	}
	r.wantNext("2026-11-20T10:00:00Z")
	if j := r.job(r.id); finishedOnce(j) || j.Str("last_status") != wire.StatusOK {
		t.Fatalf("after a look: %s", r.state(r.id))
	}
	in = r.look(map[string]any{"done": true, "why": "Dana decided against it."}, "[SILENT]")
	if !strings.Contains(in, "On sale since today") || !strings.Contains(in, "are the May dates sold out") || strings.Contains(in, "Announced in October.") {
		t.Fatalf("second look: %s", in)
	}
	j := r.job(r.id)
	if j.Enabled() || j.Str("state") != "completed" || j.Str("goal_closed") != "Dana decided against it." || j.Str("next_run_at") != "" {
		t.Fatalf("closed: %v", j.raw)
	}
	got := r.sink.texts()
	if len(got) != 2 || !strings.Contains(got[1], "Concert trip: Dana decided against it.") {
		t.Fatalf("delivered: %q", got)
	}
	if out := r.cron(map[string]any{"action": "resume", "job_id": r.id}); out["failed"] != true {
		t.Fatal("a closed job resumed without a date")
	}
	if out := r.cron(map[string]any{"action": "update", "job_id": r.id, "schedule": "once at 2026-12-01 09:00"}); out["failed"] == true {
		t.Fatalf("reopen: %v", out)
	}
	r.wantNext("2026-12-01T09:00:00Z")
	if _, done := r.job(r.id).Repeat(); done != 0 || r.job(r.id).Str("goal_closed") != "" {
		t.Fatal("not opened afresh")
	}
}

// A look that decides nothing, or fails, is followed by another a day later; the looks are bounded.
func TestSteeredJobBounds(t *testing.T) {
	r := newSteerRig(t, map[string]any{"repeat": 3})
	r.look(nil, "[SILENT]")
	r.wantNext("2026-10-23T09:00:00Z")
	r.look(map[string]any{"done": true, "why": "over"}, "!err") // a failed run closes nothing
	r.wantNext("2026-10-24T09:00:00Z")
	in := r.look(map[string]any{"at": "2026-11-20 10:00", "check": "x"}, "[SILENT]")
	if !r.bad || !strings.Contains(in, "its last look") {
		t.Fatalf("the last look planned another: %v\n%s", r.last, in)
	}
	if j := r.job(r.id); j.Str("state") != "completed" || !strings.Contains(j.Str("goal_closed"), "after its 3 looks") {
		t.Fatalf("not closed: %v", j.raw)
	}
	if got := r.sink.texts(); !strings.Contains(got[len(got)-1], "after its 3 looks") {
		t.Fatalf("the close was silent: %q", got)
	}
}

func TestNextLookRefusals(t *testing.T) {
	r := newSteerRig(t, map[string]any{"until": "2026-12-01 09:00"})
	reg := tools.NewRegistry(r.s.NextLookToolDef())
	call := func(ctx context.Context, args map[string]any) (string, bool) {
		b, _ := json.Marshal(args)
		return reg.Call(ctx, &tools.Env{Session: "s"}, NextLookTool, string(b))
	}
	ok := map[string]any{"at": "2026-11-20 10:00", "check": "x"}
	for name, c := range map[string]struct {
		ctx  context.Context
		args map[string]any
	}{
		"a conversation":  {context.Background(), ok},
		"a marked run":    {messaging.WithUntrusted(runCtx(r.id), "read a web page"), ok},
		"after its end":   {runCtx(r.id), map[string]any{"at": "2026-12-05 10:00", "check": "x"}},
		"too soon":        {runCtx(r.id), map[string]any{"at": "2026-10-21 09:20", "check": "x"}},
		"no check":        {runCtx(r.id), map[string]any{"at": "2026-11-20 10:00"}},
		"done and at":     {runCtx(r.id), map[string]any{"at": "2026-11-20 10:00", "done": true, "why": "x"}},
		"done, no why":    {runCtx(r.id), map[string]any{"done": true}},
		"long notes":      {runCtx(r.id), map[string]any{"at": "2026-11-20 10:00", "check": "x", "notes": strings.Repeat("n", maxNotes+1)}},
		"nothing decided": {runCtx(r.id), map[string]any{}},
	} {
		if out, failed := call(c.ctx, c.args); !failed {
			t.Errorf("%s: %s", name, out)
		}
	}
	if out, failed := call(runCtx(r.id), ok); failed {
		t.Fatalf("a good one: %s", out)
	}
	if !slices.Contains(r.s.toolsFor(r.job(r.id)), NextLookTool) || slices.Contains(ExpandToolsets(nil, r.s.o.Tools()), NextLookTool) {
		t.Fatal("offered to the wrong runs")
	}
}

// What a conversation changes while a look runs is kept: its date, its notes beside the look's.
func TestSteeredJobChangedWhileItRuns(t *testing.T) {
	r := newSteerRig(t, nil)
	r.turns.onTurn = func() {
		if out := r.cron(map[string]any{"action": "update", "job_id": r.id, "schedule": "once at 2026-10-25 09:00", "notes": "Presale moved up."}); out["failed"] == true {
			t.Errorf("update: %v", out)
		}
	}
	r.look(map[string]any{"at": "2026-11-20 10:00", "check": "x", "notes": "Nothing new."}, "[SILENT]")
	r.wantNext("2026-10-25T09:00:00Z")
	if n := r.job(r.id).Str("goal_notes"); !strings.Contains(n, "Nothing new.") || !strings.Contains(n, "Presale moved up.") {
		t.Fatalf("notes: %q", n)
	}
}

// A look a crash cut short counts and is followed by another soon, told so, and someone hears of the end.
func TestSteeredJobInterrupted(t *testing.T) {
	r := newSteerRig(t, map[string]any{"repeat": 2})
	crash := func() {
		_ = r.s.mutate(func(f *File) (bool, error) {
			f.Find(r.id).Set("running", true)
			f.Find(r.id).Set("next_run_at", nil)
			return true, nil
		})
		if err := r.s.Boot(); err != nil {
			t.Fatal(err)
		}
	}
	crash()
	r.wantNext("2026-10-21T09:15:00Z")
	if !strings.Contains(r.s.steerHint(r.job(r.id)), "may have reported") {
		t.Fatal("the next look is not told")
	}
	crash() // its last: one more, once
	crash()
	if j := r.job(r.id); j.Str("state") != "completed" {
		t.Fatalf("its looks are used: %s", r.state(r.id))
	}
	if k, _ := healthState(r.job(r.id)); k == "" {
		t.Fatal("nobody is told")
	}
}

// An existing one-time job takes a goal and keeps its date; what does not fit is refused.
func TestSteerFromAndToOneTime(t *testing.T) {
	r := newSteerRig(t, nil)
	plain := r.cron(map[string]any{"action": "create", "prompt": "Check the sale.", "schedule": "once at 2026-11-01 09:00"})
	id := plain["job"].(map[string]any)["job_id"].(string)
	if out := r.cron(map[string]any{"action": "update", "job_id": id, "goal": "Know when it sells."}); out["failed"] == true {
		t.Fatalf("goal: %v", out)
	}
	if j := r.job(id); !steered(j) || j.Str("prompt") != "Check the sale." || fmt.Sprint(j.Repeat()) != fmt.Sprint(DefaultLooks, 0) {
		t.Fatalf("converted: %v", j.raw)
	}
	for name, args := range map[string]map[string]any{
		"recurring":  {"schedule": "every 2h"},
		"too many":   {"repeat": MaxLooks + 1},
		"until past": {"until": "2026-10-30 09:00"},
		"no agent":   {"no_agent": true, "script": "collect.sh"},
	} {
		args["action"], args["job_id"] = "update", id
		if out := r.cron(args); out["failed"] != true {
			t.Errorf("%s: %v", name, out)
		}
	}
	if out := r.cron(map[string]any{"action": "update", "job_id": id, "goal": ""}); out["failed"] == true {
		t.Fatalf("back: %v", out)
	}
	if times, done := r.job(id).Repeat(); steered(r.job(id)) || times != 1 || done != 0 || !r.job(id).Enabled() {
		t.Fatalf("back to one-time: %v", r.job(id).raw)
	}
}

// Jobs with a goal have their own limit, beside the agent's other jobs'.
func TestSteeredJobsHaveTheirOwnLimit(t *testing.T) {
	r := newSteerRig(t, nil)
	make := func(goal string) (string, bool) {
		args := map[string]any{"action": "create", "prompt": "x", "schedule": "once at 2026-11-01 09:00"}
		if goal != "" {
			args["goal"] = goal
		}
		out := r.cron(args)
		if out["failed"] == true {
			return "", false
		}
		return out["job"].(map[string]any)["job_id"].(string), true
	}
	var plain string
	for range MaxAgentJobs {
		id, ok := make("")
		if !ok {
			t.Fatal("a plain job refused under the limit")
		}
		plain = id
	}
	if _, ok := make(""); ok {
		t.Fatal("over the plain limit")
	}
	for range MaxGoalJobs - 1 { // the rig has one
		if _, ok := make("g"); !ok {
			t.Fatal("a goal refused under the limit")
		}
	}
	if _, ok := make("g"); ok {
		t.Fatal("over the goal limit")
	}
	if out := r.cron(map[string]any{"action": "update", "job_id": plain, "goal": "g"}); out["failed"] != true || steered(r.job(plain)) {
		t.Fatalf("an update went past the limit: %v", out)
	}
}

// during runs change on the job while its next look runs.
func (r *steerRig) during(args map[string]any) {
	args["action"], args["job_id"] = "update", r.id
	r.turns.onTurn = func() {
		if out := r.cron(args); out["failed"] == true {
			r.t.Errorf("update: %v", out)
		}
	}
}

// Limits, a goal or notes a conversation changes during a look hold: it closes nothing.
func TestSteeredLimitsAndGoalChangedWhileItRuns(t *testing.T) {
	for name, c := range map[string]struct{ job, change, look map[string]any }{
		"repeat": {map[string]any{"repeat": 1}, map[string]any{"repeat": 6}, map[string]any{"at": "2026-11-20 10:00", "check": "x"}},
		"until":  {map[string]any{"until": "2026-10-22 09:30"}, map[string]any{"until": "2026-12-20 09:00"}, map[string]any{"at": "2026-11-20 10:00", "check": "x"}},
		"goal":   {nil, map[string]any{"goal": "Another matter."}, map[string]any{"done": true, "why": "old goal met"}},
		"notes":  {nil, map[string]any{"notes": "News."}, map[string]any{"done": true, "why": "old news"}},
	} {
		r := newSteerRig(t, c.job)
		r.during(c.change)
		r.look(c.look, "[SILENT]")
		if j := r.job(r.id); r.bad || !j.Enabled() || j.Str("next_run_at") == "" || len(r.sink.texts()) != 0 {
			t.Errorf("%s: closed: %v %q %v", name, r.last, r.sink.texts(), j.Str("goal_closed"))
		}
	}
}

// A cut last look gets one more; a second cut closes the job, which is not pruned at once.
func TestSteeredCutLooks(t *testing.T) {
	r := newSteerRig(t, map[string]any{"repeat": 2})
	r.look(map[string]any{"at": "2027-01-10 09:00", "check": "x"}, "[SILENT]")
	crash := func(next any) {
		next2, _ := parseStamp(r.job(r.id).Str("next_run_at"))
		if d := next2.Sub(r.s.o.Now()); d > 0 {
			r.advance(d)
		}
		_ = r.s.mutate(func(f *File) (bool, error) {
			f.Find(r.id).Set("running", true)
			f.Find(r.id).Set("next_run_at", next)
			if at, ok := next.(string); ok { // as cronjob_manage update leaves it
				moved, _ := time.Parse(time.RFC3339, at)
				f.Find(r.id).Set("schedule", OnceAt(moved))
			}
			return true, nil
		})
		if err := r.s.Boot(); err != nil {
			t.Fatal(err)
		}
	}
	crash(nil)
	r.wantNext("2027-01-10T09:15:00Z")
	if in := r.s.steerHint(r.job(r.id)); !strings.Contains(in, "its last look") {
		t.Fatalf("not told it is the last: %s", in)
	}
	crash(nil)
	_ = r.s.Boot()
	if j := r.job(r.id); j.Str("state") != "completed" { // still listed after another boot
		t.Fatal("not closed")
	}
	// a date a conversation set while the look ran outlives the cut
	r = newSteerRig(t, nil)
	crash("2026-11-05T09:00:00Z")
	if got := r.job(r.id).Str("next_run_at"); got != "2026-11-05T09:00:00Z" {
		t.Fatalf("the conversation's date is gone: %s", got)
	}
}

// A failed last look tells the reader the job closed even when failures go elsewhere, and a
// failed look close to the end date is followed by one at that date.
func TestSteeredFailedLooks(t *testing.T) {
	r := newSteerRig(t, map[string]any{"repeat": 1, "failure_deliver": "local"})
	r.look(nil, "!err")
	if got := r.sink.texts(); len(got) != 1 || !strings.Contains(got[0], "its last look failed") || strings.Contains(got[0], "⚠") {
		t.Fatalf("delivered: %q", got)
	}
	if j := r.job(r.id); j.Str("last_status") != wire.StatusError || j.Str("state") != "completed" {
		t.Fatalf("recorded: %s", r.state(r.id))
	}
	r = newSteerRig(t, map[string]any{"until": "2026-10-23 08:00"})
	r.look(nil, "!err")
	r.wantNext("2026-10-23T08:00:00Z")
}

// A job closed by its run stays closed when its reports are waiting for a person.
func TestSteeredCloseBeatsHeldPause(t *testing.T) {
	r := newSteerRig(t, nil)
	j, ran := r.job(r.id), r.job(r.id)
	r.s.applyLook(j, ran, r.job(r.id), look{done: true, why: "over"}, true, r.s.o.Now())
	if j.Str("state") != "completed" || !finishedOnce(j) {
		t.Fatalf("closed: %v", j.raw)
	}
}

// An ordinary one-time job given a goal while it runs is not run again at once.
func TestGoalGivenWhileAnOrdinaryJobRuns(t *testing.T) {
	r := newSteerRig(t, nil)
	out := r.cron(map[string]any{"action": "update", "job_id": r.id, "goal": ""})
	if out["failed"] == true {
		t.Fatal(out)
	}
	r.during(map[string]any{"goal": "Know when it sells."})
	r.look(nil, "On sale?")
	r.turns.onTurn = nil
	r.wantNext("2026-10-23T09:00:00Z")
	r.tick()
	if n := len(r.turns.taken()); n != 0 {
		t.Fatalf("ran again: %d", n)
	}
}

// An ordinary recurring job is still not made one-time after it ran; a goal removed for a
// recurring schedule starts its runs afresh.
func TestSteerLeavesRecurringJobsAlone(t *testing.T) {
	r := newSteerRig(t, nil)
	out := r.cron(map[string]any{"action": "create", "prompt": "x", "schedule": "every 1h", "deliver": "local"})
	id := out["job"].(map[string]any)["job_id"].(string)
	_ = r.s.mutate(func(f *File) (bool, error) { f.Find(id).SetCompleted(2); return true, nil })
	if out := r.cron(map[string]any{"action": "update", "job_id": id, "schedule": "once at 2026-11-01 09:00"}); out["failed"] != true || !r.job(id).Enabled() {
		t.Fatalf("made one-time: %v", out)
	}
	r.cron(map[string]any{"action": "pause", "job_id": id})
	for range 3 {
		r.look(nil, "[SILENT]")
	}
	if out := r.cron(map[string]any{"action": "update", "job_id": r.id, "goal": "", "schedule": "every 2h", "repeat": 3}); out["failed"] == true {
		t.Fatal(out)
	}
	if times, done := r.job(r.id).Repeat(); times != 3 || done != 0 || !r.job(r.id).Enabled() {
		t.Fatalf("a dead job: %d of %d", done, times)
	}
}

// A last look told to close does not when a conversation gave it room meanwhile, and what it
// concluded reaches the next one; an end date moved closer is the next look, not a close.
func TestSteeredRoomGivenOrTakenWhileItRuns(t *testing.T) {
	r := newSteerRig(t, map[string]any{"repeat": 1})
	r.during(map[string]any{"repeat": 6})
	r.look(map[string]any{"done": true, "why": "Still not on sale."}, "[SILENT]")
	r.wantNext("2026-10-22T10:00:00Z")
	if c := r.job(r.id).Str("next_check"); !strings.Contains(c, "Still not on sale.") {
		t.Fatalf("its reason is lost: %q", c)
	}
	for name, change := range map[string]map[string]any{
		"until":           {"until": "2026-11-10 09:00"},
		"until and notes": {"until": "2026-11-10 09:00", "notes": "News."},
	} {
		r := newSteerRig(t, nil)
		r.during(change)
		r.then, r.turns.onTurn = r.turns.onTurn, nil // once it picked a date
		r.look(map[string]any{"at": "2026-11-20 10:00", "check": "x"}, "[SILENT]")
		if got := r.job(r.id).Str("next_run_at"); got != "2026-11-10T09:00:00Z" {
			t.Errorf("%s: %q, %q", name, got, r.job(r.id).Str("goal_closed"))
		}
	}
	// a run asked for early that decides nothing keeps the planned date, whatever changed
	r = newSteerRig(t, nil)
	r.look(map[string]any{"at": "2026-11-20 10:00", "check": "x"}, "[SILENT]")
	r.cron(map[string]any{"action": "run", "job_id": r.id})
	r.during(map[string]any{"notes": "News."})
	r.look(nil, "[SILENT]")
	r.wantNext("2026-11-20T10:00:00Z")
}

// Each lane hears its part when a last look fails; a job past 24 looks (a cut one) still updates.
func TestSteeredFailureLaneAndExtraLook(t *testing.T) {
	r := newSteerRig(t, map[string]any{"repeat": 1, "failure_deliver": "slack:C0000000008"})
	r.look(nil, "!err")
	var got []string
	for _, d := range r.sink.got {
		got = append(got, d.Target.String()+" "+d.Text)
	}
	if len(got) != 2 || !strings.Contains(got[0], "C0000000009 ✓") || !strings.Contains(got[1], "C0000000008 ⚠") {
		t.Fatalf("delivered: %q", got)
	}
	r = newSteerRig(t, map[string]any{"repeat": MaxLooks})
	_ = r.s.mutate(func(f *File) (bool, error) {
		f.Find(r.id).SetCompleted(MaxLooks - 1)
		r.s.cutLook(f.Find(r.id), r.s.o.Now())
		return true, nil
	})
	if out := r.cron(map[string]any{"action": "update", "job_id": r.id, "notes": "News."}); out["failed"] == true {
		t.Fatalf("notes refused: %v", out)
	}
}
