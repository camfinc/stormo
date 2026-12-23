package messaging

import (
	"context"
	"fmt"
	"testing"
)

// MarkScreened records web content the entry screen passed without marking the run: ScreenedWhy
// keeps the first reason (an empty one gets the default), AuthorityWhy gives the mark first and the
// screened content otherwise, an approved action (WithEndorsed) sees neither, and without quarantine
// provenance it is refused.
func TestMarkScreened(t *testing.T) {
	ctx := WithQuarantine(context.Background(), func(string) error { return nil })
	if ScreenedWhy(ctx) != "" || AuthorityWhy(ctx) != "" {
		t.Fatal("a fresh run is screened")
	}
	if err := MarkScreened(ctx, "read an Acme fares page"); err != nil {
		t.Fatal(err)
	}
	if err := MarkScreened(ctx, "another read"); err != nil {
		t.Fatal(err)
	}
	if got := ScreenedWhy(ctx); got != "read an Acme fares page" {
		t.Errorf("ScreenedWhy = %q", got)
	}
	if UntrustedWhy(ctx) != "" {
		t.Error("a screened read marked the run")
	}
	if got := AuthorityWhy(ctx); got != "read an Acme fares page" {
		t.Errorf("AuthorityWhy (screened only) = %q", got)
	}
	if got := ScreenedWhy(WithEndorsed(ctx, "approval-1")); got != "" {
		t.Errorf("an approved action is screened: %q", got)
	}
	if err := MarkUntrusted(ctx, "an unverified author"); err != nil {
		t.Fatal(err)
	}
	if got := AuthorityWhy(ctx); got != "an unverified author" {
		t.Errorf("AuthorityWhy (marked) = %q, want the mark first", got)
	}

	fresh := WithQuarantine(context.Background(), func(string) error { return nil })
	if err := MarkScreened(fresh, ""); err != nil || ScreenedWhy(fresh) != ScreenedConversation {
		t.Errorf("empty reason: %v %q", err, ScreenedWhy(fresh))
	}
	if err := MarkScreened(context.Background(), "a read"); err == nil {
		t.Error("missing provenance accepted")
	}
	if ScreenedWhy(context.Background()) != "" {
		t.Error("no provenance is screened")
	}
}

// approvals.screened: plain: what the entry screen passed is ordinary content, so nothing is
// recorded, limited or screened on its way out; a mark still marks.
func TestPlainScreened(t *testing.T) {
	persisted := 0
	ctx := WithPlainScreened(WithQuarantine(context.Background(), func(string) error { return nil }))
	ctx = WithScreenedPersist(ctx, func(string) error { persisted++; return nil })
	if err := MarkScreened(ctx, "read an Acme fares page"); err != nil {
		t.Fatal(err)
	}
	if ScreenedWhy(ctx) != "" || AuthorityWhy(ctx) != "" || persisted != 0 {
		t.Errorf("screened %q, authority %q, persisted %d", ScreenedWhy(ctx), AuthorityWhy(ctx), persisted)
	}
	if err := ScreenOutbound(ctx, "a message", "Call +1 305 555 0142."); err != nil {
		t.Errorf("a send was held: %v", err)
	}
	if err := MarkUntrusted(ctx, "an unverified author"); err != nil {
		t.Fatal(err)
	}
	if UntrustedWhy(ctx) == "" || AuthorityWhy(ctx) == "" {
		t.Error("a mark was dropped")
	}
}

