package memory

import (
	"strings"
	"testing"
)

// A marked record saved with the owner's screen's pass keeps it, bound to its exact text: it is
// written and read back (RECORDS.md, the header's "screened"), shown as screened, still marked
// (never recalled, never pinned without the owner), and any edit voids it. An unmarked save never
// keeps one. The sweep's Unscreened and Screen see the same.
func TestScreenedRecords(t *testing.T) {
	home := newHome(t, "", "")
	s := newStore(home)
	pass := &Screened{By: "screen:decision.ask", At: "2026-12-03T10:00:00Z"}
	text := "Radar 28 Nov: an airline resumes a route from 4 Jan 2027; inventory to confirm."
	// a pass for other text (the screen judged something else) is not kept
	other := *pass
	other.Hash = ScreenHash(text + " ")
	if r, err := s.Save(SaveOptions{Text: "Another note: " + text, Kind: KindEpisode, Src: "chat:swarm-bus-1", Untrusted: true, Screened: &other, Force: true}); err != nil || r.Status != StatusCreated {
		t.Fatalf("save = %+v, %v", r, err)
	}
	pass.Hash = ScreenHash(text)
	res, err := s.Save(SaveOptions{Text: "  " + text + "\n", Kind: KindEpisode, Src: "chat:swarm-bus-1", Untrusted: true, Screened: pass, Force: true})
	if err != nil || res.Status != StatusCreated {
		t.Fatalf("save = %+v, %v", res, err)
	}
	clean, err := s.Save(SaveOptions{Text: "An unmarked note about cabins on deck nine.", Kind: KindFact, Src: "chat:c1", Screened: pass, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	raw := read(t, home, "memories/RECORDS.md")
	if !strings.Contains(raw, `"untrusted":true,"screened":{"by":"screen:decision.ask","at":"2026-12-03T10:00:00Z","hash":"`+ScreenHash(text)+`"}`) {
		t.Fatalf("RECORDS.md lacks the screened header:\n%s", raw)
	}
	if strings.Count(raw, `"screened"`) != 1 {
		t.Errorf("an unmarked save kept a screen pass:\n%s", raw)
	}

	// read back by a fresh store: screened, still marked, never recalled
	s2 := newStore(home)
	sr, err := s2.Search(Query{Text: "airline route"})
	if err != nil || len(sr.Results) == 0 {
		t.Fatalf("search = %+v, %v", sr, err)
	}
	v := sr.Results[0]
	if v.ID != res.ID || !v.Untrusted || !v.Screened {
		t.Errorf("search view = %+v; want marked and screened", v)
	}
	if pending, err := s2.Unscreened(); err != nil || len(pending) != 1 || !strings.HasPrefix(pending[0].Text, "Another note") {
		t.Errorf("unscreened = %+v, %v; want only the note whose pass was for other text", pending, err)
	}
	if got, _ := s2.Recall(Audience{}, "airline route January", nil, 0, 0); strings.Contains(got, "resumes a route") {
		t.Errorf("a screened marked record was recalled: %q", got)
	}

	// an edit voids the pass: it is pending again, and the sweep's Screen binds to the text it read
	if _, err := s2.Update(Audience{}, res.ID, Change{Text: ptr(text + " Updated.")}, false); err != nil {
		t.Fatal(err)
	}
	all, err := s2.Unscreened()
	var pending []Pending
	for _, p := range all {
		if p.ID == res.ID {
			pending = append(pending, p)
		}
	}
	if err != nil || len(pending) != 1 {
		t.Fatalf("unscreened after an edit = %+v, %v", all, err)
	}
	if ok, err := s2.Screen(res.ID, ScreenHash(text), *pass); err != nil || ok {
		t.Errorf("a pass for the old text was kept: %v, %v", ok, err)
	}
	if ok, err := s2.Screen(res.ID, ScreenHash(pending[0].Text), *pass); err != nil || !ok {
		t.Errorf("screen = %v, %v", ok, err)
	}
	if ok, err := s2.Screen(clean.ID, ScreenHash("An unmarked note about cabins on deck nine."), *pass); err != nil || ok {
		t.Errorf("an unmarked record took a screen pass: %v, %v", ok, err)
	}
	if pending, _ := s2.Unscreened(); len(pending) != 1 {
		t.Errorf("still pending: %+v", pending)
	}
}

func ptr(s string) *string { return &s }
