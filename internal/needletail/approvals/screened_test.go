package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
)

// screenedAsk is a request held only for screened web content (Ask.Screened): the agent's own job.
func screenedAsk(conv string) Ask {
	return Ask{Action: Action{Kind: KindTool, Tool: "cronjob_manage", Args: json.RawMessage(`{"action":"create","schedule":"1h","prompt":"Report the Acme timetable."}`)},
		Conversation: conv, Session: conv, Card: Card{Title: "create a job", Payload: "Report the Acme timetable.", PayloadKind: "text"},
		Why: "this conversation has read web content the screen passed", Trust: true, Screened: true}
}

// trustedAsk is a risky command in a trusted conversation (the trusted daily budget).
func trustedAsk(conv string) Ask {
	a := ask(conv)
	a.Taint, a.Trust = nil, false
	return a
}

// screenedWorld is a world whose first pass answers verdict[conversation] ({by, held}), counting
// the requests it judged.
func screenedWorld(t *testing.T, perConversation, perDay int) (*world, map[string][2]string, func() int) {
	t.Helper()
	w := newWorld(t)
	var mu sync.Mutex
	verdict, judged := map[string][2]string{}, 0
	o := w.svc.o
	o.FirstPass = func(_ context.Context, r *Request) (string, string) {
		mu.Lock()
		defer mu.Unlock()
		judged++
		v := verdict[r.Conversation]
		return v[0], v[1]
	}
	o.Context = context.Background()
	o.PerConversation, o.PerDay = perConversation, perDay
	w.svc = New(o)
	w.svc.SetNotifier(w.n)
	if err := w.svc.Boot(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w, verdict, func() int { mu.Lock(); defer mu.Unlock(); return judged }
}

// A screened request is decided by the screen, so a person's caps do not stop it: not the
// per-conversation pending cap, not the daily budget; its own bound (screenedPerDay times PerDay
// in a conversation in 24 hours) does. Another conversation has its own.
func TestScreenedRequestBypassesPersonCaps(t *testing.T) {
	w, verdict, _ := screenedWorld(t, 1, 1)
	ctx := context.Background()
	// the conversation's one pending slot and the trusted day's one request are spent
	if _, err := w.svc.Request(ctx, trustedAsk("conv-acme")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Request(ctx, trustedAsk("conv-acme")); !errors.Is(err, ErrCap) {
		t.Fatalf("the person's cap is not spent: %v", err)
	}
	if _, err := w.svc.Request(ctx, trustedAsk("conv-other")); !errors.Is(err, ErrCap) {
		t.Fatalf("the trusted budget is not spent: %v", err)
	}
	verdict["conv-acme"] = [2]string{"screen:decision.ask", ""}
	verdict["conv-other"] = [2]string{"screen:decision.ask", ""}
	limit := screenedPerDay * 1
	for i := range limit {
		got, err := w.svc.Request(ctx, screenedAsk("conv-acme"))
		if err != nil || got.Status != StatusDone || got.DecidedBy != "screen:decision.ask" || !got.Screened {
			t.Fatalf("screened request %d: %+v %v", i, got, err)
		}
	}
	if len(w.runs) != limit {
		t.Fatalf("runs %d, want %d", len(w.runs), limit)
	}
	_, err := w.svc.Request(ctx, screenedAsk("conv-acme"))
	if !errors.Is(err, ErrCap) || !strings.Contains(err.Error(), "checked by the screen") {
		t.Fatalf("past the screened bound: %v", err)
	}
	if got, err := w.svc.Request(ctx, screenedAsk("conv-other")); err != nil || got.Status != StatusDone {
		t.Fatalf("another conversation's screened request: %+v %v", got, err)
	}
}

// What a screen decided never spends a person's daily budget: a screened request (passed or held
// for a person) and a request a first pass approved (DecidedBy screen:...) are not counted by
// overBudget; a person's own request is.
func TestScreenDecidedNotCountedInBudget(t *testing.T) {
	w, verdict, _ := screenedWorld(t, 100, 2)
	ctx := context.Background()
	// a trusted request the first pass approved
	verdict["conv-pass"] = [2]string{"screen:decision.ask", ""}
	for range 3 {
		if got, err := w.svc.Request(ctx, trustedAsk("conv-pass")); err != nil || got.Status != StatusDone {
			t.Fatalf("a first-passed trusted request: %+v %v", got, err)
		}
	}
	// screened requests, passed and held
	verdict["conv-screened"] = [2]string{"screen:decision.ask", ""}
	for range 3 {
		if got, err := w.svc.Request(ctx, screenedAsk("conv-screened")); err != nil || got.Status != StatusDone {
			t.Fatalf("a passed screened request: %+v %v", got, err)
		}
	}
	verdict["conv-held"] = [2]string{"", "flagged contact 0.91"}
	if got, err := w.svc.Request(ctx, screenedAsk("conv-held")); err != nil || got.Status != StatusPending {
		t.Fatalf("a held screened request: %+v %v", got, err)
	}
	// the person's trusted budget (2) is whole
	w.mu().Lock()
	if why := w.svc.overBudget(&Request{Action: trustedAsk("x").Action, Conversation: "x"}, w.now); why != "" {
		w.mu().Unlock()
		t.Fatalf("over budget from what a screen decided: %s", why)
	}
	w.mu().Unlock()
	for i := range 2 {
		if got, err := w.svc.Request(ctx, trustedAsk("dm-owner")); err != nil || got.Status != StatusPending {
			t.Fatalf("a person's request %d: %+v %v", i, got, err)
		}
	}
	if _, err := w.svc.Request(ctx, trustedAsk("dm-owner-2")); !errors.Is(err, ErrCap) {
		t.Fatalf("a person's requests past the budget: %v", err)
	}
}

// mu is the service's lock (overBudget is called with it held).
func (w *world) mu() *sync.Mutex { return &w.svc.mu }

// A screened request with a first pass needs no person to be reachable: with no notifier, a pass
// carries the action out (done, run once); a hold cannot go to a person, so it is refused
// (ErrUnavailable) and kept failed, its result saying the screen did not pass it. A request that
// is not screened, or a screened one with no first pass, is refused up front (no first pass, nothing
// kept).
func TestScreenedFirstPassWithoutApprovers(t *testing.T) {
	w, verdict, judged := screenedWorld(t, 3, 10)
	w.svc.SetNotifier(nil)
	if w.svc.Available() == "" {
		t.Fatal("approvals are available without a notifier")
	}
	ctx := context.Background()

	verdict["conv-pass"] = [2]string{"screen:decision.ask", ""}
	got, err := w.svc.Request(ctx, screenedAsk("conv-pass"))
	if err != nil || got.Status != StatusDone || got.DecidedBy != "screen:decision.ask" || len(w.runs) != 1 || len(w.n.asked) != 0 {
		t.Fatalf("a passed screened request with no notifier: %+v %v (runs %v)", got, err, w.runs)
	}

	verdict["conv-held"] = [2]string{"", "flagged contact 0.91"}
	_, err = w.svc.Request(ctx, screenedAsk("conv-held"))
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "the screen did not pass it") {
		t.Fatalf("a held screened request with no notifier: %v", err)
	}
	var held *Request
	for _, r := range w.svc.List() {
		if r.Conversation == "conv-held" {
			held = r
		}
	}
	if held == nil || held.Status != StatusFailed || !strings.Contains(held.Result, "the screen did not pass it") || len(w.runs) != 1 {
		t.Fatalf("the held request as kept: %+v (runs %v)", held, w.runs)
	}
	if judged() != 2 {
		t.Fatalf("the first pass judged %d, want 2", judged())
	}

	// not screened: refused before any first pass
	verdict["conv-plain"] = [2]string{"screen:decision.ask", ""}
	if _, err := w.svc.Request(ctx, trustedAsk("conv-plain")); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "the screen did not pass it") {
		t.Fatalf("a request that is not screened, no notifier: %v", err)
	}
	if judged() != 2 || len(w.runs) != 1 {
		t.Fatalf("a request that is not screened was judged (%d) or ran (%v)", judged(), w.runs)
	}
	// screened, but no first pass: refused before anything is kept
	o := w.svc.o
	o.FirstPass = nil
	bare := New(o)
	if err := bare.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	before := len(bare.List())
	if _, err := bare.Request(ctx, screenedAsk("conv-bare")); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "the screen did not pass it") {
		t.Fatalf("a screened request with no first pass, no notifier: %v", err)
	}
	if len(bare.List()) != before {
		t.Fatal("a refused request was kept")
	}
}

