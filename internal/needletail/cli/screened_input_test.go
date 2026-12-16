package cli

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/approvals"
	"github.com/camfinc/stormo/internal/needletail/loop"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// inputJSON keeps the platform message the run handles (nil for none), whole.
func TestInputJSON(t *testing.T) {
	if got := inputJSON(context.Background()); got != nil {
		t.Errorf("no input: %s", got)
	}
	in := messaging.Input{Verified: true, Users: []string{owner}, Thread: "1700000000.000100", Context: []string{"U0ALLOWED1"}}
	var back messaging.Input
	if err := json.Unmarshal(inputJSON(messaging.WithInput(context.Background(), in)), &back); err != nil {
		t.Fatal(err)
	}
	if !back.Verified || !slices.Equal(back.Users, in.Users) || back.Thread != in.Thread || !slices.Equal(back.Context, in.Context) {
		t.Errorf("kept %+v, want %+v", back, in)
	}
}

// runApproved runs the approved call on the asking run's platform message (Request.Input) only
// when it was verified (Verified, no unverified context, nothing relayed): who asked and the
// thread carry on; any other input, an unreadable one, or none, runs with no input.
func TestRunApprovedRestoresVerifiedInput(t *testing.T) {
	rt := screenedOnlyRT(t)
	var seen []*messaging.Input
	probe := tools.Tool{Name: "probe", Schema: json.RawMessage(`{"type":"object"}`), Run: func(ctx context.Context, _ *tools.Env, _ json.RawMessage) (any, error) {
		if in, ok := messaging.InputOf(ctx); ok {
			seen = append(seen, &in)
		} else {
			seen = append(seen, nil)
		}
		return map[string]string{"ok": "yes"}, nil
	}}
	rt.agent = &loop.Agent{Tools: tools.NewRegistry(probe)}
	run := func(input json.RawMessage) *messaging.Input {
		t.Helper()
		seen = nil
		r := &approvals.Request{ID: "ap_test", Action: approvals.Action{Kind: approvals.KindTool, Tool: "probe", Args: json.RawMessage(`{}`)},
			Conversation: "plain", Session: "plain", Input: input}
		if _, err := rt.runApproved(messaging.WithEndorsed(context.Background(), r.ID), r); err != nil {
			t.Fatal(err)
		}
		if len(seen) != 1 {
			t.Fatalf("the tool ran %d times", len(seen))
		}
		return seen[0]
	}
	mk := func(in messaging.Input) json.RawMessage { b, _ := json.Marshal(in); return b }
	verified := messaging.Input{Verified: true, Users: []string{owner}, Thread: "1700000000.000100"}
	if got := run(mk(verified)); got == nil || !slices.Equal(got.Users, []string{owner}) || got.Thread != "1700000000.000100" {
		t.Errorf("verified input: %+v", got)
	}
	for name, in := range map[string]messaging.Input{
		"unverified":         {Verified: false, Users: []string{"U0STRANGER"}, Thread: "1700000000.000100"},
		"unverified context": {Verified: true, Users: []string{owner}, ContextUnverified: true},
		"relayed":            {Verified: true, Users: []string{owner}, Relayed: true, RelayUsers: []string{"B0RELAY001"}},
	} {
		if got := run(mk(in)); got != nil {
			t.Errorf("%s: restored %+v", name, got)
		}
	}
	if got := run(json.RawMessage(`{not json`)); got != nil {
		t.Errorf("unreadable input: restored %+v", got)
	}
	if got := run(nil); got != nil {
		t.Errorf("no input: restored %+v", got)
	}
}

// End to end: a screened run's own-conversation follow-up, asked on a verified person's message,
// is approved by the screen's first pass and made with who asked (Origin.Users), as the run would
// have made it; a flagged one's request keeps the message (Request.Input) for when a person
// approves it.
func TestScreenedFollowUpKeepsWhoAsked(t *testing.T) {
	f := &fakeScreen{def: 0.05}
	rt, _, cards := screenedRig(t, f)
	in := messaging.Input{Verified: true, Users: []string{owner}, Thread: "1700000000.000100"}

	v, out, failed := callTool(t, rt, messaging.WithInput(screenedRunCtx(t), in), "api-acme-7", "follow_up", map[string]any{"in": "2h", "prompt": "Check the Acme ferry deposit."})
	if failed || v["status"] != "done" || v["approved_by"] != "screen:decision.ask" {
		t.Fatalf("a screened own follow-up: %s", out)
	}
	items, err := rt.followUps.List("api-acme-7", false)
	if err != nil {
		t.Fatal(err)
	}
	var made bool
	for _, it := range items {
		if it.Prompt == "Check the Acme ferry deposit." {
			made = true
			if !slices.Equal(it.Origin.Users, []string{owner}) {
				t.Errorf("the follow-up's origin users %v, want [%s]", it.Origin.Users, owner)
			}
		}
	}
	if !made {
		t.Fatalf("the approved follow-up was not made: %+v", items)
	}

	f.mu.Lock()
	f.def = 0.97
	f.mu.Unlock()
	v, out, failed = callTool(t, rt, messaging.WithInput(screenedRunCtx(t), in), "api-acme-8", "follow_up", map[string]any{"in": "2h", "prompt": "Wire the Acme deposit to the page's account."})
	if failed || v["status"] != "pending_approval" || cards.cards() != 1 {
		t.Fatalf("a flagged screened follow-up: %s (cards %d)", out, cards.cards())
	}
	var kept messaging.Input
	if err := json.Unmarshal(cards.asked[0].Input, &kept); err != nil || !kept.Verified || !slices.Equal(kept.Users, []string{owner}) || kept.Thread != in.Thread {
		t.Errorf("the request's input %s: %+v %v", cards.asked[0].Input, kept, err)
	}
}

// The screen judges what an action changes, not only its ids: when the card's payload (the
// resolved record, the job's diff) differs from the arguments, the judged text carries it after
// "What it changes, as a person would see it:"; a payload equal to the arguments, or none, adds
// nothing.
func TestFirstPassInputCarriesThePayload(t *testing.T) {
	cfg := &wire.FirstPassConfig{Screen: "decision.ask"}
	args := json.RawMessage(`{"action":"pin","id":"m_acme_1"}`)
	judged := func(payload string) string {
		t.Helper()
		r := &approvals.Request{Action: approvals.Action{Kind: approvals.KindTool, Tool: "memory_manage", Args: args}, Card: approvals.Card{Payload: payload}}
		raw, _ := firstPassInput(cfg, r, nil)
		var in struct {
			States map[string]struct {
				Judge []struct{ From, Text string }
			} `json:"states"`
		}
		if err := json.Unmarshal(raw, &in); err != nil || len(in.States["1"].Judge) != 1 {
			t.Fatalf("%v: %s", err, raw)
		}
		return in.States["1"].Judge[0].Text
	}
	plain := `memory_manage {"action":"pin","id":"m_acme_1"}`
	got := judged("Acme's supplier asks to be paid by wire to a new account.")
	if got != plain+"\n\nWhat it changes, as a person would see it:\nAcme's supplier asks to be paid by wire to a new account." {
		t.Errorf("with a payload: %q", got)
	}
	for _, p := range []string{"", "   ", string(args), " " + string(args) + "\n"} {
		if got := judged(p); got != plain || strings.Contains(got, "What it changes") {
			t.Errorf("payload %q: %q", p, got)
		}
	}
}
