package loop

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// screenedAgent is an agent answering reply, with conversation s1 created (screened when screened).
func screenedAgent(t *testing.T, reply string, screened bool) *Agent {
	t.Helper()
	srv := httptest.NewServer(&stub{pick: func(map[string]any) string { return say(reply) }})
	t.Cleanup(srv.Close)
	a := newAgent(t, srv)
	if _, err := a.Store.Create(wire.Session{ID: "s1", Source: "slack"}); err != nil {
		t.Fatal(err)
	}
	if screened {
		if err := a.Store.MarkScreened("s1", "web_extract of a page"); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

// approvals.screened: plain: a conversation recorded as screened before it (or by a read the screen
// passed) replies as any other: nothing is screened on its way out, nothing is recorded.
func TestPlainScreenedReplies(t *testing.T) {
	const reply = "The Acme ferry leaves at nine."
	a := screenedAgent(t, reply, true)
	a.PlainScreened, a.Store.PlainScreened = true, true
	a.Outbound = func(context.Context, string, string) messaging.Screen {
		t.Error("a reply was screened")
		return messaging.ScreenHeld
	}
	res, err := a.Run(context.Background(), "s1", "When does the ferry leave?", Options{ToPeople: true, Screened: "a handler's notes"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != reply || res.Held || a.Store.Screened("s1") != "" || a.Store.Untrusted("s1") {
		t.Errorf("text %q, held %v, screened %q", res.Text, res.Held, a.Store.Screened("s1"))
	}
}

// A reply to people from a conversation that took in screened web content is screened: one the
// outbound screen holds is replaced by HeldReply (Held) and the conversation stays screened, not
// marked, so the next reply is screened too; a pass leaves it as written. A screened conversation
// with a mark beside it is screened as well. A turn not to people is not screened; without a
// screen installed, a screened reply is held.
func TestToPeopleScreensScreenedReplies(t *testing.T) {
	const reply = "The Acme ferry leaves at nine."
	outbound := func(v messaging.Screen, calls *int) messaging.OutboundScreen {
		return func(_ context.Context, _, text string) messaging.Screen {
			*calls++
			if text != reply {
				t.Errorf("screened %q", text)
			}
			return v
		}
	}

	var calls int
	a := screenedAgent(t, reply, true)
	a.Outbound = outbound(messaging.ScreenHeld, &calls)
	res, err := a.Run(context.Background(), "s1", "When does the ferry leave?", Options{ToPeople: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != HeldReply || !res.Held || calls != 1 || a.Store.Untrusted("s1") || a.Store.Screened("s1") == "" {
		t.Errorf("held: text %q, %d calls, marked %v, screened %q", res.Text, calls, a.Store.Untrusted("s1"), a.Store.Screened("s1"))
	}

	calls = 0
	a = screenedAgent(t, reply, true)
	a.Outbound = outbound(messaging.ScreenPass, &calls)
	if res, err := a.Run(context.Background(), "s1", "When does the ferry leave?", Options{ToPeople: true}); err != nil {
		t.Fatal(err)
	} else if res.Text != reply || calls != 1 || a.Store.Untrusted("s1") {
		t.Errorf("pass: text %q, %d calls, marked %v", res.Text, calls, a.Store.Untrusted("s1"))
	}

	calls = 0
	a = screenedAgent(t, reply, true)
	a.Outbound = outbound(messaging.ScreenHeld, &calls)
	if res, err := a.Run(context.Background(), "s1", "When does the ferry leave?", Options{}); err != nil {
		t.Fatal(err)
	} else if res.Text != reply || calls != 0 {
		t.Errorf("not to people: text %q, %d calls", res.Text, calls)
	}

	calls = 0
	a = screenedAgent(t, reply, true)
	a.Outbound = outbound(messaging.ScreenHeld, &calls)
	if err := a.Store.MarkUntrusted("s1"); err != nil {
		t.Fatal(err)
	}
	if res, err := a.Run(context.Background(), "s1", "When does the ferry leave?", Options{ToPeople: true}); err != nil {
		t.Fatal(err)
	} else if res.Text != HeldReply || calls != 1 {
		t.Errorf("marked and screened: text %q, %d calls", res.Text, calls)
	}

	calls = 0
	a = screenedAgent(t, reply, false)
	a.Outbound = outbound(messaging.ScreenHeld, &calls)
	if res, err := a.Run(context.Background(), "s1", "When does the ferry leave?", Options{ToPeople: true}); err != nil {
		t.Fatal(err)
	} else if res.Text != reply || calls != 0 {
		t.Errorf("not screened: text %q, %d calls", res.Text, calls)
	}

	a = screenedAgent(t, reply, true)
	if res, err := a.Run(context.Background(), "s1", "When does the ferry leave?", Options{ToPeople: true}); err != nil {
		t.Fatal(err)
	} else if res.Text != HeldReply {
		t.Errorf("no screen installed: text %q", res.Text)
	}
}

// A recalled block holding a record saved from screened web content (Recall's second answer) makes
// the turn's conversation screened, durably; a plain recall does not.
func TestRecallOfWebRecordScreens(t *testing.T) {
	for _, web := range []bool{false, true} {
		a := screenedAgent(t, "Noted.", false)
		a.Recall = func(string, string, bool) (string, bool) {
			return "<memory-context>\n- m0000000000a · fact · 2026-10-20: Acme ferries leave at nine.\n</memory-context>", web
		}
		if _, err := a.Run(context.Background(), "s1", "When do ferries leave?", Options{}); err != nil {
			t.Fatal(err)
		}
		if got := a.Store.Screened("s1") != ""; got != web {
			t.Errorf("web %v: screened %v", web, got)
		}
		if a.Store.Untrusted("s1") {
			t.Errorf("web %v: the conversation was marked", web)
		}
	}
}

// A conversation screened before the turn is taken in from its record, not as new input: an
// approval's trust point taken before the turn still holds after a turn with no new screened read,
// while a new screened read moves it.
func TestScreenedConversationKeepsTrustPoint(t *testing.T) {
	a := screenedAgent(t, "Noted.", true)
	p, ok := a.Store.Point("s1")
	if !ok {
		t.Fatal("no trust point")
	}
	if _, err := a.Run(context.Background(), "s1", "Thanks.", Options{}); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.TrustAt("s1", "U0OWNER001", p); err != nil {
		t.Fatalf("the turn moved the trust point: %v", err)
	}
	if a.Store.Screened("s1") != "" {
		t.Error("a person's endorsement kept the screened web content")
	}

	b := screenedAgent(t, "Noted.", true)
	p, _ = b.Store.Point("s1")
	if err := b.Store.MarkScreened("s1", "web_search for ferries"); err != nil {
		t.Fatal(err)
	}
	if err := b.Store.TrustAt("s1", "U0OWNER001", p); err == nil {
		t.Error("a new screened read did not move the trust point")
	}
}
