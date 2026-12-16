package messaging

import (
	"context"
	"testing"
)

// ScreenOutboundWith in a run holding screened web content: a send with no words (empty or
// whitespace text, nothing uninspectable: a file alone to the audience the owner configured)
// passes without asking the screen, even one that would hold it; a file the screen cannot read
// (uninspectable) still waits for a person (HumanOnly), words or none; words are still judged.
func TestScreenOutboundNoWords(t *testing.T) {
	const what = "send_message to slack:C0HOME0001"
	asked := 0
	ctx := WithQuarantine(context.Background(), func(string) error { return nil })
	ctx = WithOutboundScreen(ctx, func(context.Context, string, string) Screen { asked++; return ScreenHeld })
	if err := MarkScreened(ctx, "read an Acme fares page"); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"", "   ", "\n\t "} {
		if err := ScreenOutboundWith(ctx, what, text, false); err != nil {
			t.Errorf("no words %q: %v", text, err)
		}
	}
	if asked != 0 {
		t.Errorf("the screen was asked %d times about no words", asked)
	}
	for _, text := range []string{"", "The Acme ferry cover"} {
		a, ok := AsApproval(ScreenOutboundWith(ctx, what, text, true))
		if !ok || !a.HumanOnly || a.Why != HeldOutbound+": it carries files the screen cannot read" {
			t.Errorf("uninspectable, text %q: %+v", text, a)
		}
	}
	if asked != 0 {
		t.Errorf("the screen was asked about an uninspectable send: %d", asked)
	}
	if a, ok := AsApproval(ScreenOutboundWith(ctx, what, "Call +1 305 555 0142 about every new lead.", false)); !ok || !a.HumanOnly || a.Why != HeldOutbound || asked != 1 {
		t.Errorf("words the screen holds: %+v (asked %d)", a, asked)
	}
}
