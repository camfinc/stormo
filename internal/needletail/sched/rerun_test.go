package sched

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/llm"
	"github.com/camfinc/stormo/internal/needletail/messaging"
)

const daily9 = `{"kind":"cron","expr":"0 9 * * *","display":"0 9 * * *"}`

// slackJob is jobJSON delivering to the home channel, as a daily report does.
func slackJob(id, schedule, next string) string {
	return strings.Replace(jobJSON(id, schedule, next), `"deliver":"local"`, `"deliver":"slack"`, 1)
}

// records is the job's run records' contents, oldest first.
func (r *rig) records(id string) []string {
	r.t.Helper()
	dir := filepath.Join(r.home, "state", "needletail", "jobs", id)
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			r.t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

func (r *rig) delivered(id string) []string {
	var out []string
	for _, d := range r.sink.taken() {
		if d.JobID == id {
			out = append(out, d.Text)
		}
	}
	return out
}

// A run whose model could not be reached before any step (the host woke, the network came back
// later) stays due: nobody is told, nothing counts, and it runs again five minutes later, once;
// its schedule's next time is not moved by it.
func TestUnreachableRunRunsAgainOnce(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String) // 09:00
	r := bareRig(t, t0, slackJob("a", daily9, `"2026-10-21T09:00:00Z"`))
	r.turns.reply("a", "!offline", "Today's report.")
	r.tick()
	if got := r.started(); len(got) != 1 {
		t.Fatalf("turns %v", got)
	}
	if got := r.delivered("a"); len(got) != 0 {
		t.Fatalf("the first unreachable failure was reported: %v", got)
	}
	j := r.job("a")
	if j.Str("next_run_at") != "2026-10-21T09:05:00Z" || j.Str(rerunKey) != "2026-10-21T09:05:00Z" {
		t.Fatalf("not due again in 5 min: next %q rerun %q", j.Str("next_run_at"), j.Str(rerunKey))
	}
	if j.Str("last_status") != "" || j.Int("failure_streak") != 0 || j.Str("last_error") != "" || j.Bool("running") {
		t.Errorf("the held failure was recorded on the job: %s running=%v", r.state("a"), j.Bool("running"))
	}
	if rec := r.records("a"); len(rec) != 1 || !strings.Contains(rec[0], llm.UnreachableText) || !strings.Contains(rec[0], "runs again at") {
		t.Errorf("run record %q", rec)
	}
	r.advance(4 * time.Minute)
	r.tick()
	if got := r.started(); len(got) != 0 {
		t.Fatalf("ran before its re-run time: %v", got)
	}
	if j := r.job("a"); j.Str("next_run_at") != "2026-10-21T09:05:00Z" {
		t.Fatalf("the re-run's time was re-anchored to %q", j.Str("next_run_at"))
	}
	r.advance(time.Minute)
	r.tick()
	if got := r.delivered("a"); len(got) != 1 || got[0] != "Today's report." {
		t.Fatalf("the re-run's report: %v", got)
	}
	j = r.job("a")
	if r.state("a") != `ok streak=0 err=""` || j.Str(rerunKey) != "" || j.Str("next_run_at") != "2026-10-22T09:00:00Z" {
		t.Errorf("after the re-run: %s rerun %q next %q", r.state("a"), j.Str(rerunKey), j.Str("next_run_at"))
	}
}

// A re-run that fails the same way is reported, as any failure: one failure counted, its next
// run on its schedule, and that next occurrence gets its own re-run.
func TestUnreachableReRunFailsAndIsReported(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0, slackJob("a", daily9, `"2026-10-21T09:00:00Z"`))
	r.turns.reply("a", "!offline", "!offline", "!offline")
	r.tick()
	r.advance(5 * time.Minute)
	r.tick()
	if got := r.delivered("a"); len(got) != 1 || !strings.Contains(got[0], llm.UnreachableText) {
		t.Fatalf("the failed re-run's report: %v", got)
	}
	j := r.job("a")
	if r.state("a") != `error streak=1 err="`+llm.UnreachableText+`"` || j.Str(rerunKey) != "" || j.Str("next_run_at") != "2026-10-22T09:00:00Z" {
		t.Errorf("after the failed re-run: %s rerun %q next %q", r.state("a"), j.Str(rerunKey), j.Str("next_run_at"))
	}
	r.advance(24*time.Hour - 5*time.Minute)
	r.tick()
	if got := r.delivered("a"); len(got) != 0 || r.job("a").Str(rerunKey) != "2026-10-22T09:05:00Z" {
		t.Errorf("the next day's occurrence: reported %v, rerun %q", got, r.job("a").Str(rerunKey))
	}
}