// WithScreenedPersist binds the durable record of a screened read: it is called with the reason, a
// failure is returned while the in-memory record stays set, a later WithQuarantine keeps the binding,
// and without one MarkScreened works in memory.
func TestWithScreenedPersist(t *testing.T) {
	if ctx := WithScreenedPersist(context.Background(), func(string) error { return nil }); ctx != context.Background() {
		t.Error("WithScreenedPersist without a quarantine changed ctx")
	}
	var persisted []string
	ctx := WithScreenedPersist(WithQuarantine(context.Background(), func(string) error { return nil }),
		func(why string) error { persisted = append(persisted, why); return nil })
	if err := MarkScreened(ctx, "read an Acme fares page"); err != nil {
		t.Fatal(err)
	}
	if len(persisted) != 1 || persisted[0] != "read an Acme fares page" {
		t.Errorf("persisted = %q", persisted)
	}
	child := WithQuarantine(ctx, func(string) error { return nil })
	if err := MarkScreened(child, "a second read"); err != nil || len(persisted) != 2 {
		t.Errorf("a child quarantine dropped the screened binding: %v %q", err, persisted)
	}

	failing := WithScreenedPersist(WithQuarantine(context.Background(), func(string) error { return nil }),
		func(string) error { return fmt.Errorf("disk failed") })
	if err := MarkScreened(failing, "a read"); err == nil {
		t.Error("persistence failure hidden")
	}
	if ScreenedWhy(failing) != "a read" {
		t.Error("a persistence failure dropped the in-memory record")
	}

	memory := WithQuarantine(context.Background(), func(string) error { return nil })
	if err := MarkScreened(memory, "a read"); err != nil || ScreenedWhy(memory) != "a read" {
		t.Errorf("in memory: %v %q", err, ScreenedWhy(memory))
	}
}

// ScreenOutbound passes a run that took no screened content in, a marked run (its mark's gates
// decide), an approved send and a send the screen passes; it asks a person for this send
// (HeldOutbound) when the screen holds it, gives no usable answer, or no screen is installed.
// ShareOutboundScreen carries the installed screen into another context.
func TestScreenOutbound(t *testing.T) {
	const what, text = "core tool whatsapp_send", "Acme fares moved: see the update."
	screened := func(verdict *Screen) context.Context {
		ctx := WithQuarantine(context.Background(), func(string) error { return nil })
		if verdict != nil {
			v := *verdict
			ctx = WithOutboundScreen(ctx, func(context.Context, string, string) Screen { return v })
		}
		_ = MarkScreened(ctx, "read an Acme fares page")
		return ctx
	}
	held := func(err error) bool {
		a, ok := AsApproval(err)
		return ok && a.Why == HeldOutbound && a.What == what
	}
	pass, hold, unknown := ScreenPass, ScreenHeld, ScreenUnknown

	if err := ScreenOutbound(WithQuarantine(context.Background(), func(string) error { return nil }), what, text); err != nil {
		t.Errorf("an unscreened run: %v", err)
	}
	// a mark beside screened web content does not end the screen (the mark's own gates come first
	// where they apply)
	marked := screened(&hold)
	_ = MarkUntrusted(marked, "an unverified author")
	if err := ScreenOutbound(marked, what, text); !held(err) {
		t.Errorf("a marked, screened run: %v", err)
	}
	if err := ScreenOutbound(WithEndorsed(screened(&hold), "approval-1"), what, text); err != nil {
		t.Errorf("an approved send: %v", err)
	}
	if err := ScreenOutbound(screened(&pass), what, text); err != nil {
		t.Errorf("a passed send: %v", err)
	}
	for name, v := range map[string]*Screen{"held": &hold, "unknown": &unknown, "no screen": nil} {
		if err := ScreenOutbound(screened(v), what, text); !held(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	var got string
	from := WithOutboundScreen(context.Background(), func(_ context.Context, _, text string) Screen { got = text; return ScreenPass })
	ctx := ShareOutboundScreen(screened(nil), from)
	if err := ScreenOutbound(ctx, what, text); err != nil || got != text {
		t.Errorf("shared screen: %v (saw %q)", err, got)
	}
	if ctx := ShareOutboundScreen(screened(nil), context.Background()); !held(ScreenOutbound(ctx, what, text)) {
		t.Error("sharing from a context with no screen installed one")
	}
}

// IsScreenedMark recognises a screened run's provenance (ScreenedMarkPrefix, surrounding space
// allowed), never a mark.
func TestIsScreenedMark(t *testing.T) {
	if !IsScreenedMark(ScreenedMarkPrefix+"read an Acme fares page") || !IsScreenedMark("  "+ScreenedMarkPrefix+"x") {
		t.Error("a screened provenance not recognised")
	}
	for _, why := range []string{"", "read a web page (web_extract)", "an unverified author: " + ScreenedMarkPrefix} {
		if IsScreenedMark(why) {
			t.Errorf("IsScreenedMark(%q)", why)
		}
	}
}
