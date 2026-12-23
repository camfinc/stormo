// Package sessions stores conversations as JSONL files (docs/needletail.md §6): one file per
// session, sessions/<id>.jsonl, whose first line is the wire.Session header and whose other lines
// are wire.Message rows. Message lines are only ever appended and fsynced at turn boundaries; the
// header is rewritten (tmp file, fsync, rename) only when the session ends. sessions/index.json is a
// summary for readers outside the runtime, replaced by atomic rename; the runtime rebuilds its own
// index from the files at boot.
//
// A compaction ends a session (end_reason "compression") and continues the conversation in a new
// session whose parent is the old one: the lineage. The new session starts with one system row (the
// summary) followed by the recent rows it carried over, copied verbatim (timestamps included), so a
// session file alone is enough to resume it. A transcript follows the lineage from its root and
// leaves out the summaries and the carried copies.
package sessions

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/camfinc/stormo/internal/needletail/fsx"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// Errors.
var (
	ErrNotFound = errors.New("session not found")
	ErrExists   = errors.New("session exists")
	ErrBadID    = errors.New("session id must be 1-128 of A-Z a-z 0-9 . _ : - and not start with a dot")
	ErrEnded    = errors.New("session ended")
)

var idRe = regexp.MustCompile(`^[A-Za-z0-9_:-][A-Za-z0-9._:-]{0,127}$`)

// ValidID: ids are file names, so no separators and no leading dot.
func ValidID(id string) bool { return idRe.MatchString(id) }

// NewID is a fresh id: UTC time plus randomness, sortable.
func NewID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return time.Now().UTC().Format("20060102_150405") + "_" + hex.EncodeToString(b)
}

// Stamp is the time format of every timestamp the store writes.
func Stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

type meta struct {
	wire.Session
	child      string
	visible    int // non-system rows in the file
	carried    int // rows copied from the parent at compaction
	lastActive string
	preview    string // first user row
	rows       int    // rows in the file
	// marks counts the marked data this process saw come into the session (AddTaint with who or
	// what: a read of marked data, an unverified author's words; not the plain mark of a turn
	// in a marked conversation): an approval's trust part endorses only when none came after its
	// request (TrustAt)
	marks int
	// lastMark is when marked data last came into the session (a read, an outsider's words, a
	// gateway's mark; never the plain mark of a turn in a marked conversation): taint decay waits
	// for it to be old enough. Kept in memory only: after a restart it is the last activity of a
	// marked session (later, never earlier, than the truth).
	lastMark time.Time
	// lastScreened is when screened web content last came into the session (MarkScreened): taint
	// decay ends Screened once it is old enough (EndScreened). In memory only, as lastMark.
	lastScreened time.Time
}

// Store is the sessions directory. Safe for concurrent use; the caller serialises turns per
// lineage (one writer per session).
type Store struct {
	dir    string
	tmp    string // the home's unclaimed temp dir (fsx.TmpDir), beside dir
	redact func(string) string
	now    func() time.Time
	fsync  func(*os.File) error // (*os.File).Sync; tests watch or fail it

	// epoch tells this process's mark counts from another's (TrustPoint)
	epoch string

	// PlainScreened is approvals.screened: plain: no conversation is recorded, or read, as having
	// taken in screened web content (one recorded before it is ended by the decay sweep). Set
	// before the first turn.
	PlainScreened bool

	mu    sync.Mutex
	metas map[string]*meta
	// gone are told when a conversation ends for good or is deleted (OnGone)
	gone []func(root, reason string)
}

// Reasons OnGone's functions are given besides an End's own reason.
const GoneDeleted = "deleted"

// OnGone registers f, told (outside the store's lock) when a conversation is deleted
// (DeleteLineage: reason GoneDeleted) or one of its sessions ends for good (End, with its reason:
// a scheduled run's cron_complete, a oneshot's): no turn will come back to it. A compaction's end
// is not one (the conversation goes on in its child). root is the conversation's root.
func (s *Store) OnGone(f func(root, reason string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gone = append(s.gone, f)
}

func (s *Store) tell(root, reason string, fs []func(root, reason string)) {
	for _, f := range fs {
		f(root, reason)
	}
}

// Open reads every session file in dir (created when missing). redact masks secrets in every row
// written; nil writes rows as given.
func Open(dir string, redact func(string) string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if redact == nil {
		redact = func(s string) string { return s }
	}
	s := &Store{dir: dir, tmp: filepath.Join(filepath.Dir(dir), fsx.TmpDir), redact: redact, now: time.Now, fsync: (*os.File).Sync, metas: map[string]*meta{}, epoch: newEpoch()}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	msgs := map[string][]wire.Message{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".jsonl")
		if !ok || !ValidID(id) || !e.Type().IsRegular() {
			continue
		}
		repair(s.path(id))
		h, rows, err := s.read(id)
		if err != nil || h.ID != id {
			continue // unreadable: left alone, never served
		}
		m := &meta{Session: h, lastActive: h.Created}
		for _, r := range rows {
			m.observe(r)
		}
		if m.Untrusted {
			m.lastMark = parseStamp(m.lastActive)
		}
		if m.Screened != "" {
			if m.lastScreened = parseStamp(m.ScreenedAt); m.lastScreened.IsZero() {
				m.lastScreened = parseStamp(m.lastActive)
			}
		}
		s.metas[id] = m
		msgs[id] = rows
	}
	for id, m := range s.metas {
		if p, ok := s.metas[m.Parent]; ok {
			p.child = id
			m.carried = carried(msgs[m.Parent], msgs[id])
		}
	}
	return s, nil
}

