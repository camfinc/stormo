package sched

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/tools"
)

func TestParseOnce(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	madrid, _ := time.LoadLocation("Europe/Madrid")
	sch, err := ParseOnce("once at 2027-03-13 09:00", now, madrid)
	if err != nil || sch.Kind != "once" || sch.RunAt != "2027-03-13T09:00:00+01:00" {
		t.Fatalf("absolute: %+v %v", sch, err)
	}
	if sch, err := ParseOnce("once tomorrow 9am", now, time.UTC); err != nil || sch.RunAt != "2026-12-13T09:00:00Z" {
		t.Fatalf("relative: %+v %v", sch, err)
	}
	for in, want := range map[string]string{
		"once at":                  "needs its time",
		"once at 2026-12-12 10:02": "less than",
		"once at 2028-06-01 09:00": "more than 400 days",
		"once at whenever":         "once:",
	} {
		if _, err := ParseOnce(in, now, time.UTC); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
	if !IsOnce("Once at monday 9am") || IsOnce("every 2h") {
		t.Fatal("IsOnce")
	}
	// a bare timestamp is still refused as a recurring schedule, and the refusal names the form
	if _, err := ParseSchedule("2027-03-13 09:00"); err == nil || !strings.Contains(err.Error(), "once at") {
		t.Fatalf("bare timestamp: %v", err)
	}
}

// onceTool is the cronjob_manage tool on r, called from a chat with no origin (deliver local).
func onceTool(t *testing.T, r *rig) func(args map[string]any) map[string]any {
	reg := tools.NewRegistry(r.s.Tool(nil))
	return func(args map[string]any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(args)
		out, failed := reg.Call(context.Background(), &tools.Env{Session: "api-x"}, CronJobTool, string(b))
		v := map[string]any{}
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			v["text"] = out
		}
		if failed {
			v["failed"] = true
		}
		return v
	}
}

// A one-time job runs once at its time, then completes; it is not rescheduled.
func TestOnceJobRunsOnceAndCompletes(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0)
	if err := r.s.Boot(); err != nil {
		t.Fatal(err)
	}
	call := onceTool(t, r)
	made := call(map[string]any{"action": "create", "schedule": "once at " + t0.Add(3*time.Hour).Format("2006-01-02 15:04"),
		"prompt": "Check whether the sale opened.", "deliver": "local"})
	job, _ := made["job"].(map[string]any)
	id, _ := job["job_id"].(string)
	if id == "" || job["next_run_at"] != t0.Add(3*time.Hour).Format(time.RFC3339) || job["repeat"] != "0 of 1 runs done" {
		t.Fatalf("create: %v", made)
	}
	if v := call(map[string]any{"action": "create", "schedule": "once at monday 9am", "prompt": "x", "repeat": 3, "deliver": "local"}); v["failed"] != true {
		t.Fatalf("repeat on a one-time job: %v", v)
	}
	r.turns.reply(id, "Sale is open.")
	r.tick()
	if len(r.turns.taken()) != 0 {
		t.Fatal("ran before its time")
	}
	r.advance(3 * time.Hour)
	r.tick()
	j := r.job(id)
	runs := r.turns.taken()
	if len(runs) != 1 || j.Str("state") != "completed" || j.Enabled() || j.Str("next_run_at") != "" {
		t.Fatalf("after its run: runs=%d state=%s next=%s", len(runs), j.Str("state"), j.Str("next_run_at"))
	}
	if strings.Contains(runs[0].input, "runs late") {
		t.Fatalf("on time, yet marked late: %s", runs[0].input)
	}
	r.advance(24 * time.Hour)
	r.tick()
	if len(r.turns.taken()) != 0 {
		t.Fatal("ran again")
	}
	// its time cannot be moved once it ran
	if v := call(map[string]any{"action": "update", "job_id": id, "schedule": "once at monday 9am"}); v["failed"] != true {
		t.Fatalf("re-timing a finished one-time job: %v", v)
	}
}

