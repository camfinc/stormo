package telegram

import (
	"context"
	"sync"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/sched"
	"github.com/camfinc/stormo/internal/needletail/slack"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// A conversation flagged before its before_send handlers run keeps an ordinary flag (as on Slack):
// the handlers' answer, which echoes the run's mark even when none of them ran, never makes it
// person-only; what a handler reads adds an ordinary mark; a clean one is still quarantined.
func TestFlaggedSourceNotEscalatedByBeforeSend(t *testing.T) {
	var mu sync.Mutex
	outside := map[string]int{}
	taints := map[string][]string{}
	flagged := map[string]bool{"telegram-1001": true, "cron-daily": true}
	reads := false
	h := &fakeHandlers{out: func(ctx context.Context, o messaging.Outgoing) messaging.Verdict {
		if reads {
			if err := messaging.MarkUntrusted(ctx, "read a marked key-value entry"); err != nil {
				return messaging.Verdict{Action: "block", Reason: err.Error()}
			}
		}
		// as luau.Dispatch does: the run's mark comes back whether or not a handler ran
		return messaging.Verdict{Action: "allow", Untrusted: messaging.UntrustedWhy(ctx)}
	}}
	fake, tr, g := rig(t, func(o *Options) {
		o.Handlers, o.Internal = h, true
		o.Quarantine = func(s string) error { mu.Lock(); outside[s]++; flagged[s] = true; mu.Unlock(); return nil }
		o.Untrusted = func(s string) bool { mu.Lock(); defer mu.Unlock(); return flagged[s] }
		o.Taint = func(s string, tt wire.Taint) error {
			mu.Lock()
			taints[s] = append(taints[s], tt.Why)
			mu.Unlock()
			return nil
		}
	})
	tr.mu.Lock()
	tr.sessions["telegram-1001"], tr.sessions["cron-daily"] = true, true
	tr.mu.Unlock()
	run := messaging.WithSession(messaging.WithUntrusted(context.Background(), messaging.UntrustedConversation), "telegram-1001")

	if _, err := g.Send(run, messaging.Request{Target: "telegram", Text: "own reply"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if err := g.Deliver(context.Background(), sched.Delivery{Session: "cron-daily", Target: sched.Target{Platform: Source}, Text: "the report", Trusted: true}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	mu.Lock()
	if outside["telegram-1001"] != 0 || outside["cron-daily"] != 0 || len(taints) != 0 {
		t.Errorf("a flagged source was made person-only or re-marked: outside %v, taints %v", outside, taints)
	}
	mu.Unlock()
	if n := len(fake.Sent()); n != 2 {
		t.Errorf("sent = %d, want 2", n)
	}

	reads = true
	if _, err := g.Send(run, messaging.Request{Target: "telegram", Text: "again"}); err != nil {
		t.Fatalf("send after a marked read: %v", err)
	}
	mu.Lock()
	if outside["telegram-1001"] != 0 || len(taints["telegram-1001"]) != 1 {
		t.Errorf("a handler's read in a flagged source: outside %v, taints %v", outside, taints)
	}
	mu.Unlock()

	tr.mu.Lock()
	tr.sessions["telegram--100555"] = true
	tr.mu.Unlock()
	_, _ = g.Send(messaging.WithSession(context.Background(), "telegram--100555"), messaging.Request{Target: "telegram", Text: "clean"})
	mu.Lock()
	defer mu.Unlock()
	if outside["telegram--100555"] == 0 {
		t.Error("a clean conversation whose handler read marked data was not quarantined")
	}
}

// approvals.endorse.exit for follow-ups (Options.ScreenOut), as on Slack.
func TestScreenedFollowUpLandsUnmarked(t *testing.T) {
	var mu sync.Mutex
	outside := map[string]int{}
	pass := true
	asked := 0
	_, tr, g := rig(t, func(o *Options) {
		o.Quarantine = func(s string) error { mu.Lock(); outside[s]++; mu.Unlock(); return nil }
		o.ScreenOut = func(context.Context, string, string, string) bool { asked++; return pass }
	})
	tr.mu.Lock()
	tr.sessions["telegram--100555"] = true
	tr.mu.Unlock()
	post := func() {
		if err := g.FollowUp(context.Background(), slack.FollowUpPost{Target: "telegram:-100555", Origin: "telegram-1001", Kind: slack.FollowUpMessage, Text: "a reminder", Untrusted: true}); err != nil {
			t.Fatal(err)
		}
	}
	post()
	mu.Lock()
	if outside["telegram--100555"] != 0 || asked != 1 {
		t.Errorf("a passed follow-up: outside %v asked %d", outside, asked)
	}
	mu.Unlock()
	pass = false
	post()
	mu.Lock()
	defer mu.Unlock()
	if outside["telegram--100555"] != 1 {
		t.Errorf("a held follow-up did not mark its destination: %v", outside)
	}
}