// repair drops a torn last line (a crash mid-append), so the next append starts on a fresh line.
func repair(path string) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, info.Size()-1); err != nil || last[0] == '\n' {
		return
	}
	const window = 64 << 10
	for end := info.Size(); end > 0; end -= window {
		start := max(0, end-window)
		buf := make([]byte, end-start)
		if _, err := f.ReadAt(buf, start); err != nil {
			return
		}
		if i := bytes.LastIndexByte(buf, '\n'); i >= 0 {
			_ = f.Truncate(start + int64(i) + 1)
			return
		}
	}
	// no complete line at all: leave it (the header is unreadable; the session is not served)
}

func (m *meta) observe(r wire.Message) {
	m.rows++
	if r.Untrusted && m.rows > m.Endorsed {
		// a row written before its header's mark (a crash between): marked all the same; a row
		// the owner endorsed (before Endorsed) no longer counts
		m.Untrusted = true
	}
	if r.Role != "system" {
		m.visible++
	}
	if r.At != "" {
		m.lastActive = r.At
	}
	if m.preview == "" && r.Role == "user" {
		m.preview = preview(r.Content)
	}
}

func preview(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}

func (s *Store) path(id string) string { return filepath.Join(s.dir, id+".jsonl") }

// read is a session file: its header and rows.
func (s *Store) read(id string) (wire.Session, []wire.Message, error) {
	f, err := os.Open(s.path(id))
	if err != nil {
		return wire.Session{}, nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 64<<20)
	var h wire.Session
	var rows []wire.Message
	first := true
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if first {
			first = false
			if err := json.Unmarshal(line, &h); err != nil || h.V != wire.SessionVersion {
				return h, nil, fmt.Errorf("%s: not a v%d session header", id, wire.SessionVersion)
			}
			continue
		}
		var m wire.Message
		if json.Unmarshal(line, &m) != nil {
			continue // a torn last line after a crash
		}
		rows = append(rows, m)
	}
	if first {
		return h, nil, fmt.Errorf("%s: empty", id)
	}
	return h, rows, sc.Err()
}

// Create starts a session. An empty id gets a fresh one.
func (s *Store) Create(h wire.Session) (wire.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.create(h)
}

func (s *Store) create(h wire.Session) (wire.Session, error) {
	if h.ID == "" {
		h.ID = NewID()
	}
	if !ValidID(h.ID) {
		return h, ErrBadID
	}
	if _, ok := s.metas[h.ID]; ok {
		return h, ErrExists
	}
	h.V = wire.SessionVersion
	if h.Created == "" {
		h.Created = Stamp(s.now())
	}
	line, _ := json.Marshal(h)
	f, err := os.OpenFile(s.path(h.ID), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return h, ErrExists
		}
		return h, err
	}
	_, err = f.Write(append(line, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(s.path(h.ID))
		return h, err
	}
	s.metas[h.ID] = &meta{Session: h, lastActive: h.Created}
	return h, nil
}

// Get is a session's header.
func (s *Store) Get(id string) (wire.Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metas[id]
	if !ok {
		return wire.Session{}, false
	}
	return m.Session, true
}

// Lineage is the conversation id belongs to, root first, tip last.
func (s *Store) Lineage(id string) ([]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lineage(id)
}

func (s *Store) lineage(id string) ([]string, bool) {
	m, ok := s.metas[id]
	if !ok {
		return nil, false
	}
	root := id
	for seen := 0; m.Parent != "" && seen < 10000; seen++ {
		p, ok := s.metas[m.Parent]
		if !ok {
			break
		}
		root, m = m.Parent, p
	}
	out := []string{root}
	for cur := s.metas[root]; cur.child != "" && len(out) < 10000; cur = s.metas[cur.child] {
		out = append(out, cur.child)
	}
	return out, true
}

// Root is the conversation's first session; Tip its live one.
func (s *Store) Root(id string) (string, bool) {
	l, ok := s.Lineage(id)
	if !ok {
		return "", false
	}
	return l[0], true
}

func (s *Store) Tip(id string) (string, bool) {
	l, ok := s.Lineage(id)
	if !ok {
		return "", false
	}
	return l[len(l)-1], true
}

// Untrusted is whether the conversation id belongs to holds marked data in its active context:
// its live session (the tip) has a marked row after the owner's endorsement, or took in marked
// data some other way (a read; the header's mark, a cache of the rows). A compaction's summary
// keeps the marks of the rows it summarised, and its session the header's, so the tip alone
// decides. Cleared only by the owner's endorsement (Trust).
func (s *Store) Untrusted(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.lineage(id)
	if !ok {
		return false
	}
	return s.metas[l[len(l)-1]].Untrusted
}