// Missed while the runtime was down: it runs at boot, told it is late; missed by more than
// OnceExpiry it completes as expired without running.
func TestOnceJobLateAndExpired(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	at := func(d time.Duration) string {
		return fmt.Sprintf(`{"kind":"once","run_at":%q,"display":"once"}`, t0.Add(d).Format(time.RFC3339))
	}
	once := func(id, sch string) string {
		return `{"id":"` + id + `","name":"` + id + `","prompt":"Remind.","schedule":` + sch +
			`,"enabled":true,"state":"scheduled","next_run_at":null,"deliver":"local","created_at":"2026-10-01T00:00:00Z","repeat":{"times":1,"completed":0}}`
	}
	r := bareRig(t, t0, once("late", at(-2*time.Hour)), once("stale", at(-8*24*time.Hour)))
	if err := r.s.Boot(); err != nil {
		t.Fatal(err)
	}
	if j := r.job("stale"); j.Str("state") != "completed" || j.Str("last_status") != "expired" || j.Enabled() {
		t.Fatalf("stale: state=%s status=%s", j.Str("state"), j.Str("last_status"))
	}
	r.turns.reply("late", "Reminder.")
	r.tick()
	calls := r.turns.taken()
	if len(calls) != 1 || jobOf(calls[0].session) != "late" || !strings.Contains(calls[0].input, "runs late") {
		t.Fatalf("late run: %+v", calls)
	}
	if r.job("late").Str("state") != "completed" {
		t.Fatal("late job not completed")
	}
}

// A finished one-time job holds no slot of MaxAgentJobs, and create prunes it after OnceKeep.
func TestOnceJobsCapacityAndPrune(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	jobs := []string{}
	for i := 0; i < MaxAgentJobs; i++ {
		jobs = append(jobs, fmt.Sprintf(`{"id":"done%02d","name":"d","prompt":"x","schedule":{"kind":"once","run_at":"2026-09-01T09:00:00Z"},`+
			`"enabled":false,"state":"completed","last_run_at":"2026-09-01T09:00:00Z","deliver":"local","created_at":"2026-08-01T00:00:00Z","repeat":{"times":1,"completed":1}}`, i))
	}
	jobs = append(jobs, `{"id":"recent","name":"r","prompt":"x","schedule":{"kind":"once","run_at":"2026-10-20T09:00:00Z"},`+
		`"enabled":false,"state":"completed","last_run_at":"2026-10-20T09:00:00Z","deliver":"local","created_at":"2026-10-01T00:00:00Z","repeat":{"times":1,"completed":1}}`)
	r := bareRig(t, t0, jobs...)
	call := onceTool(t, r)
	if v := call(map[string]any{"action": "create", "schedule": "every 2h", "prompt": "Check.", "deliver": "local"}); v["failed"] == true {
		t.Fatalf("finished one-time jobs held slots: %v", v)
	}
	f, err := ReadFile(r.s.path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Find("done00") != nil || f.Find("recent") == nil || len(f.Jobs) != 2 {
		t.Fatalf("prune kept %d jobs", len(f.Jobs))
	}
}

// A one-time job made recurring is no longer limited to one run.
func TestOnceMadeRecurring(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0)
	call := onceTool(t, r)
	made := call(map[string]any{"action": "create", "schedule": "once at tomorrow 9am", "prompt": "x", "deliver": "local"})
	id := made["job"].(map[string]any)["job_id"].(string)
	call(map[string]any{"action": "update", "job_id": id, "schedule": "every 2h"})
	if times, _ := r.job(id).Repeat(); times != 0 {
		t.Fatalf("repeat times %d after becoming recurring", times)
	}
}

// A completed one-time job stays done when a merge gives it the repo's enabled and state back
// (its run is kept), and resume refuses it; one the runtime stopped during its run is not run
// again; a repo that moves its time moves a stored next run.
func TestOnceLifecycleAcrossRestarts(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	at := t0.Add(-2 * time.Hour).Format(time.RFC3339)
	r := bareRig(t, t0,
		`{"id":"merged","name":"m","prompt":"x","schedule":{"kind":"once","run_at":"`+at+`"},"enabled":true,"state":"scheduled","deliver":"local","repeat":{"times":1,"completed":1}}`,
		`{"id":"cut","name":"c","prompt":"x","schedule":{"kind":"once","run_at":"`+at+`"},"enabled":true,"state":"scheduled","running":true,"deliver":"local","repeat":{"times":1,"completed":0}}`,
		`{"id":"moved","name":"v","prompt":"x","schedule":{"kind":"once","run_at":"`+t0.Add(48*time.Hour).Format(time.RFC3339)+`"},"enabled":true,"state":"scheduled","next_run_at":"`+t0.Add(24*time.Hour).Format(time.RFC3339)+`","deliver":"local","repeat":{"times":1,"completed":0}}`)
	if err := r.s.Boot(); err != nil {
		t.Fatal(err)
	}
	r.turns.reply("merged", "again?")
	r.turns.reply("cut", "again?")
	r.tick()
	if runs := r.turns.taken(); len(runs) != 0 {
		t.Fatalf("a finished one-time job ran again: %+v", runs)
	}
	if j := r.job("cut"); j.Str("state") != "completed" || !strings.Contains(j.Str("last_error"), "not run again") {
		t.Fatalf("cut: %s", j.raw)
	}
	if got := r.job("moved").Str("next_run_at"); got != t0.Add(48*time.Hour).Format(time.RFC3339) {
		t.Fatalf("moved: next %s", got)
	}
	if v := onceTool(t, r)(map[string]any{"action": "resume", "job_id": "merged"}); v["failed"] != true {
		t.Fatalf("resumed a finished one-time job: %v", v)
	}
}