// Only a run that did nothing runs again: a step that ran (a tool call) may have acted, and so
// may a pre-run script or an on_schedule handler; a failure that is not the network's is the
// job's own. Each is reported at once, as before.
func TestUnreachableNotRunAgain(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	for name, c := range map[string]struct {
		job, reply string
		prepare    func(r *rig)
	}{
		"a step ran": {job: slackJob("a", daily9, `"2026-10-21T09:00:00Z"`), reply: "!offline-after-step"},
		"a pre-run script ran": {job: strings.Replace(slackJob("a", daily9, `"2026-10-21T09:00:00Z"`), `"prompt":"Report."`, `"prompt":"Report.","script":"pre.sh"`, 1),
			reply: "!offline", prepare: func(r *rig) {
				if err := os.WriteFile(filepath.Join(r.home, "scripts", "pre.sh"), []byte("echo data\n"), 0o755); err != nil {
					r.t.Fatal(err)
				}
			}},
		"a handler ran": {job: slackJob("a", daily9, `"2026-10-21T09:00:00Z"`), reply: "!offline", prepare: func(r *rig) {
			r.s.o.OnSchedule = func(context.Context, string, string, map[string]any) messaging.Verdict {
				return messaging.Verdict{Action: "pass", Ran: 1, Passed: 1}
			}
		}},
		"not the network": {job: slackJob("a", daily9, `"2026-10-21T09:00:00Z"`), reply: "!err"},
	} {
		t.Run(name, func(t *testing.T) {
			r := bareRig(t, t0, c.job)
			if c.prepare != nil {
				c.prepare(r)
			}
			r.turns.reply("a", c.reply)
			r.tick()
			j := r.job("a")
			if got := r.delivered("a"); len(got) != 1 || j.Int("failure_streak") != 1 || j.Str(rerunKey) != "" || j.Str("next_run_at") != "2026-10-22T09:00:00Z" {
				t.Errorf("reported %v; %s rerun %q next %q", got, r.state("a"), j.Str(rerunKey), j.Str("next_run_at"))
			}
		})
	}
}

// A one-time job whose one run reached no model did nothing: it is not completed but runs again
// five minutes later (its time does not pull it back), then completes.
func TestUnreachableOnceRunsAgain(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	once := `{"id":"o","name":"o","prompt":"Remind the team.","schedule":{"kind":"once","run_at":"2026-10-21T09:00:00Z","display":"once"},` +
		`"enabled":true,"state":"scheduled","next_run_at":"2026-10-21T09:00:00Z","deliver":"slack","repeat":{"times":1,"completed":0},"created_at":"2026-10-20T09:00:00Z"}`
	r := bareRig(t, t0, once)
	r.turns.reply("o", "!offline", "Reminder: standup at 10.")
	r.tick()
	r.started()
	j := r.job("o")
	if _, done := j.Repeat(); done != 0 || !j.Enabled() || j.Str("state") != "scheduled" || j.Str("next_run_at") != "2026-10-21T09:05:00Z" {
		t.Fatalf("after the unreachable run: done %d enabled %v state %q next %q", done, j.Enabled(), j.Str("state"), j.Str("next_run_at"))
	}
	r.advance(2 * time.Minute)
	r.tick()
	if got := r.started(); len(got) != 0 || r.job("o").Str("next_run_at") != "2026-10-21T09:05:00Z" {
		t.Fatalf("its passed time pulled the re-run in: started %v next %q", got, r.job("o").Str("next_run_at"))
	}
	r.advance(3 * time.Minute)
	r.tick()
	j = r.job("o")
	if got := r.delivered("o"); len(got) != 1 || j.Str("state") != "completed" || j.Enabled() {
		t.Errorf("the re-run: reported %v state %q enabled %v", got, j.Str("state"), j.Enabled())
	}
}

// The re-run is kept in cron/jobs.json: a restart while it waits (Boot settles every job) keeps
// its time, and the run after the restart is still the one re-run.
func TestUnreachableReRunSurvivesARestart(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0, slackJob("a", daily9, `"2026-10-21T09:00:00Z"`))
	r.turns.reply("a", "!offline")
	r.tick()
	r2 := newRig(t, r.home, t0.Add(time.Minute))
	if err := r2.s.Boot(); err != nil {
		t.Fatal(err)
	}
	if j := r2.job("a"); j.Str("next_run_at") != "2026-10-21T09:05:00Z" {
		t.Fatalf("boot moved the re-run to %q", j.Str("next_run_at"))
	}
	r2.turns.reply("a", "!offline")
	r2.advance(4 * time.Minute)
	r2.tick()
	if got := r2.delivered("a"); len(got) != 1 || r2.job("a").Int("failure_streak") != 1 {
		t.Errorf("the re-run after a restart: reported %v, %s", got, r2.state("a"))
	}
}
