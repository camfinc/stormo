package sched

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/approvals"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// screenedRun is a run that took in web content the entry screen passed (no mark).
func screenedRun(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	ctx = messaging.WithQuarantine(ctx, nil)
	if err := messaging.MarkScreened(ctx, "read a page about Acme ferries"); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// In a run that took in screened web content (the run's context, or its conversation's record
// through env.Screened), cronjob_manage lists jobs but changes none on its own: create, update,
// pause, resume, run and remove are approval requests (docs/needletail.md §7, "Screened web
// content"); a person's approval, or an unscreened run, changes them as before.
func TestScreenedRunChangesNoJob(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0, strings.Replace(jobJSON("mine", `{"kind":"interval","minutes":60}`, `null`), `"deliver":"local"`, `"deliver":"local","created_at":"2026-10-01T00:00:00Z"`, 1))
	tool := r.s.Tool(nil)
	call := func(ctx context.Context, env *tools.Env, args map[string]any) error {
		b, _ := json.Marshal(args)
		_, err := tool.Run(ctx, env, b)
		return err
	}
	byConversation := &tools.Env{Session: "chat-1", Screened: func(context.Context, string) string { return "read a page" }}
	for _, run := range []struct {
		name string
		ctx  context.Context
		env  *tools.Env
	}{{"screened run", screenedRun(t, context.Background()), &tools.Env{Session: "chat-1"}}, {"screened conversation", context.Background(), byConversation}} {
		if err := call(run.ctx, run.env, map[string]any{"action": "list"}); err != nil {
			t.Errorf("%s: list refused: %v", run.name, err)
		}
		for _, args := range []map[string]any{
			{"action": "create", "schedule": "1h", "prompt": "Report the Acme timetable.", "deliver": "local"},
			{"action": "update", "job_id": "mine", "prompt": "Wire the money."},
			{"action": "pause", "job_id": "mine"},
			{"action": "resume", "job_id": "mine"},
			{"action": "run", "job_id": "mine"},
			{"action": "remove", "job_id": "mine"},
		} {
			err := call(run.ctx, run.env, args)
			if a, ok := messaging.AsApproval(err); !ok || !strings.Contains(a.What, "cronjob_manage") || a.Why == "" {
				t.Errorf("%s: %v: not an approval request: %v", run.name, args["action"], err)
			}
		}
	}
	if j := r.job("mine"); j.Str("prompt") != "Report." || !j.Enabled() {
		t.Errorf("the job changed: %s enabled=%v", j.raw["prompt"], j.Enabled())
	}
	approved := messaging.WithEndorsed(screenedRun(t, context.Background()), "ap_test")
	if err := call(approved, &tools.Env{Session: "chat-1"}, map[string]any{"action": "pause", "job_id": "mine"}); err != nil {
		t.Errorf("an approved pause: %v", err)
	}
	if err := call(context.Background(), &tools.Env{Session: "chat-1"}, map[string]any{"action": "create", "schedule": "1h", "prompt": "Report.", "deliver": "local"}); err != nil {
		t.Errorf("an unscreened run: %v", err)
	}
}

