package sched

import (
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
)

// A recheck made by a run holding screened web content keeps it: the child job stores why
// (screened), and the child's run context holds it again (messaging.ScreenedWhy), so its sends are
// screened and its durable changes checked as the parent's were. An unscreened parent's child
// stores none and runs unscreened; one screened child's run never screens another job's.
func TestScreenedRecheckChildKeepsScreened(t *testing.T) {
	r, call := recheckRig(t)
	const why = "read a page about Acme ferries"
	v, failed := call(screenedRun(t, runCtx("review")), "cron-review-1", map[string]any{"at": "2026-11-20 09:00", "purpose": "Acme sale opening",
		"prompt": "Check whether the Acme sale opened; [SILENT] if not."})
	if failed {
		t.Fatalf("a screened run's recheck: %v", v)
	}
	screenedChild := r.job(v["job"].(map[string]any)["job_id"].(string))
	if got := screenedChild.Str("screened"); got != why {
		t.Fatalf("the child stores screened %q, want %q: %s", got, why, screenedChild.raw)
	}

	v, failed = call(runCtx("review"), "cron-review-2", map[string]any{"at": "2026-11-21 09:00", "purpose": "Acme fares update",
		"prompt": "Check whether the Acme fares moved; [SILENT] if not."})
	if failed {
		t.Fatalf("an unscreened run's recheck: %v", v)
	}
	plainChild := r.job(v["job"].(map[string]any)["job_id"].(string))
	if got := plainChild.Str("screened"); got != "" {
		t.Fatalf("an unscreened parent's child stores screened %q: %s", got, plainChild.raw)
	}

	ctx := r.s.runContext(screenedChild)
	if got := messaging.ScreenedWhy(ctx); got != why {
		t.Errorf("the screened child's run context: ScreenedWhy %q, want %q", got, why)
	}
	if messaging.UntrustedWhy(ctx) != "" {
		t.Errorf("the screened child's run is marked: %q", messaging.UntrustedWhy(ctx))
	}
	if !messaging.Scheduled(ctx) {
		t.Error("the screened child's run is not a scheduled run")
	}
	// each run its own provenance: the screened child's did not leak into the scheduler's context
	if got := messaging.ScreenedWhy(r.s.runContext(plainChild)); got != "" {
		t.Errorf("the unscreened child's run context: ScreenedWhy %q", got)
	}
	if got := messaging.ScreenedWhy(r.s.runContext(r.job("review"))); got != "" {
		t.Errorf("the parent's next run context: ScreenedWhy %q", got)
	}
}