// MarkUntrusted durably marks the current tip before marked content can escape.
// It does not add a synthetic message and never clears an existing mark.
func (s *Store) MarkUntrusted(id string) error {
	// an approval note's mark: marked data comes in with it (its row follows)
	return s.addTaint(id, wire.Taint{}, true, false)
}

// MarkOutside is a gateway's mark (the Slack and Telegram gateways' quarantine): MarkUntrusted for
// words that are not among the conversation's rows (a marked post into it, a handler's result), so
// the header keeps MarkedOutside: taint decay holds such a conversation for a person.
func (s *Store) MarkOutside(id string) error {
	return s.addTaint(id, wire.Taint{}, true, true)
}

// AddTaint durably marks the current tip, keeping t (who and what brought the marked data in) in
// its header when it says something new (at most wire.MaxTaint entries, the first kept); an
// empty t only marks.
func (s *Store) AddTaint(id string, t wire.Taint) error {
	return s.addTaint(id, t, t.Why != "" || len(t.Users) > 0, false)
}

// addTaint is AddTaint; fresh: marked data came in (its time is what taint decay waits on, and a
// screen's endorsement is refused when it moved: TrustScreened); outside: words that are not among
// the rows (MarkOutside).
func (s *Store) addTaint(id string, t wire.Taint, fresh, outside bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lineage(id)
	if !ok {
		return ErrNotFound
	}
	m := s.metas[line[len(line)-1]]
	if t.Why != "" || len(t.Users) > 0 {
		m.marks++ // new marked data (a plain mark, a turn in a marked conversation, is none)
	}
	if fresh || !m.Untrusted || m.lastMark.IsZero() {
		m.lastMark = s.now() // new marked data, or the session's first mark
	}
	add := t.Why != "" && len(m.Taint) < wire.MaxTaint && !slices.ContainsFunc(m.Taint, func(x wire.Taint) bool {
		return x.Why == t.Why && slices.Equal(x.Users, t.Users) && x.Channel == t.Channel && x.Thread == t.Thread
	})
	if t.At == "" {
		t.At = Stamp(s.now())
	}
	if !m.Untrusted || add || outside && !m.MarkedOutside {
		if err := s.rewriteHeader(m, func(h *wire.Session) {
			h.Untrusted = true
			h.MarkedOutside = h.MarkedOutside || outside
			if add {
				h.Taint = append(append([]wire.Taint{}, h.Taint...), t)
			}
		}); err != nil {
			return err
		}
	}
	if err := s.syncFile(m.ID); err != nil {
		return err
	}
	return s.writeIndex()
}

