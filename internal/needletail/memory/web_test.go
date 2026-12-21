package memory

import (
	"errors"
	"strings"
	"testing"
)

// A save by a run that took in screened web content keeps that provenance (Record.Web): written to
// RECORDS.md, read back by a fresh store into Search's view, Store.Web and Store.AnyWeb. A marked
// save is marked, never Web; an unknown id is no Web record.
func TestWebRecords(t *testing.T) {
	home := newHome(t, "", "")
	s := newStore(home)
	web, err := s.Save(SaveOptions{Text: "Acme fares page: Lisbon departures resume on 4 January.", Kind: KindFact, Src: "chat:c1", Web: true, Force: true})
	if err != nil || web.Status != StatusCreated {
		t.Fatalf("save = %+v, %v", web, err)
	}
	marked, err := s.Save(SaveOptions{Text: "An unverified note about Porto cabins on deck nine.", Kind: KindFact, Src: "chat:c2", Web: true, Untrusted: true, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := s.Save(SaveOptions{Text: "Acme quotes need a manager's sign-off before sending.", Kind: KindFact, Src: "chat:c3", Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if raw := read(t, home, "memories/RECORDS.md"); strings.Count(raw, `"web":true`) != 1 {
		t.Fatalf("RECORDS.md web headers:\n%s", raw)
	}

	s2 := newStore(home)
	sr, err := s2.Search(Query{Text: "Lisbon departures"})
	if err != nil || len(sr.Results) == 0 || sr.Results[0].ID != web.ID || !sr.Results[0].Web || sr.Results[0].Untrusted {
		t.Fatalf("search = %+v, %v", sr, err)
	}
	for id, want := range map[string]bool{web.ID: true, marked.ID: false, plain.ID: false} {
		if got, err := s2.Web(Audience{}, id); err != nil || got != want {
			t.Errorf("Web(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
	if ok, err := s2.Marked(Audience{}, marked.ID); err != nil || !ok {
		t.Errorf("a marked Web save is not marked: %v %v", ok, err)
	}
	if _, err := s2.Web(Audience{}, "nope"); err == nil {
		t.Error("Web of an unknown id")
	}
	if !s2.AnyWeb([]string{plain.ID, web.ID}) {
		t.Error("AnyWeb missed the Web record")
	}
	if s2.AnyWeb([]string{plain.ID, marked.ID, "nope"}) || s2.AnyWeb(nil) {
		t.Error("AnyWeb without a Web record")
	}
}

// An edit of a trusted record's text by a screened run makes it Web; a marked record stays marked,
// never Web.
func TestUpdateWeb(t *testing.T) {
	s := newStore(newHome(t, "", ""))
	plain, err := s.Save(SaveOptions{Text: "Acme quotes need a manager's sign-off before sending.", Kind: KindFact, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	marked, err := s.Save(SaveOptions{Text: "An unverified note about Porto cabins on deck nine.", Kind: KindFact, Untrusted: true, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	// a screened run changes only a record saved from the web and not always shown, checked under
	// the store's lock
	if _, err := s.Update(Audience{}, plain.ID, Change{Text: ptr("Acme quotes need a manager's sign-off, per the fares page."), Web: true}, false); !errors.Is(err, ErrScreenedRecord) {
		t.Fatalf("a screened update of a trusted record: %v", err)
	}
	if err := s.DeleteAs(Audience{}, plain.ID, false, true); !errors.Is(err, ErrScreenedRecord) {
		t.Fatalf("a screened delete of a trusted record: %v", err)
	}
	web, err := s.Save(SaveOptions{Text: "The Acme fares page lists a Porto deposit of 20 percent.", Kind: KindFact, Web: true, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.Update(Audience{}, web.ID, Change{Text: ptr("The Acme fares page lists a Porto deposit of 25 percent."), Web: true}, false)
	if err != nil || !v.Web {
		t.Fatalf("a screened update of a web record = %+v, %v", v, err)
	}
	if ok, _ := s.Web(Audience{}, web.ID); !ok {
		t.Error("the screened edit lost its provenance")
	}
	if _, err := s.Update(Audience{}, marked.ID, Change{Text: ptr("An unverified note about Porto cabins, deck nine."), Web: true}, false); !errors.Is(err, ErrScreenedRecord) {
		t.Errorf("a screened update of a marked record: %v", err)
	}
}

// A near save names the similar record with its Web provenance.
func TestSimilarWeb(t *testing.T) {
	s := newStore(newHome(t, "", ""))
	web, err := s.Save(SaveOptions{Text: "Acme prefers balcony cabins on Mediterranean cruises.", Kind: KindPreference, Web: true})
	if err != nil || web.Status != StatusCreated {
		t.Fatalf("save = %+v, %v", web, err)
	}
	r, err := s.Save(SaveOptions{Text: "Acme prefers balcony cabins on cruises."})
	if err != nil || r.Status != StatusSimilar || len(r.Similar) != 1 || r.Similar[0].ID != web.ID || !r.Similar[0].Web {
		t.Fatalf("similar = %+v, %v", r, err)
	}
}

// BlockWeb is Block's block, and whether a recalled record is Web.
func TestRecallerBlockWeb(t *testing.T) {
	s := newStore(newHome(t, "", ""))
	if _, err := s.Save(SaveOptions{Text: "Acme prefers balcony cabins on Mediterranean cruises.", Kind: KindPreference, Web: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(SaveOptions{Text: "Quotes for Acme go out on Mondays with the fare sheet.", Kind: KindFact}); err != nil {
		t.Fatal(err)
	}
	rc := &Recaller{Store: s, Auto: true}
	block, web := rc.BlockWeb("s1", "Which balcony cabin does Acme want on the cruise?", false)
	if !strings.Contains(block, "balcony cabins") || !web {
		t.Fatalf("BlockWeb = %q, %v", block, web)
	}
	if got := rc.Block("s1", "Which balcony cabin does Acme want on the cruise?", false); got != block {
		t.Errorf("Block = %q, want BlockWeb's %q", got, block)
	}
	block, web = rc.BlockWeb("s1", "When do Acme quotes go out with the fare sheet?", false)
	if !strings.Contains(block, "Mondays") || strings.Contains(block, "balcony") || web {
		t.Errorf("BlockWeb (trusted record) = %q, %v", block, web)
	}
	if block, web := rc.BlockWeb("s1", "Which balcony cabin does Acme want on the cruise?", true); block != "" || web {
		t.Errorf("BlockWeb for a job with jobs off = %q, %v", block, web)
	}
	if block, web := (*Recaller)(nil).BlockWeb("s1", "anything", false); block != "" || web {
		t.Errorf("nil recaller = %q, %v", block, web)
	}
}

// NoWeb: a turn it names is recalled the trusted records only, so its recall never screens it.
func TestRecallerNoWeb(t *testing.T) {
	s := newStore(newHome(t, "", ""))
	if _, err := s.Save(SaveOptions{Text: "Acme prefers balcony cabins on Mediterranean cruises.", Kind: KindPreference, Web: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(SaveOptions{Text: "Acme pays its balcony cabins in two instalments.", Kind: KindFact}); err != nil {
		t.Fatal(err)
	}
	rc := &Recaller{Store: s, Auto: true, NoWeb: func(session string) bool { return session == "handoff" }}
	const ask = "Which balcony cabins does Acme want?"
	if block, web := rc.BlockWeb("chat", ask, false); !strings.Contains(block, "Mediterranean") || !web {
		t.Errorf("another turn = %q, %v", block, web)
	}
	if block, web := rc.BlockWeb("handoff", ask, false); strings.Contains(block, "Mediterranean") || !strings.Contains(block, "instalments") || web {
		t.Errorf("a hand-off = %q, %v", block, web)
	}
}
