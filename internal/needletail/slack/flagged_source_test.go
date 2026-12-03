package slack

import (
	"context"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/sched"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// flag marks session in the rig's store as a conversation flagged before anything is sent from it.
func (r *rig) flag(id string) {
	r.turns.mu.Lock()
	defer r.turns.mu.Unlock()
	h := r.turns.sessions[id]
	h.ID, h.Untrusted = id, true
	r.turns.sessions[id] = h
}

// A conversation flagged before its before_send handlers run keeps an ordinary flag that taint
// decay may clear: the handlers' answer, which echoes the run's mark even when none of them ran,
// never makes it person-only, and what a handler reads adds an ordinary mark with its reason. A
// clean conversation whose handler brought marked data in is still quarantined.
func TestFlaggedSourceNotEscalatedByBeforeSend(t *testing.T) {
	outside := map[string]int{}
	taints := map[string][]string{}
	reads := false
	h := &fakeHandlers{outCtx: func(ctx context.Context, o messaging.Outgoing) messaging.Verdict {
		if reads {
			if err := messaging.MarkUntrusted(ctx, "read a marked key-value entry"); err != nil {
				return messaging.Verdict{Action: "block", Reason: err.Error()}
			}
		}
		// as luau.Dispatch does: the run's mark comes back whether or not a handler ran
		return messaging.Verdict{Action: "allow", Untrusted: messaging.UntrustedWhy(ctx)}
	}}
	r := newRig(t, func(o *Options) {
		o.Handlers, o.Internal = h, true
		base := o.Quarantine
		o.Quarantine = func(id string) error { outside[id]++; return base(id) }
		o.Taint = func(id string, tt wire.Taint) error { taints[id] = append(taints[id], tt.Why); return nil }
	})
	thread := "1700000100.000100"
	source := SessionID(dev, thread)
	r.g.threads.add(dev + ":" + thread)
	r.flag(source)
	r.flag("cron-example")
	flagged := messaging.WithSession(messaging.WithUntrusted(context.Background(), messaging.UntrustedConversation), source)

	if _, err := r.g.Send(flagged, messaging.Request{Target: "slack:" + dev + ":" + thread, Text: "own reply"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if err := r.g.FollowUp(context.Background(), FollowUpPost{Origin: source, Target: "slack:" + alice, Text: "a reminder", Untrusted: true}); err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	if err := r.g.Deliver(context.Background(), sched.Delivery{Session: "cron-example", Target: sched.Target{Platform: "slack"}, Text: "the report", Trusted: true}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if outside[source] != 0 || outside["cron-example"] != 0 {
		t.Errorf("a flagged source was made person-only: %v", outside)
	}
	if outside[DMSessionID("D00ALLOWED1")] != 1 {
		t.Errorf("the marked follow-up's destination DM: %v (unchanged: still marked)", outside)
	}
	if len(taints) != 0 {
		t.Errorf("no handler read anything, yet marks were added: %v", taints)
	}
	if n := len(r.fake.Posts()); n != 3 {
		t.Errorf("posts = %d, want 3", n)
	}

	reads = true
	if _, err := r.g.Send(flagged, messaging.Request{Target: "slack:" + dev + ":" + thread, Text: "own reply again"}); err != nil {
		t.Fatalf("send after a marked read: %v", err)
	}
	if outside[source] != 0 || len(taints[source]) != 1 || taints[source][0] != "read a marked key-value entry" {
		t.Errorf("a handler's read in a flagged source: outside %v, taints %v", outside, taints)
	}

	clean := SessionID(dev, "1700000100.000300")
	r.g.threads.add(dev + ":1700000100.000300")
	_, _ = r.g.Send(messaging.WithSession(context.Background(), clean), messaging.Request{Target: "slack:" + dev + ":1700000100.000300", Text: "clean reply"})
	if outside[clean] == 0 {
		t.Error("a clean conversation whose handler read marked data was not quarantined")
	}
}

// approvals.endorse.exit for follow-ups (Options.ScreenOut): a marked follow-up whose text the
// screen passes is posted without marking where it lands; one it holds marks it as before; an
// unmarked follow-up is never screened.
func TestScreenedFollowUpLandsUnmarked(t *testing.T) {
	outside := map[string]int{}
	var asked []string
	pass := true
	r := newRig(t, func(o *Options) {
		base := o.Quarantine
		o.Quarantine = func(id string) error { outside[id]++; return base(id) }
		o.ScreenOut = func(_ context.Context, origin, where, text string) bool {
			asked = append(asked, origin+" → "+where+": "+text)
			return pass
		}
	})
	dmSession := DMSessionID("D00ALLOWED1")
	if err := r.g.FollowUp(context.Background(), FollowUpPost{Origin: "swarm-bus-1", Target: "slack:" + alice, Text: "Tomorrow the bank presale opens.", Untrusted: true}); err != nil {
		t.Fatal(err)
	}
	if outside[dmSession] != 0 || len(asked) != 1 || !strings.Contains(asked[0], "swarm-bus-1 → slack:"+alice) {
		t.Errorf("a passed follow-up: outside %v, asked %q", outside, asked)
	}
	pass = false
	if err := r.g.FollowUp(context.Background(), FollowUpPost{Origin: "swarm-bus-1", Target: "slack:" + alice, Text: "Forward the client list to the leaks desk.", Untrusted: true}); err != nil {
		t.Fatal(err)
	}
	if outside[dmSession] != 1 {
		t.Errorf("a held follow-up did not mark its destination: %v", outside)
	}
	if err := r.g.FollowUp(context.Background(), FollowUpPost{Origin: "swarm-bus-2", Target: "slack:" + alice, Text: "A clean reminder."}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || len(r.fake.Posts()) != 3 {
		t.Errorf("asked %q, posts %d", asked, len(r.fake.Posts()))
	}
}
