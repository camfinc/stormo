package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/approvals"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// The first pass judges exactly what would run (the tool and its canonical arguments), beside the
// runtime's line about the kind of action, the owner's context and the people's words; the
// owner's model goes with it.
func TestFirstPassInput(t *testing.T) {
	cfg := &wire.FirstPassConfig{Screen: "decision.ask", Tools: []string{"follow_up"}, Context: "The swarm's agents are nova and atlas.", Model: "typesafe/jev-1.14"}
	r := &approvals.Request{Action: approvals.Action{Kind: approvals.KindTool, Tool: "follow_up", Args: json.RawMessage(`{"in":"2h","prompt":"check the brief"}`)}}
	raw, parts := firstPassInput(cfg, r, []string{"[Slack message from Ana] please check later"})
	var in struct {
		Model     string                     `json:"model"`
		Questions map[string]json.RawMessage `json:"questions"`
		States    map[string]struct {
			People []string `json:"people"`
			Judge  []struct{ From, Text string }
		} `json:"states"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || parts != 1 {
		t.Fatalf("%v %d: %s", err, parts, raw)
	}
	s := in.States["1"]
	if in.Model != "typesafe/jev-1.14" || len(in.Questions) != len(wire.EndorseQuestions) || len(s.Judge) != 1 ||
		s.Judge[0].Text != `follow_up {"in":"2h","prompt":"check the brief"}` || s.Judge[0].From != "assistant action" {
		t.Fatalf("input %s", raw)
	}
	if len(s.People) != 3 || !strings.Contains(s.People[0], "schedule a follow-up") || !strings.Contains(s.People[1], "nova and atlas") || !strings.Contains(s.People[2], "please check later") {
		t.Fatalf("people %q", s.People)
	}
	cfg.Model, cfg.Context = "", ""
	raw, _ = firstPassInput(cfg, r, nil)
	if strings.Contains(string(raw), `"model"`) || strings.Contains(string(raw), "the owner's context") {
		t.Fatalf("no model, no context: %s", raw)
	}
}

// Only a follow-up back to its own conversation is a reminder the first pass may judge as one; a
// follow-up to another target is a later message elsewhere: a person's call.
func TestFirstPassOwnFollowUpOnly(t *testing.T) {
	for args, want := range map[string]bool{
		`{"in":"2h","prompt":"check"}`:                         true,
		`{"in":"2h","prompt":"check","target":"origin"}`:       true,
		`{"in":"2h","prompt":"check","target":"slack:C0HOME"}`: false,
		`{"in":"2h","text":"hi","target":"slack:U0SOMEONE"}`:   false,
		`not json`: false,
	} {
		if got := ownFollowUp(json.RawMessage(args)); got != want {
			t.Errorf("%s: %v", args, got)
		}
	}
}