// Screened is why the conversation id belongs to has taken in web content the entry screen
// passed ("" when it has none since a person last endorsed it): see wire.Session.Screened.
func (s *Store) Screened(id string) string {
	if s.PlainScreened {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.lineage(id)
	if !ok {
		return ""
	}
	return s.metas[l[len(l)-1]].Screened
}

// MarkScreened durably records on the current tip that the conversation took in web content the
// entry screen passed (why: which read), before that content reaches the model. It never marks
// the conversation, and counts as new input for an approval's trust part (TrustAt), never for
// taint decay's wait.
func (s *Store) MarkScreened(id, why string) error {
	if s.PlainScreened {
		return nil
	}
	if why == "" {
		why = "read web content the screen passed"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lineage(id)
	if !ok {
		return ErrNotFound
	}
	m := s.metas[line[len(line)-1]]
	m.marks++
	now := s.now()
	m.lastScreened = now
	// the read's time is kept in the header, so a restart waits from it (not from the last activity)
	if err := s.rewriteHeader(m, func(h *wire.Session) {
		if h.Screened == "" {
			h.Screened = why
		}
		h.ScreenedAt = Stamp(now)
	}); err != nil {
		return err
	}
	if err := s.syncFile(m.ID); err != nil {
		return err
	}
	return s.writeIndex()
}

// Taint is who and what brought the marked data of the conversation id belongs to in (its tip's
// header): nil when it is not marked.
func (s *Store) Taint(id string) []wire.Taint {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.lineage(id)
	if !ok {
		return nil
	}
	m := s.metas[l[len(l)-1]]
	if !m.Untrusted {
		return nil
	}
	return append([]wire.Taint{}, m.Taint...)
}

// Trust is the owner's endorsement of the conversation id belongs to (an approver's "Approve &
// trust thread", the app's trust action): the rows its live session holds now no longer taint it
// (Endorsed), its mark and taint are cleared, and who endorsed it and when are kept in the header.
// Rows marked after it taint it again. The caller keeps the audit record.
func (s *Store) Trust(id, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lineage(id)
	if !ok {
		return ErrNotFound
	}
	return s.trustLocked(s.metas[line[len(line)-1]], by, false)
}

// trustLocked endorses m, the live session, by by (s.mu held). A person's endorsement also ends
// the conversation's screened web content (Screened); taint decay's (keepScreened) never does: a
// screen's pass lifts a mark, it never stands for a person's authority.
func (s *Store) trustLocked(m *meta, by string, keepScreened bool) error {
	if m.EndReason != "" {
		return ErrEnded
	}
	rows := m.rows
	if err := s.rewriteHeader(m, func(h *wire.Session) {
		h.Untrusted, h.Taint, h.Endorsed, h.EndorsedBy, h.EndorsedAt, h.MarkedOutside = false, nil, rows, by, Stamp(s.now()), false
		if !keepScreened {
			h.Screened, h.ScreenedAt = "", ""
		}
	}); err != nil {
		return err
	}
	if err := s.syncFile(m.ID); err != nil {
		return err
	}
	return s.writeIndex()
}

// TrustPoint is where a conversation stood when an approval was asked in it: its live session
// and the marks added to it so far (in this process, Epoch).
type TrustPoint struct {
	Session string `json:"session"`
	Marks   int    `json:"marks"`
	Epoch   string `json:"epoch"`
}

// Point is the conversation id belongs to as it stands now (TrustAt's boundary).
func (s *Store) Point(id string) (TrustPoint, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.lineage(id)
	if !ok {
		return TrustPoint{}, false
	}
	tip := l[len(l)-1]
	return TrustPoint{Session: tip, Marks: s.metas[tip].marks, Epoch: s.epoch}, true
}

// ErrTrustMoved: the conversation took in more marked data, was compacted, or the runtime
// restarted since the approval was asked: its trust part is refused (the action alone runs).
var ErrTrustMoved = errors.New("the conversation changed since the request")

// TrustAt is an approval's "trust thread" (docs/needletail.md §7): the owner endorses the
// conversation as it stood at the request (p), never marked data that came after it. When none
// came since (no read of marked data, no unverified author's words, no marked thread context:
// each counts), in the same live session and the same process, the conversation is endorsed as
// Trust does (its rows since only build on what the owner endorses: the requesting turn's own,
// a verified person's later turns); otherwise it is refused (ErrTrustMoved, why).
func (s *Store) TrustAt(id, by string, p TrustPoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lineage(id)
	if !ok {
		return ErrNotFound
	}
	return s.trustAtLocked(s.metas[line[len(line)-1]], line, by, p, false)
}

// trustAtLocked is TrustAt on m, the live session of line (s.mu held).
func (s *Store) trustAtLocked(m *meta, line []string, by string, p TrustPoint, keepScreened bool) error {
	tip := line[len(line)-1]
	switch {
	case p.Epoch != s.epoch:
		return fmt.Errorf("%w: the runtime restarted since the request", ErrTrustMoved)
	case tip != p.Session:
		return fmt.Errorf("%w: the conversation was compacted since the request", ErrTrustMoved)
	case m.marks != p.Marks:
		return fmt.Errorf("%w: new untrusted input came into the conversation after the request", ErrTrustMoved)
	}
	return s.trustLocked(m, by, keepScreened)
}

// TrustScreened is taint decay's endorsement (docs/needletail.md §7, "Taint decay"): TrustAt's,
// and only while the live session still holds exactly rows rows, those its screen judged (a row
// appended since, by a handler or a follow-up outside the conversation's hold, refuses it), no
// marked data came in since since (MarkedSince: a gateway's mark, a marked note or follow-up, a
// read), and no gateway marked it for words outside its rows (MarkedOutside: only a person
// endorses those).
func (s *Store) TrustScreened(id, by string, p TrustPoint, rows int, since time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lineage(id)
	if !ok {
		return ErrNotFound
	}
	m := s.metas[line[len(line)-1]]
	switch {
	case m.ID != p.Session || m.rows != rows:
		return fmt.Errorf("%w: rows came into the conversation while it was screened", ErrTrustMoved)
	case !m.lastMark.Equal(since):
		return fmt.Errorf("%w: marked data came into the conversation while it was screened", ErrTrustMoved)
	case m.MarkedOutside:
		return fmt.Errorf("%w: a gateway marked it for words outside its rows", ErrTrustMoved)
	}
	return s.trustAtLocked(m, line, by, p, true)
}

// Endorsed is how many rows of session id the owner endorsed (Trust): their marks no longer count.
func (s *Store) Endorsed(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.metas[id]; ok {
		return m.Endorsed
	}
	return 0
}

// Evicted is how many rows of session id taint decay took outsiders' words out of (View).
func (s *Store) Evicted(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.metas[id]; ok {
		return m.Evicted
	}
	return 0
}

// Evict is taint decay's first step (docs/needletail.md §7, "Taint decay"): in the live session
// of the conversation id belongs to, every row it holds now reaches the model through View (the
// outsiders' words as stubs); the file keeps them whole. It returns the session's new Evicted.
func (s *Store) Evict(id string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lineage(id)
	if !ok {
		return 0, ErrNotFound
	}
	m := s.metas[line[len(line)-1]]
	if m.EndReason != "" {
		return 0, ErrEnded
	}
	if m.Evicted >= m.rows {
		return m.Evicted, nil
	}
	rows := m.rows
	if err := s.rewriteHeader(m, func(h *wire.Session) { h.Evicted = rows }); err != nil {
		return 0, err
	}
	return rows, s.syncFile(m.ID)
}

// MarkedSince is whether the conversation id belongs to is marked and, when it is, since when no
// new marked data came in (in this process; after a restart, its last activity).
func (s *Store) MarkedSince(id string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.lineage(id)
	if !ok {
		return time.Time{}, false
	}
	m := s.metas[l[len(l)-1]]
	return m.lastMark, m.Untrusted
}

// ScreenedDue are the live sessions with screened web content (Screened) and no mark whose last
// screened read is at least after old: taint decay ends them (EndScreened).
func (s *Store) ScreenedDue(after time.Duration) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	now := s.now()
	for id, m := range s.metas {
		if m.Screened != "" && !m.Untrusted && m.child == "" && m.EndReason == "" && !m.lastScreened.IsZero() && now.Sub(m.lastScreened) >= after {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// EndScreened is taint decay's end of a conversation's screened web content (docs/needletail.md §7,
// "Screened web content"): the content passed the entry screen when it came in, so once no new
// screened read came in for after, and while the conversation carries no mark, it no longer holds
// back durable changes or screens what is sent. False (nothing done) when it no longer applies.
func (s *Store) EndScreened(id string, after time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lineage(id)
	if !ok {
		return false, ErrNotFound
	}
	m := s.metas[line[len(line)-1]]
	if m.Screened == "" || m.Untrusted || m.EndReason != "" || m.lastScreened.IsZero() || s.now().Sub(m.lastScreened) < after {
		return false, nil
	}
	if err := s.rewriteHeader(m, func(h *wire.Session) { h.Screened, h.ScreenedAt = "", "" }); err != nil {
		return false, err
	}
	if err := s.syncFile(m.ID); err != nil {
		return false, err
	}
	return true, s.writeIndex()
}

// Marked are the live sessions (conversations' tips, not ended) that are marked.
func (s *Store) Marked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for id, m := range s.metas {
		if m.Untrusted && m.child == "" && m.EndReason == "" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// SendTool is the core's msg_send as the model calls it: EndorsedSend looks for its calls.
const SendTool = "mcp_core_msg_send"

// sendNear is how far the stamp of the row that answered a send may lie from the time the core
// gave the message: the id alone could name a later message that reused it.
const sendNear = time.Hour

// EndorsedSend is whether the swarm message the core numbered message (sent at at) went out from
// the conversation id belongs to, through the model's own msg_send call, and an endorsement has
// covered that call since (docs/needletail.md §7, "Endorsed messages"): a session file of the
// conversation holds the call's answer within its endorsed rows (the session where it was made,
// or a compaction's continuation that carried the call into its own rows, which the screen saw).
// A compaction's summary never vouches for a send it only summarised, nor a /new's fresh session
// for rows before it. Rows, never clocks, decide: a conversation that holds no such call
// (another's, a handler's, a script's send) covers nothing. It answers who endorsed it. Only
// sessions endorsed at all and active near at are read, outside the store's lock (a session
// file is appended to, and its header rewritten by a rename), until ctx ends.
func (s *Store) EndorsedSend(ctx context.Context, id string, message int64, at time.Time) (by string, ok bool, err error) {
	if message <= 0 || at.IsZero() {
		return "", false, nil
	}
	type cand struct {
		id       string
		endorsed int
		by       string
	}
	var cands []cand
	s.mu.Lock()
	line, _ := s.lineage(id)
	for _, sid := range line {
		m := s.metas[sid]
		if m.Endorsed == 0 {
			continue
		}
		// rows keep their stamps when a compaction carries them, in order, so a session whose
		// last row is well before the send holds none of it (a continuation made later may)
		if a := parseStamp(m.lastActive); !a.IsZero() && a.Before(at.Add(-sendNear)) {
			continue
		}
		cands = append(cands, cand{sid, m.Endorsed, m.EndorsedBy})
	}
	s.mu.Unlock()
	for _, c := range cands {
		rows, err := s.readPrefix(ctx, c.id, c.endorsed)
		if err != nil {
			return "", false, err
		}
		if r := sendRow(rows, message, at); r >= 0 && r < c.endorsed {
			return c.by, true, nil
		}
	}
	return "", false, nil
}

// readPrefix is a session's first n rows (read as read does, without the store's lock), until ctx
// ends: what EndorsedSend looks through, the endorsed rows only.
func (s *Store) readPrefix(ctx context.Context, id string, n int) ([]wire.Message, error) {
	f, err := os.Open(s.path(id))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 64<<20)
	var rows []wire.Message
	first := true
	for line := 0; len(rows) < n && sc.Scan(); line++ {
		if line%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		b := bytes.TrimSpace(sc.Bytes())
		if len(b) == 0 {
			continue
		}
		if first {
			first = false
			var h wire.Session
			if err := json.Unmarshal(b, &h); err != nil || h.V != wire.SessionVersion {
				return nil, fmt.Errorf("%s: not a v%d session header", id, wire.SessionVersion)
			}
			continue
		}
		var m wire.Message
		if json.Unmarshal(b, &m) != nil {
			continue // a torn last line
		}
		rows = append(rows, m)
	}
	return rows, sc.Err()
}

// sendRow is the index of the row that answered a msg_send call with message's id, near at; -1
// when rows hold none. A result is paired with the calls of its own block, each once (ToolNames),
// never by an id a provider may have used again elsewhere.
func sendRow(rows []wire.Message, message int64, at time.Time) int {
	names := ToolNames(rows)
	for i, r := range rows {
		if names[i] != SendTool {
			continue
		}
		var res struct {
			ID int64 `json:"id"`
		}
		if json.Unmarshal([]byte(r.Content), &res) != nil || res.ID != message {
			continue
		}
		if d := parseStamp(r.At).Sub(at); r.At == "" || d > sendNear || d < -sendNear {
			continue
		}
		return i
	}
	return -1
}

// parseStamp reads a Stamp; the zero time when it cannot.
func parseStamp(v string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}
	}
	return t
}

// WithTrusted runs a short persistence operation while holding the session authority
// lock. The callback must not call session methods. This closes races with handlers
// appending untrusted rows outside the main agent loop. A conversation holding marked data in its
// active context (Untrusted) is refused: what it learned is never exported. So is one holding
// screened web content (Screened): a page is never the authority for what the agent keeps as its
// own (docs/needletail.md §7, "Screened web content").
func (s *Store) WithTrusted(id string, fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lineage(id)
	if !ok {
		return fmt.Errorf("session not found")
	}
	m := s.metas[line[len(line)-1]]
	if m.Untrusted {
		return fmt.Errorf("untrusted conversation cannot persist learning")
	}
	if m.Screened != "" && !s.PlainScreened {
		return fmt.Errorf("a conversation holding screened web content cannot persist learning")
	}
	return fn()
}

// Messages is one session's rows, as stored (summary and carried rows included): what the model
// sees when the session resumes.
func (s *Store) Messages(id string) ([]wire.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.metas[id]; !ok {
		return nil, ErrNotFound
	}
	_, rows, err := s.read(id)
	return rows, err
}

// Append adds rows to a live session, redacted and stamped, and returns them as stored: a caller
// that keeps the conversation in memory keeps these, so rows it later carries into a compaction
// match the file row for row (see carried). Durable at the next Sync.
func (s *Store) Append(id string, rows ...wire.Message) ([]wire.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metas[id]
	if !ok {
		return nil, ErrNotFound
	}
	if m.EndReason != "" {
		return nil, ErrEnded
	}
	if slices.ContainsFunc(rows, func(r wire.Message) bool { return r.Untrusted && (r.Role == "user" || r.Kind == wire.KindFollowUp) }) {
		// an outsider's words, a marked note or a marked follow-up's text came in
		m.lastMark = s.now()
	}
	if !m.Untrusted && slices.ContainsFunc(rows, func(r wire.Message) bool { return r.Untrusted }) {
		if m.lastMark.IsZero() {
			m.lastMark = s.now() // the session's first mark
		}
		// the header is marked before the row is written: a conversation never holds an
		// untrusted row it does not know of (fails closed: no mark, no row)
		if err := s.rewriteHeader(m, func(h *wire.Session) { h.Untrusted = true }); err != nil {
			return nil, err
		}
	}
	return s.append(m, rows, false)
}

// append writes rows (the caller's slice is left alone) and returns them as written.
func (s *Store) append(m *meta, in []wire.Message, keepStamp bool) ([]wire.Message, error) {
	var buf bytes.Buffer
	now := Stamp(s.now())
	rows := make([]wire.Message, len(in))
	for i := range in {
		r := in[i]
		r.Content = s.redact(r.Content)
		r.ToolName = "" // files pair tool rows by id
		if len(r.ToolCalls) > 0 {
			calls := make([]wire.ToolCall, len(r.ToolCalls))
			for j, c := range r.ToolCalls {
				c.Arguments = s.redact(c.Arguments)
				calls[j] = c
			}
			r.ToolCalls = calls
		}
		if r.At == "" || !keepStamp {
			r.At = now
		}
		line, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		buf.Write(line)
		buf.WriteByte('\n')
		rows[i] = r
	}
	f, err := os.OpenFile(s.path(m.ID), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(buf.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		m.observe(r)
	}
	return rows, nil
}

// Sync makes a session's rows durable and refreshes sessions/index.json (a turn boundary).
func (s *Store) Sync(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.metas[id]; ok {
		if err := s.syncFile(id); err != nil {
			return err
		}
	}
	return s.writeIndex()
}

// End closes a session with a reason, rewriting its header atomically; OnGone's functions are
// told.
func (s *Store) End(id, reason string) error {
	s.mu.Lock()
	err := s.end(id, reason)
	root := id
	if l, ok := s.lineage(id); ok {
		root = l[0]
	}
	gone := s.gone
	s.mu.Unlock()
	if err == nil {
		s.tell(root, reason, gone)
	}
	return err
}

func (s *Store) end(id, reason string) error {
	m, ok := s.metas[id]
	if !ok {
		return ErrNotFound
	}
	return s.rewriteHeader(m, func(h *wire.Session) { h.EndReason = reason })
}

// rewriteHeader changes a session's header (atomically: the file is written again whole through
// the home's temp dir) and its meta; s.mu is held, so no row is appended meanwhile.
func (s *Store) rewriteHeader(m *meta, change func(*wire.Session)) error {
	raw, err := os.ReadFile(s.path(m.ID))
	if err != nil {
		return err
	}
	h := m.Session
	change(&h)
	line, _ := json.Marshal(h)
	rest := raw
	if i := bytes.IndexByte(raw, '\n'); i >= 0 {
		rest = raw[i+1:]
	} else {
		rest = nil
	}
	if err := fsx.WriteAtomicIn(s.path(m.ID), s.tmp, append(append(line, '\n'), rest...), 0o600); err != nil {
		return err
	}
	m.Session = h
	return nil
}

// Compact ends id (end_reason compression) and continues it in a new session whose parent is id:
// a system row with the summary, then the carried rows verbatim. It returns the new session.
func (s *Store) Compact(id, summary string, carry []wire.Message) (string, error) {
	return s.CompactMarked(id, summary, false, carry)
}

// CompactMarked is Compact with the summary row marked when marked (a summarised row was): the
// summary keeps its inputs' marks. The carried rows keep theirs, but for rows the owner endorsed
// in id (they are id's last rows, so their place is known), and the new session takes id's mark
// and taint.
func (s *Store) CompactMarked(id, summary string, marked bool, carry []wire.Message) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metas[id]
	if !ok {
		return "", ErrNotFound
	}
	if m.child != "" || m.EndReason != "" {
		return "", ErrEnded
	}
	carry = append([]wire.Message{}, carry...)
	evicted, kept := 0, false // carried rows taint decay took out of context: they stay out
	for i := range carry {
		at := m.rows - len(carry) + i
		out := at < m.Evicted
		if out {
			evicted++
		}
		// an endorsed row's mark goes, but for an outsider's words kept out of context: the
		// endorsement never saw them, so they never read as trusted later
		if at < m.Endorsed && !(out && carry[i].Untrusted && carry[i].Role == "user") {
			carry[i].Untrusted = false
		}
		kept = kept || carry[i].Untrusted
	}
	h := wire.Session{Parent: id, Source: m.Source, Title: m.Title, Untrusted: m.Untrusted || marked || kept, Taint: m.Taint, MarkedOutside: m.MarkedOutside, Screened: m.Screened, ScreenedAt: m.ScreenedAt}
	if evicted > 0 {
		h.Evicted = 1 + evicted // the summary row, then the carried rows from the start
	}
	child, err := s.create(h)
	if err != nil {
		return "", err
	}
	c := s.metas[child.ID]
	now := Stamp(s.now())
	rows := append([]wire.Message{{Role: "system", Content: summary, At: now, Untrusted: marked}}, carry...)
	_, err = s.append(c, rows, true)
	if err == nil {
		// the new session is durable before the old one ends: a crash in between leaves the old
		// one live (and the new one dropped below), never an ended session without its sequel
		err = s.syncFile(child.ID)
	}
	if err == nil {
		err = s.end(id, wire.EndCompression)
	}
	if err != nil {
		// a child on disk with a live parent would become the conversation's tip at the next boot
		_ = os.Remove(s.path(child.ID))
		delete(s.metas, child.ID)
		return "", err
	}
	c.carried = len(carry)
	c.lastMark = m.lastMark
	if c.Untrusted && c.lastMark.IsZero() {
		c.lastMark = s.now()
	}
	c.lastScreened = m.lastScreened
	if c.Screened != "" && c.lastScreened.IsZero() {
		c.lastScreened = s.now()
	}
	m.child = child.ID
	return child.ID, s.writeIndex()
}

// Restart is a person's /new (docs/needletail.md §4.9): the conversation id belongs to goes on in
// a fresh child session of its live one, whose context holds none of the earlier rows (a turn reads
// its tip's rows only): one system row says so (note), and its header is clean, neither marked nor
// tainted (what made the conversation untrusted is no longer in its context; the earlier sessions
// keep their marks, which session_search and the transcript still read). The earlier session ends
// with end_reason "new" (wire.EndNew); the conversation is not gone (no OnGone: its follow-ups and
// processes are the caller's to decide). It returns the new session.
func (s *Store) Restart(id, note string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, ok := s.lineage(id)
	if !ok {
		return "", ErrNotFound
	}
	tip := line[len(line)-1]
	m := s.metas[tip]
	if m.child != "" || m.EndReason != "" {
		return "", ErrEnded
	}
	child, err := s.create(wire.Session{Parent: tip, Source: m.Source, Title: m.Title})
	if err != nil {
		return "", err
	}
	c := s.metas[child.ID]
	if note != "" {
		_, err = s.append(c, []wire.Message{{Role: "system", Content: note, At: Stamp(s.now())}}, true)
	}
	if err == nil {
		// durable before the old session ends, as a compaction's
		err = s.syncFile(child.ID)
	}
	if err == nil {
		err = s.end(tip, wire.EndNew)
	}
	if err != nil {
		_ = os.Remove(s.path(child.ID))
		delete(s.metas, child.ID)
		return "", err
	}
	m.child = child.ID
	return child.ID, s.writeIndex()
}

func (s *Store) syncFile(id string) error {
	f, err := os.OpenFile(s.path(id), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	err = s.fsync(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// carried is how many rows at the start of child (after its summary rows) copy parent's last ones.
func carried(parent, child []wire.Message) int {
	i := 0
	for i < len(child) && child[i].Role == "system" {
		i++
	}
	c := child[i:]
	for k := min(len(parent), len(c)); k > 0; k-- {
		if same(c[:k], parent[len(parent)-k:]) {
			return k
		}
	}
	return 0
}

func same(a, b []wire.Message) bool {
	for i := range a {
		x, y := a[i], b[i]
		if x.Role != y.Role || x.Content != y.Content || x.ToolCallID != y.ToolCallID || x.At != y.At || len(x.ToolCalls) != len(y.ToolCalls) {
			return false
		}
		for j := range x.ToolCalls {
			if x.ToolCalls[j].ID != y.ToolCalls[j].ID {
				return false
			}
		}
	}
	return true
}

// List is the conversations, newest first, each as its tip.
func (s *Store) List(limit int) []wire.SessionSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.summaries()
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (s *Store) summaries() []wire.SessionSummary {
	out := []wire.SessionSummary{}
	for id, m := range s.metas {
		if m.child != "" {
			continue
		}
		l, _ := s.lineage(id)
		root := s.metas[l[0]]
		sum := wire.SessionSummary{Session: m.Session, Preview: root.preview, LastActive: m.lastActive, Ended: m.EndReason != ""}
		if l[0] != id {
			sum.Root = l[0]
		}
		for _, sid := range l {
			x := s.metas[sid]
			sum.MessageCount += x.visible - x.carried
		}
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastActive != out[j].LastActive {
			return out[i].LastActive > out[j].LastActive
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// Transcript is the conversation id belongs to, from its root, oldest first: summaries and
// carried copies left out, tool rows named after their calls. limit keeps the first (or, with
// latest, the last) rows.
func (s *Store) Transcript(id string, limit int, latest bool) (wire.Transcript, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.lineage(id)
	if !ok {
		return wire.Transcript{}, ErrNotFound
	}
	t := wire.Transcript{SessionID: l[len(l)-1], Data: []wire.Message{}}
	names := map[string]string{}
	for _, sid := range l {
		_, rows, err := s.read(sid)
		if err != nil {
			return t, err
		}
		skip := s.metas[sid].carried
		started := false
		for _, r := range rows {
			if !started && r.Role == "system" && s.metas[sid].Parent != "" {
				continue // the compaction summary
			}
			started = true
			if skip > 0 {
				skip--
				continue
			}
			for _, c := range r.ToolCalls {
				names[c.ID] = c.Name
			}
			if r.Role == "tool" {
				r.ToolName = names[r.ToolCallID]
			}
			t.Data = append(t.Data, r)
		}
	}
	if limit > 0 && len(t.Data) > limit {
		if latest {
			t.Data = t.Data[len(t.Data)-limit:]
		} else {
			t.Data = t.Data[:limit]
		}
	}
	return t, nil
}

// DeleteLineage removes every session of the conversation id belongs to; OnGone's functions are
// told.
func (s *Store) DeleteLineage(id string) (int, error) {
	s.mu.Lock()
	l, ok := s.lineage(id)
	if !ok {
		s.mu.Unlock()
		return 0, ErrNotFound
	}
	gone := s.gone
	n := 0
	var err error
	for _, sid := range l {
		if rerr := os.Remove(s.path(sid)); rerr != nil && !os.IsNotExist(rerr) {
			err = rerr
			break
		}
		delete(s.metas, sid)
		n++
	}
	if err == nil {
		err = s.writeIndex()
	}
	s.mu.Unlock()
	if n > 0 {
		s.tell(l[0], GoneDeleted, gone)
	}
	return n, err
}

// writeIndex replaces sessions/index.json: every conversation's summary.
func (s *Store) writeIndex() error {
	body, err := json.Marshal(struct {
		V        int                   `json:"v"`
		Sessions []wire.SessionSummary `json:"sessions"`
	}{wire.SessionVersion, s.summaries()})
	if err != nil {
		return err
	}
	return fsx.WriteAtomicIn(filepath.Join(s.dir, "index.json"), s.tmp, append(body, '\n'), 0o600)
}

// newEpoch is a random id for this process's mark counts.
func newEpoch() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
