package loop

import (
	"context"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
)

// A turn with Options.Screened (a handler's notes made from screened web content) stores its input
// row with Screened, and records the conversation as screened, not marked; a plain turn's input row
// is not Screened. A run that brings screened web content with it (its context: a recheck's job)
// records it on the conversation too.
func TestScreenedTurnStoresScreenedInput(t *testing.T) {
	inputRow := func(a *Agent, input string) (bool, bool) {
		t.Helper()
		rows, err := a.Store.Messages("s1")
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Role == "user" && r.Content == input {
				return true, r.Screened
			}
		}
		return false, false
	}

	a := screenedAgent(t, "Noted.", false)
	const notes = "Ana asks about the Acme ferry. [notes from a record saved from the web]"
	if _, err := a.Run(context.Background(), "s1", notes, Options{Screened: "a record saved from the web"}); err != nil {
		t.Fatal(err)
	}
	if found, screened := inputRow(a, notes); !found || !screened {
		t.Errorf("the screened turn's input row: found %v, screened %v", found, screened)
	}
	if a.Store.Screened("s1") == "" || a.Store.Untrusted("s1") {
		t.Errorf("the conversation: screened %q, marked %v", a.Store.Screened("s1"), a.Store.Untrusted("s1"))
	}

	b := screenedAgent(t, "Noted.", false)
	const plain = "When does the Acme ferry leave?"
	if _, err := b.Run(context.Background(), "s1", plain, Options{}); err != nil {
		t.Fatal(err)
	}
	if found, screened := inputRow(b, plain); !found || screened {
		t.Errorf("a plain turn's input row: found %v, screened %v", found, screened)
	}
	if b.Store.Screened("s1") != "" {
		t.Errorf("a plain turn screened the conversation: %q", b.Store.Screened("s1"))
	}

	c := screenedAgent(t, "Noted.", false)
	ctx := messaging.WithQuarantine(context.Background(), nil)
	if err := messaging.MarkScreened(ctx, "read a page about Acme ferries"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Run(ctx, "s1", "Check whether the Acme sale opened.", Options{}); err != nil {
		t.Fatal(err)
	}
	if c.Store.Screened("s1") == "" || c.Store.Untrusted("s1") {
		t.Errorf("a run screened by its context: conversation screened %q, marked %v", c.Store.Screened("s1"), c.Store.Untrusted("s1"))
	}
}
