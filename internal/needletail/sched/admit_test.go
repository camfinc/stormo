package sched

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/approvals"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// admitSink is a deliverer that admits a marked report to the home channel only, as a gateway
// does under approvals.marked internal.
type admitSink struct {
	*sink
	marks *[]string
}

func (a admitSink) Deliver(ctx context.Context, d Delivery) error {
	*a.marks = append(*a.marks, messaging.UntrustedWhy(ctx))
	return a.sink.Deliver(ctx, d)
}

func (a admitSink) Admits(_ context.Context, d Delivery) bool {
	return d.Target.Platform == "slack" && d.Target.Channel == "C0HOME0001"
}

func markedCtx(t *testing.T) context.Context {
	t.Helper()
	ctx := messaging.WithQuarantine(context.Background(), nil)
	if err := messaging.MarkUntrusted(ctx, "marked data"); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// Under approvals.marked internal a marked run's report goes where the deliverer admits every
// target (docs/needletail.md §7, "Marked runs inside"); one target outside holds the whole report.
func TestMarkedReportAdmittedGoes(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0, jobJSON("job", `{"kind":"interval","minutes":60}`, `null`))
	var marks []string
	r.s.o.Deliver = admitSink{r.sink, &marks}
	var asked int
	r.s.SetApprovals(func(context.Context, approvals.Delivery, string) (string, error) { asked++; return "ap_test", nil })
	ctx := markedCtx(t)

	j := r.job("job")
	j.Set("deliver", "slack:C0HOME0001")
	if errText, held := r.s.deliver(ctx, j, outcome{status: wire.StatusOK, text: "report"}); errText != "" || held != "" {
		t.Fatal(errText, held)
	}
	if got := r.sink.taken(); len(got) != 1 || got[0].Text != "report" || asked != 0 {
		t.Fatal("admitted report not delivered", got, asked)
	}
	// the gateway is asked again with the report still marked, whatever context the attempt has
	if len(marks) != 1 || marks[0] == "" {
		t.Fatal("an admitted attempt reached the gateway unmarked", marks)
	}

	j = r.job("job")
	j.Set("deliver", "slack:C0HOME0001,slack:C0ELSEWHERE")
	if _, held := r.s.deliver(ctx, j, outcome{status: wire.StatusOK, text: "report"}); !strings.Contains(held, "ap_test") || asked != 1 {
		t.Fatal("a report with a target outside was not held", held, asked)
	}
	if got := r.sink.taken(); len(got) != 0 {
		t.Fatal("held report delivered", got)
	}

	// a deliverer that cannot tell (no Admitter) holds, as before
	r.s.o.Deliver = r.sink
	j = r.job("job")
	j.Set("deliver", "slack:C0HOME0001")
	if _, held := r.s.deliver(ctx, j, outcome{status: wire.StatusOK, text: "report"}); held == "" {
		t.Fatal("not held without an Admitter")
	}
}

// Reports held for a person heldPauseAt times in a row pause a job the agent made; a run with
// nothing to report keeps the count, resuming starts it again, a report that goes resets it; a
// repo job (agent.yaml's state) never pauses so.
func TestHeldReportsPauseJob(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	own := `"deliver":"local","created_at":"2026-10-01T00:00:00Z"`
	r := bareRig(t, t0, strings.Replace(jobJSON("job", `{"kind":"interval","minutes":60}`, `null`), `"deliver":"local"`, own, 1),
		jobJSON("repo", `{"kind":"interval","minutes":60}`, `null`))
	r.s.SetApprovals(func(context.Context, approvals.Delivery, string) (string, error) { return "ap_test", nil })
	if err := r.s.mutate(func(f *File) (bool, error) {
		f.Find("job").Set("deliver", "slack:C0ELSEWHERE")
		f.Find("repo").Set("deliver", "slack:C0ELSEWHERE")
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx := markedCtx(t)
	for i := 1; i < heldPauseAt; i++ {
		r.s.finish(ctx, r.job("job"), outcome{status: wire.StatusOK, text: "report"})
		r.s.finish(ctx, r.job("job"), outcome{status: wire.StatusNoChange})
		if j := r.job("job"); !j.Enabled() || j.Int("held_streak") != i {
			t.Fatalf("run %d: enabled %v streak %d", i, j.Enabled(), j.Int("held_streak"))
		}
	}
	for i := 0; i < heldPauseAt+1; i++ {
		r.s.finish(ctx, r.job("repo"), outcome{status: wire.StatusOK, text: "report"})
	}
	if j := r.job("repo"); !j.Enabled() {
		t.Fatal("a repo job paused on held reports")
	}
	r.s.finish(ctx, r.job("job"), outcome{status: wire.StatusOK, text: "report"})
	j := r.job("job")
	if j.Enabled() || j.Str("state") != "paused" || !strings.Contains(j.Str("paused_reason"), "waited for a person's approval") {
		t.Fatal("not paused after held reports", j.Enabled(), j.Str("state"), j.Str("paused_reason"))
	}
	if _, err := r.s.manage(cronArgs{Action: "resume", JobID: "job"}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if j := r.job("job"); !j.Enabled() || j.Int("held_streak") != 0 {
		t.Fatal("resume kept the streak", j.Enabled(), j.Int("held_streak"))
	}
	r.s.finish(context.Background(), r.job("job"), outcome{status: wire.StatusOK, text: "report"})
	if j := r.job("job"); j.Int("held_streak") != 0 || !j.Enabled() {
		t.Fatal("a trusted run's report changed the streak", j.Int("held_streak"))
	}
}

// flakySink fails its first delivery (transient), then takes them, recording each attempt's mark.
type flakySink struct {
	*sink
	marks *[]string
	fails *int
}

func (a flakySink) Admits(_ context.Context, d Delivery) bool {
	return d.Target.Channel == "C0HOME0001"
}

func (a flakySink) Deliver(ctx context.Context, d Delivery) error {
	*a.marks = append(*a.marks, messaging.UntrustedWhy(ctx))
	if *a.fails > 0 {
		*a.fails--
		return errors.New("slack: temporary failure")
	}
	return a.sink.Deliver(ctx, d)
}

// An admitted report that failed is retried by recovery in the scheduler's clean context (as after
// a restart): the gateway must still see it marked, so it decides again.
func TestAdmittedRetryStaysMarked(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0, jobJSON("job", `{"kind":"interval","minutes":60}`, `null`))
	var marks []string
	fails := 1
	r.s.o.Deliver = flakySink{r.sink, &marks, &fails}
	j := r.job("job")
	j.Set("deliver", "slack:C0HOME0001")
	if errText, held := r.s.deliver(markedCtx(t), j, outcome{status: wire.StatusOK, text: "report"}); errText == "" || held != "" {
		t.Fatal("the first attempt should fail, not hold", errText, held)
	}
	r.advance(time.Hour)
	r.s.recoverDeliveries()
	if got := r.sink.taken(); len(got) != 1 || got[0].Text != "report" {
		t.Fatal("the admitted report was not retried", got)
	}
	if len(marks) != 2 || marks[0] == "" || marks[1] == "" {
		t.Fatal("a retry reached the gateway unmarked", marks)
	}
}
