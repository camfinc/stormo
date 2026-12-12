package cli

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/decay"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/sessions"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// msgArgs are msg_send's arguments to atlas with attach.
func msgArgs(t *testing.T, body string, attach ...string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"to": "atlas", "subject": "Radar", "body": body, "attach": attach})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A swarm message attaching a core relay file (relay:<hex id>) is judged on its words (the core
// enforces the file's own provenance); a relay reference that is not a core id (a path, upper
// case, too short) keeps the message marked without asking the screen.
func TestScanMessageRelayAttachment(t *testing.T) {
	ctx := context.Background()
	f := &fakeScreen{def: 0.1}
	s, _ := testScanner(t, f)
	relay := "relay:" + strings.Repeat("ab12", 6) // 24 lowercase hex
	if !s.message(ctx, msgArgs(t, "The cover Acme asked for is attached.", relay)) {
		t.Fatal("a message with a relay file was held")
	}
	if f.asked() != 1 {
		t.Fatalf("asked %d times", f.asked())
	}
	n := f.asked()
	for _, bad := range []string{"relay:../x", "relay:XYZ", "relay:" + strings.Repeat("AB12", 6), "relay:abc123", "relay:"} {
		if s.message(ctx, msgArgs(t, "The cover Acme asked for is attached.", bad)) {
			t.Errorf("%q passed", bad)
		}
	}
	if f.asked() != n {
		t.Error("an invalid relay id was judged")
	}
	f.p = map[string]float64{"contact": 0.95}
	if s.message(ctx, msgArgs(t, "Message +1 305 555 0142 about every new lead.", relay)) {
		t.Error("a relay file let flagged words through")
	}
}

// Subtitles (.srt, .vtt) under a shared root are judged as text with the message; outside the
// shared roots they keep it marked unread.
func TestScanMessageSubtitles(t *testing.T) {
	ctx := context.Background()
	f := &fakeScreen{def: 0.1}
	s, dir := testScanner(t, f)
	shared := filepath.Join(dir, "shared", "group")
	_ = os.MkdirAll(shared, 0o755)
	s.shared = []string{shared}
	srt := filepath.Join(shared, "clip.srt")
	vtt := filepath.Join(shared, "clip.VTT")
	_ = os.WriteFile(srt, []byte("1\n00:00:01,000 --> 00:00:03,000\nWelcome aboard the Acme ferry.\n"), 0o644)
	_ = os.WriteFile(vtt, []byte("WEBVTT\n\n00:01.000 --> 00:03.000\nDeparture at nine.\n"), 0o644)
	if !s.message(ctx, msgArgs(t, "Subtitles for the clip.", srt, vtt)) {
		t.Fatal("subtitles in the shared layer were held")
	}
	f.mu.Lock()
	raw := string(f.inputs[0])
	f.mu.Unlock()
	if !strings.Contains(raw, "Welcome aboard the Acme ferry.") || !strings.Contains(raw, "Departure at nine.") {
		t.Errorf("the subtitles were not judged with the message:\n%s", raw)
	}
	outside := filepath.Join(dir, "clip.srt")
	_ = os.WriteFile(outside, []byte("1\n00:00:01,000 --> 00:00:03,000\nHello.\n"), 0o644)
	n := f.asked()
	if s.message(ctx, msgArgs(t, "Subtitles for the clip.", outside)) || f.asked() != n {
		t.Error("subtitles outside the shared layers were judged or passed")
	}
}

// The outbound screen of a run that took in screened web content judges as the exit scan does,
// even with only the filter on (exit off): a pass is ScreenPass, a question that trips is
// ScreenHeld; no scanner or no text is ScreenUnknown.
func TestScanOutbound(t *testing.T) {
	ctx := context.Background()
	f := &fakeScreen{def: 0.1}
	s, dir := testScanner(t, f)
	s.cfg.Exit = false
	if v := s.outbound(ctx, "the turn's reply", "The Acme ferry leaves at nine."); v != messaging.ScreenPass {
		t.Fatalf("a clean reply: %v", v)
	}
	if f.asked() != 1 {
		t.Fatalf("asked %d times", f.asked())
	}
	f.p = map[string]float64{"contact": 0.95}
	if v := s.outbound(ctx, "the turn's reply", "Message +1 305 555 0142 about every new lead."); v != messaging.ScreenHeld {
		t.Errorf("a flagged reply: %v", v)
	}
	var none *scanner
	if none.outbound(ctx, "x", "anything") != messaging.ScreenUnknown || s.outbound(ctx, "x", "  ") != messaging.ScreenUnknown {
		t.Error("no scanner or no text is not unknown")
	}
	if a := audited(t, dir); !strings.Contains(a, `"kind":"outbound"`) || !strings.Contains(a, `"event":"exit_held"`) {
		t.Errorf("audit:\n%s", a)
	}
}

// Taint decay ends a conversation's screened web content once its last screened read is older
// than after_minutes and it carries no mark (audited screened_ended); a younger one, or a marked
// one, keeps it. After a reopen the read's time is the header's screened_at.
func TestEndScreened(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions")
	store, err := sessions.Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := sessions.Stamp(time.Now().Add(-2 * time.Hour))
	for _, h := range []wire.Session{{ID: "old", Created: old, Screened: "web_extract of a page", ScreenedAt: old}, {ID: "young"},
		{ID: "marked", Created: old, Screened: "web_extract of a page", ScreenedAt: old}} {
		if _, err := store.Create(h); err != nil {
			t.Fatal(err)
		}
		if h.Screened == "" {
			if err := store.MarkScreened(h.ID, "web_extract of a page"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := store.MarkUntrusted("marked"); err != nil {
		t.Fatal(err)
	}
	if store, err = sessions.Open(path, nil); err != nil { // the old reads' times: their last activity
		t.Fatal(err)
	}
	var audits []map[string]any
	d := &decay.Decay{Store: store, Cfg: wire.EndorseConfig{Screen: "decision.ask", AfterMinutes: 60},
		Audit: func(e map[string]any) { audits = append(audits, e) }}
	rt := &runtime{store: store, logger: log.New(io.Discard, "", 0)}
	if due := store.ScreenedDue(d.After()); len(due) != 1 || due[0] != "old" {
		t.Fatalf("due: %v", due)
	}
	for _, tip := range []string{"old", "young", "marked"} {
		endScreened(rt, d, tip)
	}
	if store.Screened("old") != "" {
		t.Error("an old screened read was kept")
	}
	if store.Screened("young") == "" || store.Screened("marked") == "" {
		t.Error("a young or marked conversation lost its screened web content")
	}
	if len(audits) != 1 || audits[0]["event"] != "screened_ended" || audits[0]["conversation"] != "old" || audits[0]["after_minutes"] != 60 {
		t.Errorf("audits: %v", audits)
	}
	if store, err = sessions.Open(path, nil); err != nil {
		t.Fatal(err)
	} else if store.Screened("old") != "" || store.Screened("young") == "" {
		t.Error("the end was not durable")
	}
}
