package sessions

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/wire"
)

const screenedWhy = "read the answer of capability job browser.fetch (web content the screen passed)"

// manual is a clock the test moves by hand.
func manual(s *Store) func(time.Duration) {
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return at }
	return func(d time.Duration) { at = at.Add(d) }
}

// A web read the entry screen passed is recorded on the conversation as screened web content, not
// as a mark: the first reason stays, an empty reason gets the default one, an unknown conversation
// is refused, and the header keeps it across a reopen of the store.
func TestMarkScreened(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	s := open(t, dir)
	id := "slack-C0DEV00001-2.1"
	if _, err := s.Create(wire.Session{ID: id, Source: "slack"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(id, wire.Message{Role: "user", Content: "What does the Acme fares page say today?"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Screened(id); got != "" {
		t.Fatalf("a fresh conversation is screened: %q", got)
	}
	if err := s.MarkScreened(id, screenedWhy); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkScreened(id, "another read"); err != nil {
		t.Fatal(err)
	}
	if got := s.Screened(id); got != screenedWhy {
		t.Errorf("Screened = %q, want the first reason", got)
	}
	if s.Untrusted(id) {
		t.Error("a screened read marked the conversation")
	}
	if h, _ := s.Get(id); h.Screened != screenedWhy || h.Untrusted {
		t.Errorf("header = %+v", h)
	}
	if err := s.MarkScreened("slack-C0DEV00001-9.9", screenedWhy); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown conversation: %v", err)
	}
	if got := s.Screened("slack-C0DEV00001-9.9"); got != "" {
		t.Errorf("unknown conversation is screened: %q", got)
	}

	other := "slack-C0DEV00001-3.1"
	if _, err := s.Create(wire.Session{ID: other, Source: "slack"}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkScreened(other, ""); err != nil {
		t.Fatal(err)
	}
	if got := s.Screened(other); got == "" {
		t.Error("an empty reason left the conversation unscreened")
	}

	s2 := open(t, dir)
	if got := s2.Screened(id); got != screenedWhy {
		t.Errorf("after a reopen Screened = %q", got)
	}
	if s2.Untrusted(id) {
		t.Error("after a reopen the conversation is marked")
	}
}

// A screened read counts as new input for an approval's trust part: a point taken before it is
// refused (ErrTrustMoved) and the conversation stays marked; a point taken after it endorses, and a
// person's endorsement also ends the screened web content (TrustAt and Trust alike).
func TestScreenedMovesTheTrustPoint(t *testing.T) {
	s := open(t, t.TempDir())
	id := "slack-C0DEV00001-4.1"
	if _, err := s.Create(wire.Session{ID: id, Source: "slack"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTaint(id, wire.Taint{Why: "an unverified author", Users: []string{"U0MALLORY1"}}); err != nil {
		t.Fatal(err)
	}
	p, ok := s.Point(id)
	if !ok {
		t.Fatal("no point")
	}
	if err := s.MarkScreened(id, screenedWhy); err != nil {
		t.Fatal(err)
	}
	if err := s.TrustAt(id, "U0OWNER001", p); !errors.Is(err, ErrTrustMoved) || !s.Untrusted(id) {
		t.Fatalf("trust past a screened read: %v (untrusted %v)", err, s.Untrusted(id))
	}
	p, _ = s.Point(id)
	if err := s.TrustAt(id, "U0OWNER001", p); err != nil || s.Untrusted(id) {
		t.Fatalf("trust at the request: %v (untrusted %v)", err, s.Untrusted(id))
	}
	if got := s.Screened(id); got != "" {
		t.Errorf("a person's TrustAt kept Screened: %q", got)
	}

	if err := s.MarkScreened(id, screenedWhy); err != nil {
		t.Fatal(err)
	}
	if err := s.Trust(id, "U0OWNER001"); err != nil {
		t.Fatal(err)
	}
	if got := s.Screened(id); got != "" {
		t.Errorf("a person's Trust kept Screened: %q", got)
	}
	if h, _ := s.Get(id); h.Screened != "" {
		t.Errorf("header after Trust = %+v", h)
	}
}

// Taint decay's endorsement (TrustScreened) lifts the mark but keeps the screened web content: a
// screen's pass never stands for a person's authority.
func TestTrustScreenedKeepsScreened(t *testing.T) {
	s := open(t, t.TempDir())
	id := "slack-C0DEV00001-5.1"
	if _, err := s.Create(wire.Session{ID: id, Source: "slack"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(id, wire.Message{Role: "user", Content: "hola"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTaint(id, wire.Taint{Why: "read a web page (web_extract)"}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkScreened(id, screenedWhy); err != nil {
		t.Fatal(err)
	}
	since, _ := s.MarkedSince(id)
	p, _ := s.Point(id)
	rows, _ := s.Messages(id)
	if err := s.TrustScreened(id, "screen:decision.ask", p, len(rows), since); err != nil {
		t.Fatal(err)
	}
	if s.Untrusted(id) {
		t.Error("taint decay left the conversation marked")
	}
	if got := s.Screened(id); got != screenedWhy {
		t.Errorf("taint decay ended Screened: %q", got)
	}
}

// ScreenedDue lists live, unmarked screened conversations whose last screened read is old enough;
// EndScreened ends their screened web content then, refuses (false) before the wait elapsed or
// while the conversation is marked, and a new screened read restarts the wait. The end survives a
// reopen of the store.
func TestScreenedDueAndEndScreened(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	s := open(t, dir)
	advance := manual(s)
	quiet, marked, busy := "slack-C0DEV00001-6.1", "slack-C0DEV00001-6.2", "slack-C0DEV00001-6.3"
	for _, id := range []string{quiet, marked, busy} {
		if _, err := s.Create(wire.Session{ID: id, Source: "slack"}); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkScreened(id, screenedWhy); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddTaint(marked, wire.Taint{Why: "an unverified author", Users: []string{"U0MALLORY1"}}); err != nil {
		t.Fatal(err)
	}
	if due := s.ScreenedDue(time.Hour); len(due) != 0 {
		t.Errorf("due before the wait: %v", due)
	}
	if ok, err := s.EndScreened(quiet, time.Hour); ok || err != nil {
		t.Errorf("ended before the wait: %v %v", ok, err)
	}
	advance(50 * time.Minute)
	if err := s.MarkScreened(busy, "a later read"); err != nil {
		t.Fatal(err)
	}
	advance(20 * time.Minute)
	if due := s.ScreenedDue(time.Hour); len(due) != 1 || due[0] != quiet {
		t.Fatalf("due = %v, want only %s", due, quiet)
	}
	if ok, err := s.EndScreened(marked, time.Hour); ok || err != nil || s.Screened(marked) == "" {
		t.Errorf("a marked conversation's screened content ended: %v %v", ok, err)
	}
	if ok, err := s.EndScreened(busy, time.Hour); ok || err != nil || s.Screened(busy) == "" {
		t.Errorf("ended though a later read restarted the wait: %v %v", ok, err)
	}
	if ok, err := s.EndScreened(quiet, time.Hour); !ok || err != nil {
		t.Fatalf("EndScreened = %v %v", ok, err)
	}
	if got := s.Screened(quiet); got != "" {
		t.Errorf("Screened after the end = %q", got)
	}
	if ok, err := s.EndScreened(quiet, time.Hour); ok || err != nil {
		t.Errorf("ended twice: %v %v", ok, err)
	}
	if due := s.ScreenedDue(time.Hour); len(due) != 0 {
		t.Errorf("due after the end: %v", due)
	}
	if _, err := s.EndScreened("slack-C0DEV00001-9.9", time.Hour); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown conversation: %v", err)
	}
	s2 := open(t, dir)
	if got := s2.Screened(quiet); got != "" {
		t.Errorf("the end was lost at a reopen: %q", got)
	}
	if got := s2.Screened(busy); got == "" {
		t.Error("a reopen lost a screened conversation")
	}
}

// A compaction carries the screened web content into the continuation, which stays unmarked.
func TestCompactionCarriesScreened(t *testing.T) {
	s := open(t, t.TempDir())
	id := "slack-C0DEV00001-7.1"
	if _, err := s.Create(wire.Session{ID: id, Source: "slack"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(id, wire.Message{Role: "user", Content: "Summarise the Acme fares page."}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkScreened(id, screenedWhy); err != nil {
		t.Fatal(err)
	}
	child, err := s.CompactMarked(id, "summary", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Screened(child); got != screenedWhy {
		t.Errorf("Screened(child) = %q", got)
	}
	if h, _ := s.Get(child); h.Screened != screenedWhy || h.Untrusted {
		t.Errorf("child header = %+v", h)
	}
}

// Taint decay ends a compacted continuation's screened web content once its last screened read is
// old enough, as it does the session it continues.
func TestCompactedScreenedComesDue(t *testing.T) {
	s := open(t, t.TempDir())
	advance := manual(s)
	id := "slack-C0DEV00001-8.1"
	if _, err := s.Create(wire.Session{ID: id, Source: "slack"}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkScreened(id, screenedWhy); err != nil {
		t.Fatal(err)
	}
	child, err := s.CompactMarked(id, "summary", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	advance(2 * time.Hour)
	if due := s.ScreenedDue(time.Hour); len(due) != 1 || due[0] != child {
		t.Fatalf("due = %v, want %s", due, child)
	}
	if ok, err := s.EndScreened(child, time.Hour); !ok || err != nil {
		t.Fatalf("EndScreened(child) = %v %v", ok, err)
	}
	if got := s.Screened(child); got != "" {
		t.Errorf("Screened(child) after the end = %q", got)
	}
}

// approvals.screened: plain: a conversation recorded as screened before it is an ordinary one (its
// learning is kept again), and nothing new is recorded; a mark still refuses.
func TestPlainScreenedStore(t *testing.T) {
	s := open(t, t.TempDir())
	id := "slack-C0DEV00001-7.1"
	if _, err := s.Create(wire.Session{ID: id, Source: "slack"}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkScreened(id, "a page"); err != nil {
		t.Fatal(err)
	}
	kept := func() error { return s.WithTrusted(id, func() error { return nil }) }
	if kept() == nil {
		t.Fatal("a screened conversation kept learning")
	}
	s.PlainScreened = true
	if s.Screened(id) != "" || kept() != nil {
		t.Errorf("plain: screened %q, learning %v", s.Screened(id), kept())
	}
	if err := s.MarkUntrusted(id); err != nil {
		t.Fatal(err)
	}
	if kept() == nil {
		t.Error("a marked conversation kept learning under plain")
	}
}
