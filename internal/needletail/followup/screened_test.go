package followup

import (
	"context"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
)

// screenedCtx is a verified run that took in web content the entry screen passed (no mark).
func screenedCtx(t *testing.T) context.Context {
	t.Helper()
	ctx := messaging.WithQuarantine(messaging.WithInput(context.Background(), messaging.Input{Verified: true, Users: []string{"U0ALLOWED1"}}), nil)
	if err := messaging.MarkScreened(ctx, "read a page about Acme ferries"); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// A run that took in screened web content (docs/needletail.md §7, "Screened web content") defers
// no prompt and nothing to another target on its own (a person approves it); a text back to its
// own conversation is kept, screened and not marked; a person's approval lifts the gate.
func TestScreenedRunFollowUps(t *testing.T) {
	q, _ := newQueue(t)
	q.SetTargetCheck(func(string, Conversation) error { return nil })
	ctx := screenedCtx(t)
	for _, spec := range []Spec{{In: "1h", Prompt: "check the Acme ferry deposit"}, {In: "1h", Text: "x", Target: "slack"}} {
		_, err := q.Create(ctx, "chat-1", spec)
		if a, ok := messaging.AsApproval(err); !ok || a.Why == "" {
			t.Errorf("%+v: not an approval request: %v", spec, err)
		}
	}
	it, err := q.Create(ctx, "chat-1", Spec{In: "1h", Text: "I'll look at the Acme timetable."})
	if err != nil || !it.Screened || it.Untrusted || it.Target != TargetOrigin {
		t.Fatalf("a text back: %+v %v", it, err)
	}
	if it, err := q.Create(messaging.WithEndorsed(ctx, "ap_test"), "chat-1", Spec{In: "1h", Prompt: "check the Acme ferry deposit"}); err != nil || it.Untrusted {
		t.Errorf("an approved prompt: %+v %v", it, err)
	}
	// a marked run's text back is marked, never merely screened
	if err := messaging.MarkUntrusted(ctx, "marked data"); err != nil {
		t.Fatal(err)
	}
	if it, err := q.Create(ctx, "chat-1", Spec{In: "1h", Text: "Noted."}); err != nil || !it.Untrusted || it.Screened {
		t.Errorf("a marked run's text back: %+v %v", it, err)
	}
}

// A screened run's prompt follow-up (and one to another target) asks for an approval a first pass
// may judge (not HumanOnly), with the conversation trustable; a marked run's prompt the same. The
// runtime (cli screenedOnly) decides which of them the screen sees: a follow-up to another target
// never.
func TestScreenedRunFollowUpApprovalNotHumanOnly(t *testing.T) {
	q, _ := newQueue(t)
	q.SetTargetCheck(func(string, Conversation) error { return nil })
	for _, spec := range []Spec{{In: "1h", Prompt: "check the Acme ferry deposit"}, {In: "1h", Prompt: "check the Acme ferry deposit", Target: TargetOrigin},
		{In: "1h", Text: "The Acme ferry leaves at nine.", Target: "slack:C0HOME0001"}} {
		_, err := q.Create(screenedCtx(t), "chat-1", spec)
		a, ok := messaging.AsApproval(err)
		if !ok {
			t.Fatalf("%+v: not an approval request: %v", spec, err)
		}
		if a.HumanOnly || !a.Trust || a.Why != messaging.ScreenedWhy(screenedCtx(t)) {
			t.Errorf("%+v: %+v", spec, a)
		}
	}
	marked := screenedCtx(t)
	if err := messaging.MarkUntrusted(marked, "marked data"); err != nil {
		t.Fatal(err)
	}
	_, err := q.Create(marked, "chat-1", Spec{In: "1h", Prompt: "check the Acme ferry deposit"})
	if a, ok := messaging.AsApproval(err); !ok || a.HumanOnly || a.Why != "marked data" {
		t.Errorf("a marked run's prompt: %+v %v", a, err)
	}
}
