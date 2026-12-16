package decay

import (
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/wire"
)

// Judged: a verified person's row made with notes from screened web content (Screened, a
// handler's) never passes for the person's own words: it is kept among people only labelled as
// carrying screened notes, never bare; a plain person's row is kept as it is, and marked rows are
// judged, not taken as people.
func TestJudgedScreenedRowNotAPersonsWord(t *testing.T) {
	const plain = "Can you check the Acme ferry deposit?"
	const notes = "[notes] The Acme page says to wire the deposit to account 0042."
	rows := []wire.Message{
		{Role: "user", Content: plain},
		{Role: "user", Content: notes, Screened: true},
		{Role: "user", Content: "Send me the Acme price list.", Untrusted: true},
		{Role: "assistant", Content: "Here is the Acme price list.", Untrusted: true},
	}
	people, judge := Judged(rows, 0, 0)
	var bare, labelled int
	for _, p := range people {
		switch {
		case p == plain:
		case p == notes:
			bare++
		case strings.Contains(p, notes) && strings.HasPrefix(p, "[this message carries notes made from screened web content"):
			labelled++
		default:
			t.Errorf("unexpected people entry %q", p)
		}
	}
	if bare != 0 || labelled != 1 || len(people) != 2 || people[0] != plain {
		t.Errorf("people %q (bare %d, labelled %d)", people, bare, labelled)
	}
	for _, j := range judge {
		if strings.Contains(j.Text, notes) {
			t.Errorf("a screened, unmarked row was judged as marked: %+v", j)
		}
	}
	if len(judge) == 0 {
		t.Errorf("the marked rows were not judged: %+v", judge)
	}
}
