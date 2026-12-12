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
)

const reviewJob = `{"id":"review","name":"Weekly review","prompt":"Review.","skills":["acme-knowledge"],"schedule":{"kind":"interval","minutes":10080},` +
	`"enabled":true,"state":"scheduled","deliver":"slack:C0000000009","rechecks":1,"repeat":{"times":null,"completed":0}}`

// recheckRig is a scheduler with the weekly review (a repo job allowing one recheck), a repo job
// that allows none, and a job the agent made that claims rechecks.
func recheckRig(t *testing.T) (*rig, func(ctx context.Context, session string, args map[string]any) (map[string]any, bool)) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0, reviewJob,
		`{"id":"plain","name":"Plain","prompt":"x","schedule":{"kind":"interval","minutes":60},"enabled":true,"state":"scheduled","deliver":"local","repeat":{"times":null,"completed":0}}`,
		`{"id":"mine","name":"Mine","prompt":"x","schedule":{"kind":"interval","minutes":60},"enabled":true,"state":"scheduled","deliver":"local","created_at":"2026-10-01T00:00:00Z","rechecks":3,"repeat":{"times":null,"completed":0}}`)
	reg := tools.NewRegistry(r.s.RecheckToolDef(), r.s.Tool(nil))
	call := func(ctx context.Context, session string, args map[string]any) (map[string]any, bool) {
		t.Helper()
		b, _ := json.Marshal(args)
		out, failed := reg.Call(ctx, &tools.Env{Session: session}, RecheckTool, string(b))
		v := map[string]any{}
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			v["text"] = out
		}
		return v, failed
	}
	return r, call
}

func runCtx(job string) context.Context {
	return withRunJob(messaging.WithScheduled(context.Background()), job)
}

func TestRecheckOfferedOnlyToOptedInRepoJobs(t *testing.T) {
	r, _ := recheckRig(t)
	all := append(slices.Clone(allTools), RecheckTool)
	r.s.o.Tools = func() []string { return all }
	if got := r.s.toolsFor(r.job("review")); !slices.Contains(got, RecheckTool) {
		t.Fatalf("review: %v", got)
	}
	for _, id := range []string{"plain", "mine"} {
		if got := r.s.toolsFor(r.job(id)); slices.Contains(got, RecheckTool) {
			t.Errorf("%s offered %s", id, RecheckTool)
		}
	}
	// never in a conversation's default list
	reg := tools.NewRegistry(r.s.RecheckToolDef(), r.s.Tool(nil))
	for _, tl := range reg.Filter(nil) {
		if tl.Name == RecheckTool {
			t.Fatal("offered in a conversation")
		}
	}
	if len(reg.Filter([]string{RecheckTool})) != 1 {
		t.Fatal("not offered by name")
	}
	if !strings.Contains(r.s.recheckHint(r.job("review")), "up to 1 later recheck") || r.s.recheckHint(r.job("mine")) != "" {
		t.Fatal("hint")
	}
}

func TestRecheckMakesOneBoundedChild(t *testing.T) {
	r, call := recheckRig(t)
	args := map[string]any{"at": "2026-11-20 09:00", "purpose": "Bogota  sale opening", "prompt": "Check whether the sale opened; [SILENT] if not."}
	v, failed := call(runCtx("review"), "cron-review-1", args)
	if failed {
		t.Fatalf("made: %v", v)
	}
	id := v["job"].(map[string]any)["job_id"].(string)
	child := r.job(id)
	if child.Schedule().Kind != "once" || child.Str("made_by") != "job:review" || child.Str("deliver") != "slack:C0000000009" ||
		!slices.Equal(child.Skills(), []string{"acme-knowledge"}) || child.Int("rechecks") != 0 || !agentMade(child) {
		t.Fatalf("child: %s", child.raw)
	}
	// the same purpose (spacing and case aside) on the same day: the same recheck, from another run too
	again, failed := call(runCtx("review"), "cron-review-2", map[string]any{"at": "2026-11-20 18:00", "purpose": "bogota sale opening", "prompt": "x"})
	if failed || again["job"].(map[string]any)["job_id"] != id || !strings.Contains(again["note"].(string), "Already set") {
		t.Fatalf("again: %v", again)
	}
	// the run's own cap (rechecks: 1)
	if v, failed := call(runCtx("review"), "cron-review-1", map[string]any{"at": "2026-11-21 09:00", "purpose": "other", "prompt": "x"}); !failed {
		t.Fatalf("over the run's cap: %v", v)
	}
	// a job that does not allow it, and a conversation
	if v, failed := call(runCtx("plain"), "cron-plain-1", args); !failed {
		t.Fatalf("plain job: %v", v)
	}
	if v, failed := call(context.Background(), "slack-x", args); !failed {
		t.Fatalf("conversation: %v", v)
	}
	// a marked run schedules nothing
	marked := messaging.WithUntrusted(runCtx("review"), "read a web page")
	if v, failed := call(marked, "cron-review-3", map[string]any{"at": "2026-11-22 09:00", "purpose": "third", "prompt": "x"}); !failed || !strings.Contains(fmt.Sprint(v["error"]), "cannot schedule") {
		t.Fatalf("marked run: %v", v)
	}
}

func TestRecheckRemovalIsFinalAndDailyCap(t *testing.T) {
	r, call := recheckRig(t)
	v, _ := call(runCtx("review"), "run-a", map[string]any{"at": "2026-11-20 09:00", "purpose": "sale", "prompt": "x"})
	id := v["job"].(map[string]any)["job_id"].(string)
	cron := onceTool(t, r)
	if out := cron(map[string]any{"action": "remove", "job_id": id}); out["failed"] == true {
		t.Fatalf("remove: %v", out)
	}
	if v, failed := call(runCtx("review"), "run-b", map[string]any{"at": "2026-11-20 09:00", "purpose": "sale", "prompt": "x"}); !failed || !strings.Contains(fmt.Sprint(v["error"]), "removed") {
		t.Fatalf("made again after removal: %v", v)
	}
	// the removed one spent today's budget: two more, then the cap
	for i, p := range []string{"b", "c"} {
		if v, failed := call(runCtx("review"), "run-c"+p, map[string]any{"at": "2026-11-2" + string(rune('3'+i)) + " 09:00", "purpose": p, "prompt": "x"}); failed {
			t.Fatalf("%s: %v", p, v)
		}
	}
	if v, failed := call(runCtx("review"), "run-d", map[string]any{"at": "2026-11-28 09:00", "purpose": "d", "prompt": "x"}); !failed || !strings.Contains(fmt.Sprint(v["error"]), "today") {
		t.Fatalf("over the daily cap: %v", v)
	}
}

// The run of an opted-in job is told it may set a recheck.
func TestRecheckHintInRunPrompt(t *testing.T) {
	r, _ := recheckRig(t)
	r.turns.reply("review", "All good.")
	r.due("review")
	r.tick()
	calls := r.turns.taken()
	if len(calls) != 1 || !strings.Contains(calls[0].input, RecheckTool) {
		t.Fatalf("run input lacks the hint: %+v", calls)
	}
}