// A stored next run that passed while down follows a repo that moved at into the future, and a
// recheck whose removal was recorded (tombstone, old string form included) is dropped at boot.
func TestOnceReanchorPastAndTombstonedAtBoot(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	future := t0.Add(72 * time.Hour).Format(time.RFC3339)
	r := bareRig(t, t0,
		`{"id":"moved","name":"v","prompt":"x","schedule":{"kind":"once","run_at":"`+future+`"},"enabled":true,"state":"scheduled","next_run_at":"`+t0.Add(-time.Hour).Format(time.RFC3339)+`","deliver":"local","repeat":{"times":1,"completed":0}}`,
		`{"id":"gone","name":"g","prompt":"x","schedule":{"kind":"once","run_at":"`+future+`"},"enabled":true,"state":"scheduled","deliver":"local","created_at":"2026-10-20T09:00:00Z","made_by":"job:review","recheck_key":"review|sale|2026-10-24","repeat":{"times":1,"completed":0}}`)
	if err := os.MkdirAll(r.s.state, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.s.tombstonePath(), []byte(`{"v":1,"removed":{"review|sale|2026-10-24":"2026-10-20T10:00:00Z"}}`), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Boot(); err != nil {
		t.Fatal(err)
	}
	if got := r.job("moved").Str("next_run_at"); got != future {
		t.Fatalf("moved: next %s, want %s", got, future)
	}
	f, err := ReadFile(r.s.path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Find("gone") != nil {
		t.Fatal("a tombstoned recheck survived boot")
	}
}

// Run now on a one-time job not yet due runs it now (its later time does not pull it back), and
// one that ended interrupted or expired is told to its conversation (no silent loss).
func TestOnceRunNowAndToldWhenLost(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	dm := `{"platform":"slack","chat_id":"D0000000001","thread_id":null}`
	r := bareRig(t, t0,
		`{"id":"later","name":"Later","prompt":"x","schedule":{"kind":"once","run_at":"`+t0.Add(72*time.Hour).Format(time.RFC3339)+`"},"enabled":true,"state":"scheduled","created_at":"2026-10-01T00:00:00Z","deliver":"local","repeat":{"times":1,"completed":0}}`,
		`{"id":"lost","name":"Trip reminder","prompt":"x","schedule":{"kind":"once","run_at":"`+t0.Add(-time.Hour).Format(time.RFC3339)+`"},"enabled":true,"state":"scheduled","running":true,"created_at":"2026-10-01T00:00:00Z","origin":`+dm+`,"deliver":"origin","repeat":{"times":1,"completed":0}}`)
	if err := r.s.Boot(); err != nil {
		t.Fatal(err)
	}
	if v := onceTool(t, r)(map[string]any{"action": "run", "job_id": "later"}); v["failed"] == true {
		t.Fatalf("run: %v", v)
	}
	r.turns.reply("later", "done early")
	r.tick()
	if runs := r.turns.taken(); len(runs) != 1 || jobOf(runs[0].session) != "later" {
		t.Fatalf("run now did not run: %+v", runs)
	}
	lines := r.s.HealthNotes(json.RawMessage(dm), false)
	if len(lines) != 1 || !strings.Contains(lines[0], "'Trip reminder'") || !strings.Contains(lines[0], "did not run as planned") {
		t.Fatalf("lost one-time job not told: %v", lines)
	}
	if again := r.s.HealthNotes(json.RawMessage(dm), false); len(again) != 0 {
		t.Fatalf("told twice: %v", again)
	}
}