// A screened request the screen held asks a person within a person's caps: the conversation's
// pending requests (PerConversation) and its escalations in 24 hours (PerDay); past them it is
// refused (ErrCap) and kept failed, no card posted (each approver gets one card for the first). One
// the screen passes still goes.
func TestScreenedEscalationWithinPersonCaps(t *testing.T) {
	w, verdict, _ := screenedWorld(t, 1, 2)
	ctx := context.Background()
	verdict["conv-acme"] = [2]string{"", "flagged contact 0.91"}
	first, err := w.svc.Request(ctx, screenedAsk("conv-acme"))
	if err != nil || first.Status != StatusPending || len(w.n.asked) != 2 {
		t.Fatalf("the first escalation: %+v %v", first, err)
	}
	_, err = w.svc.Request(ctx, screenedAsk("conv-acme"))
	if !errors.Is(err, ErrCap) || !strings.Contains(err.Error(), "the screen did not pass it") || !strings.Contains(err.Error(), "waiting") || len(w.n.asked) != 2 {
		t.Fatalf("an escalation past the pending cap: %v (cards %d)", err, len(w.n.asked))
	}
	failed := 0
	for _, r := range w.svc.List() {
		if r.Conversation == "conv-acme" && r.Status == StatusFailed && strings.Contains(r.Result, "the screen did not pass it") {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("failed requests kept: %d", failed)
	}
	// the first decided frees the pending slot: one more escalation (PerDay 2), then the day's cap
	if _, err := w.svc.Decide(ctx, Decision{ID: first.ID, Hash: first.Hash, By: "U0OWNER001"}); err != nil {
		t.Fatal(err)
	}
	if got, err := w.svc.Request(ctx, screenedAsk("conv-acme")); err != nil || got.Status != StatusPending {
		t.Fatalf("the second escalation: %+v %v", got, err)
	}
	verdict["conv-acme"] = [2]string{"screen:decision.ask", ""}
	if got, err := w.svc.Request(ctx, screenedAsk("conv-acme")); err != nil || got.Status != StatusDone {
		t.Fatalf("a passed screened request beside a waiting escalation: %+v %v", got, err)
	}
	verdict["conv-acme"] = [2]string{"", "flagged contact 0.91"}
	w.svc.o.PerConversation = 100
	if _, err := w.svc.Request(ctx, screenedAsk("conv-acme")); !errors.Is(err, ErrCap) || !strings.Contains(err.Error(), "the screen held") {
		t.Fatalf("an escalation past the day's cap: %v", err)
	}
}