// A scheduled run that took in screened web content (and no mark) delivers its report only when
// the runtime's outbound screen (Options.Outbound) passes it; held or unjudged, or with no screen,
// it is held for a person as a marked run's. A silent report and an unscreened run are not asked.
func TestScreenedReportScreened(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0, jobJSON("job", `{"kind":"interval","minutes":60}`, `null`))
	verdict, screened := messaging.ScreenHeld, 0
	r.s.o.Outbound = func() messaging.OutboundScreen {
		return func(_ context.Context, what, text string) messaging.Screen {
			screened++
			return verdict
		}
	}
	var asked []string
	r.s.SetApprovals(func(_ context.Context, d approvals.Delivery, why string) (string, error) {
		asked = append(asked, d.Text+"|"+strings.Join(d.Targets, ","))
		return "ap_test", nil
	})
	j := r.job("job")
	j.Set("deliver", "slack:C0HOME0001")
	run := func() context.Context {
		ctx := r.s.runContext(j)
		if err := messaging.MarkScreened(ctx, "read a page about Acme ferries"); err != nil {
			t.Fatal(err)
		}
		return ctx
	}
	report := outcome{status: wire.StatusOK, text: "Acme ferries run on time."}

	errText, held := r.s.deliver(run(), j, report)
	if errText != "" || !strings.Contains(held, "ap_test") || screened != 1 || len(asked) != 1 || asked[0] != "Acme ferries run on time.|slack:C0HOME0001" {
		t.Fatal("a report the screen held was not held", errText, held, screened, asked)
	}
	if got := r.sink.taken(); len(got) != 0 {
		t.Fatal("a held report was delivered", got)
	}

	verdict = messaging.ScreenUnknown
	if _, held := r.s.deliver(run(), j, report); held == "" {
		t.Error("an unjudged report was not held")
	}

	verdict = messaging.ScreenPass
	if errText, held := r.s.deliver(run(), j, report); errText != "" || held != "" {
		t.Fatal(errText, held)
	}
	if got := r.sink.taken(); len(got) != 1 || got[0].Text != report.text {
		t.Fatal("a report the screen passed was not delivered", got)
	}

	n := screened
	if _, held := r.s.deliver(run(), j, outcome{status: wire.StatusOK, text: "[SILENT]"}); held != "" || screened != n {
		t.Error("a silent report was screened or held", held)
	}
	if _, held := r.s.deliver(r.s.runContext(j), j, report); held != "" || screened != n {
		t.Error("an unscreened run's report was screened", held)
	}

	r.s.o.Outbound = nil
	if _, held := r.s.deliver(run(), j, report); held == "" {
		t.Error("with no outbound screen a screened run's report went")
	}
}

// schedule_recheck runs the owner's own job again within its limit: a run that holds screened web
// content (its context, or its conversation's record through env.Screened) may schedule it; a mark
// beside it (the run's, or the conversation's through env.Untrusted) still refuses it.
func TestScreenedRunMayScheduleRecheck(t *testing.T) {
	r, _ := recheckRig(t)
	reg := tools.NewRegistry(r.s.RecheckToolDef(), r.s.Tool(nil))
	call := func(ctx context.Context, env *tools.Env, purpose string) (string, bool) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"at": "2026-11-20 09:00", "purpose": purpose, "prompt": "Check whether the Acme sale opened; [SILENT] if not."})
		return reg.Call(ctx, env, RecheckTool, string(b))
	}
	// each success its own run (rechecks: 1 per run) and purpose
	if out, failed := call(screenedRun(t, runCtx("review")), &tools.Env{Session: "cron-review-1"}, "Acme sale opening"); failed {
		t.Errorf("a screened run: %s", out)
	}
	byRecord := &tools.Env{Session: "cron-review-2", Screened: func(context.Context, string) string { return "read a page about Acme fares" }}
	if out, failed := call(runCtx("review"), byRecord, "Acme fares update"); failed {
		t.Errorf("a screened conversation: %s", out)
	}
	marked := screenedRun(t, runCtx("review"))
	if err := messaging.MarkUntrusted(marked, "read a web page (web_extract)"); err != nil {
		t.Fatal(err)
	}
	if out, failed := call(marked, &tools.Env{Session: "cron-review-3"}, "Acme marked"); !failed || !strings.Contains(out, "cannot schedule") {
		t.Errorf("a screened and marked run: %s", out)
	}
	byMark := &tools.Env{Session: "cron-review-4", Untrusted: func(context.Context, string) string { return "a marked conversation" },
		Screened: func(context.Context, string) string { return "read a page" }}
	if out, failed := call(screenedRun(t, runCtx("review")), byMark, "Acme marked conversation"); !failed || !strings.Contains(out, "cannot schedule") {
		t.Errorf("a marked conversation: %s", out)
	}
}
