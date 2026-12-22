package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/pkg/engine"
	"github.com/camfinc/stormo/pkg/engine/hermes"
)

type wdFixture struct {
	w      *Workdir
	m      *Monitor
	db     *DB
	root   string
	now    time.Time
	roster []BusAgent
}

func newWorkdir(t *testing.T) *wdFixture {
	t.Helper()
	f := &wdFixture{db: testDB(t), root: filepath.Join(t.TempDir(), "workdir"), now: time.Now()}
	f.roster = []BusAgent{{ID: "atlas", Unit: "sales", Running: true}, {ID: "nova", Unit: "media", Running: true}, {ID: "scout", Unit: "sales", Running: true}}
	f.m = NewMonitor(f.db, testKeys(t), nil)
	f.w = NewWorkdir(WorkdirOptions{Root: f.root, DB: f.db, Monitor: f.m, Roster: func() []BusAgent { return f.roster }, Now: func() time.Time { return f.now }})
	for _, l := range []string{"group", "sales", "media"} {
		if err := os.MkdirAll(filepath.Join(f.root, l), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *wdFixture) file(t *testing.T, key, body string) {
	t.Helper()
	p := filepath.Join(f.root, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantToolErr(t *testing.T, err error, contains string) {
	t.Helper()
	if _, ok := err.(ToolError); !ok || !strings.Contains(err.Error(), contains) {
		t.Errorf("got %v, want a tool error containing %q", err, contains)
	}
}

// Phase 4's done-when, first half: two agents contend for a file; the second sees the lock and holder.
func TestLocksContention(t *testing.T) {
	f := newWorkdir(t)
	r, err := f.w.Lock("atlas", "/shared/group/plans/q4.md", "hard", "drafting the Q4 plan", 0)
	if err != nil || r.Lock.Owner != "atlas" || r.Lock.Path != "/shared/group/plans/q4.md" || len(r.Warnings) != 0 {
		t.Fatalf("lock %+v %v", r, err)
	}
	_, err = f.w.Lock("nova", "/shared/group/plans/q4.md", "hard", "", 0)
	wantToolErr(t, err, "atlas holds a hard lock on /shared/group/plans/q4.md")
	if err != nil && !strings.Contains(err.Error(), "drafting the Q4 plan") {
		t.Errorf("the reason is shown: %v", err)
	}
	// A lock on the directory or a glob over it conflicts too.
	_, err = f.w.Lock("nova", "/shared/group/plans", "temp", "", 0)
	wantToolErr(t, err, "atlas holds")
	_, err = f.w.Lock("nova", "/shared/group/**/*.md", "hard", "", 0)
	wantToolErr(t, err, "atlas holds")
	// A soft lock beside it is allowed, with the holder named.
	soft, err := f.w.Lock("nova", "/shared/group/plans/q4.md", "soft", "reviewing", 0)
	if err != nil || len(soft.Warnings) != 1 || !strings.Contains(soft.Warnings[0], "atlas") {
		t.Fatalf("soft %+v %v", soft, err)
	}
	info, err := f.w.Info("nova", "/shared/group/plans/q4.md")
	if err != nil || len(info.Locks) != 2 || len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "atlas holds a hard lock") {
		t.Fatalf("info %+v %v", info, err)
	}
	_, err = f.w.Write("nova", "/shared/group/plans/q4.md", "nova's version", "")
	wantToolErr(t, err, "not written: atlas holds")
	// The holder writes through the core: exact attribution, and nova's soft lock only warns.
	wr, err := f.w.Write("atlas", "/shared/group/plans/q4.md", "# Q4\n", "create")
	if err != nil || !wr.Created || len(wr.Warnings) != 1 {
		t.Fatalf("write %+v %v", wr, err)
	}
	if _, err := f.w.Write("atlas", "/shared/group/plans/q4.md", "again", "create"); err == nil {
		t.Error("create over an existing file")
	}
	if _, err := f.w.Write("atlas", "/shared/group/plans/q4.md", "more\n", "append"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(f.root, "group/plans/q4.md"))
	if string(b) != "# Q4\nmore\n" {
		t.Errorf("content %q", b)
	}
	info, _ = f.w.Info("scout", "/shared/group/plans/q4.md")
	if info.Creator != "atlas" || info.LastWriter != "atlas" || info.How != "fs_write" || len(info.History) != 2 || info.History[0].Kind != "modified" {
		t.Errorf("attribution %+v", info)
	}
	// Released: nova may lock it now.
	if err := f.w.Unlock("atlas", "/shared/group/plans/q4.md"); err != nil {
		t.Fatal(err)
	}
	wantToolErr(t, f.w.Unlock("atlas", "/shared/group/plans/q4.md"), "no lock")
	if _, err := f.w.Lock("nova", "/shared/group/plans/q4.md", "hard", "", 0); err != nil {
		t.Errorf("after release: %v", err)
	}
	ls, _ := f.w.Locks("scout", "")
	if len(ls) != 1 || ls[0].Owner != "nova" || ls[0].Kind != "hard" {
		t.Errorf("locks %+v (nova's soft lock became hard: one lock per path and owner)", ls)
	}
	es, err := f.w.Ls("scout", "/shared/group/plans")
	if err != nil || len(es) != 1 || es[0].LastWriter != "atlas" || es[0].Locked != "nova (hard)" {
		t.Errorf("ls %+v %v", es, err)
	}
}

func TestLockKindsAndBoundaries(t *testing.T) {
	f := newWorkdir(t)
	tmp, err := f.w.Lock("atlas", "/shared/sales/pipeline.csv", "temp", "", 120)
	if err != nil {
		t.Fatal(err)
	}
	if exp, _ := time.Parse(time.RFC3339, tmp.Lock.Expires); exp.Sub(f.now) > lockTTL["temp"]+time.Second {
		t.Errorf("a temp lock ignores minutes: expires %s", tmp.Lock.Expires)
	}
	_, err = f.w.Renew("atlas", "/shared/sales/pipeline.csv", 0)
	wantToolErr(t, err, "never renewed")
	h, _ := f.w.Lock("atlas", "/shared/sales/report.md", "hard", "", 600)
	if exp, _ := time.Parse(time.RFC3339, h.Lock.Expires); exp.Sub(f.now) > maxLockTTL+time.Second {
		t.Errorf("lifetime capped at %s: %s", maxLockTTL, h.Lock.Expires)
	}
	f.now = f.now.Add(20 * time.Minute)
	if l, err := f.w.Renew("atlas", "/shared/sales/report.md", 0); err != nil || l.Expires != isoMs(f.now.Add(lockTTL["hard"]).UnixMilli()) {
		t.Errorf("renew %+v %v", l, err)
	}
	_, err = f.w.Lock("atlas", "/shared/sales/x", "exclusive", "", 0)
	wantToolErr(t, err, "kind is")
	for _, c := range []struct{ agent, path, want string }{
		{"atlas", "/shared/media/brief.md", "not mounted for you"},
		{"atlas", "/shared/sales/../media/brief.md", "not mounted for you"},
		{"atlas", "/opt/data/memories/MEMORY.md", "not in the shared space"},
		{"atlas", "notes.md", "absolute path"},
		{"atlas", "/shared/sales", "whole layer"},
		{"ghost", "/shared/group/x", "does not know"},
	} {
		_, err := f.w.Lock(c.agent, c.path, "hard", "", 0)
		wantToolErr(t, err, c.want)
	}
	_, err = f.w.Write("nova", "/shared/sales/pipeline.csv", "x", "")
	wantToolErr(t, err, "not mounted")
	// Agents only see locks in layers they mount.
	if ls, _ := f.w.Locks("nova", ""); len(ls) != 0 {
		t.Errorf("nova sees sales locks: %+v", ls)
	}
	// The temp lock expired after 5 minutes (20 have passed); the hard one is live.
	if ls, _ := f.w.Locks("scout", "/shared/sales"); len(ls) != 1 || ls[0].Kind != "hard" {
		t.Errorf("scout sees the live sales lock: %+v", ls)
	}
	if err := f.w.Sweep(); err != nil {
		t.Fatal(err)
	}
	var rows int
	_ = f.db.QueryRow(`SELECT COUNT(*) FROM locks`).Scan(&rows)
	if rows != 1 {
		t.Errorf("the sweep deletes expired locks: %d rows", rows)
	}
	f.roster[0].Running = false
	_ = f.w.Sweep()
	f.now = f.now.Add(lockGrace - time.Second)
	_ = f.w.Sweep()
	if ls, _ := f.w.Locks("scout", ""); len(ls) != 1 {
		t.Errorf("kept within the grace period: %+v", ls)
	}
	f.now = f.now.Add(2 * time.Second)
	_ = f.w.Sweep()
	if ls, _ := f.w.Locks("scout", ""); len(ls) != 0 {
		t.Errorf("a stopped owner's locks are released: %+v", ls)
	}
}

func ingest(t *testing.T, m *Monitor, agent, event, tool string, input map[string]any, call string, at time.Time) {
	t.Helper()
	deliverySeq++
	body, _ := json.Marshal(map[string]any{"hook_event_name": event, "tool_name": tool, "tool_input": input, "session_id": "s",
		"delivery_id": "x" + string(rune('a'+deliverySeq%26)) + time.Now().Format("150405.000000000"),
		"timestamp":   at.Format(time.RFC3339Nano), "extra": map[string]any{"tool_call_id": call}})
	e, err := hermes.NewRuntime().ParseHook(body) // a Hermes delivery, as the core reads it
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Ingest(agent, e); err != nil {
		t.Fatal(err)
	}
}

// Phase 4's done-when, second half: a terminal write is attributed.
func TestScanAttribution(t *testing.T) {
	f := newWorkdir(t)
	f.file(t, "group/old.md", "before the core")
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	if h, _ := f.w.history("group/old.md", 5); len(h) != 0 {
		t.Errorf("the first scan only takes stock: %+v", h)
	}

	// nova runs a terminal command that writes a file.
	t0 := f.now
	ingest(t, f.m, "nova", "pre_tool_call", "terminal", map[string]any{"command": "make report"}, "c1", t0)
	f.file(t, "group/report.md", "made by a script")
	mtime := t0.Add(time.Second)
	_ = os.Chtimes(filepath.Join(f.root, "group/report.md"), mtime, mtime)
	ingest(t, f.m, "nova", "post_tool_call", "terminal", nil, "c1", t0.Add(3*time.Second))

	// atlas writes with its file tool (the hook names the path).
	f.file(t, "sales/notes.md", "tool write")
	ingest(t, f.m, "atlas", "pre_tool_call", "write_file", map[string]any{"path": "/shared/sales/notes.md"}, "c2", time.Now())
	ingest(t, f.m, "atlas", "post_tool_call", "write_file", map[string]any{"path": "/shared/sales/notes.md"}, "c2", time.Now())

	// Someone changes a file with no tool running: unknown, until scout notes it.
	f.file(t, "sales/mystery.md", "?")
	_ = os.Chtimes(filepath.Join(f.root, "sales/mystery.md"), t0.Add(-time.Hour), t0.Add(-time.Hour))

	f.now = time.Now().Add(5 * time.Second)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	check := func(agent, path, writer, how string) {
		t.Helper()
		info, err := f.w.Info(agent, path)
		if err != nil {
			t.Fatal(err)
		}
		if info.LastWriter != writer || info.How != how || len(info.History) == 0 || info.History[0].Kind != "created" {
			t.Errorf("%s: writer %q how %q history %+v", path, info.LastWriter, info.How, info.History)
		}
	}
	check("atlas", "/shared/group/report.md", "nova", "terminal (inferred)")
	check("atlas", "/shared/sales/notes.md", "atlas", "tool:write_file")
	check("scout", "/shared/sales/mystery.md", "unknown", "scan")
	if err := f.w.Note("scout", "/shared/sales/mystery.md", "created"); err != nil {
		t.Fatal(err)
	}
	check("scout", "/shared/sales/mystery.md", "scout", "note")

	// Two agents at the terminal at once: nobody can be named.
	t1 := f.now
	ingest(t, f.m, "nova", "pre_tool_call", "terminal", nil, "c3", t1)
	ingest(t, f.m, "atlas", "pre_tool_call", "execute_code", nil, "c4", t1)
	f.file(t, "group/both.md", "x")
	_ = os.Chtimes(filepath.Join(f.root, "group/both.md"), t1.Add(time.Second), t1.Add(time.Second))
	_ = f.w.Scan()
	check("nova", "/shared/group/both.md", "unknown", "scan")
	// …unless only one of them can see the layer.
	f.file(t, "sales/only.md", "x")
	_ = os.Chtimes(filepath.Join(f.root, "sales/only.md"), t1.Add(time.Second), t1.Add(time.Second))
	_ = f.w.Scan()
	check("atlas", "/shared/sales/only.md", "atlas", "terminal (inferred)")

	// A touch is not a change; a deletion is.
	later := t1.Add(time.Minute)
	_ = os.Chtimes(filepath.Join(f.root, "group/old.md"), later, later)
	_ = os.Remove(filepath.Join(f.root, "group/report.md"))
	_ = f.w.Scan()
	if h, _ := f.w.history("group/old.md", 5); len(h) != 0 {
		t.Errorf("touch recorded: %+v", h)
	}
	if h, _ := f.w.history("group/report.md", 5); len(h) != 2 || h[0].Kind != "deleted" {
		t.Errorf("deletion: %+v", h)
	}
}

func TestWriteUnderAnotherAgentsLockIsAFinding(t *testing.T) {
	f := newWorkdir(t)
	f.file(t, "group/brief.md", "v1")
	_ = f.w.Scan()
	if _, err := f.w.Lock("atlas", "/shared/group/brief.md", "hard", "editing", 0); err != nil {
		t.Fatal(err)
	}
	t0 := f.now.Add(time.Second)
	ingest(t, f.m, "nova", "pre_tool_call", "terminal", nil, "c9", t0)
	f.file(t, "group/brief.md", "v2 by nova")
	_ = os.Chtimes(filepath.Join(f.root, "group/brief.md"), t0.Add(time.Second), t0.Add(time.Second))
	_ = f.w.Scan()
	h, _ := f.w.history("group/brief.md", 5)
	if len(h) != 1 || h[0].Agent != "nova" || h[0].Violation != "atlas" {
		t.Fatalf("history %+v", h)
	}
	if got := strings.Join(findingRules(t, f.db), ","); got != "nova:lock_violation" {
		t.Errorf("findings %s", got)
	}
	fs, _ := f.db.Findings(false, 5)
	if fs[0].Severity != "high" || !strings.Contains(fs[0].Evidence, "under atlas's hard lock") {
		t.Errorf("finding %+v", fs[0])
	}
	// The owner's view: locks, changes with paths, files per layer.
	v, err := f.w.Owner(10)
	if err != nil || len(v.Locks) != 1 || len(v.Changes) != 1 || v.Changes[0].Path != "/shared/group/brief.md" || v.Layers["group"] != 1 {
		t.Errorf("owner view %+v %v", v, err)
	}
	if c := f.w.LockCounts(); c["atlas"] != 1 || c["nova"] != 0 {
		t.Errorf("lock counts %v", c)
	}
}

func TestOverlapAndCovers(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"group/a.md", "group/a.md", true},
		{"group/dir", "group/dir/x.md", true},
		{"group/dir", "group/dirx/x.md", false},
		{"group/*.md", "group/a.md", true},
		{"group/*.md", "group/sub/a.md", false},
		{"group/**/*.md", "group/sub/a.md", true},
		{"group/rep*", "group/reports/q4.md", true},
		{"group/a/*.md", "group/a/**", true},
		{"group/a/*.md", "group/b/*.md", false},
		{"sales/x", "group/x", false},
	} {
		if got := overlap(c.a, c.b); got != c.want {
			t.Errorf("overlap(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

// Agents can plant symlinks in the shared space; the core's file tools never follow one out of
// its layer, neither to the host nor into another unit's layer.
func TestFileToolsStayInTheLayer(t *testing.T) {
	f := newWorkdir(t)
	outside := t.TempDir()
	f.file(t, "media/brief.md", "media only")
	for name, target := range map[string]string{"host": outside, "unit": "../media", "file": filepath.Join(outside, "f.txt")} {
		if err := os.Symlink(target, filepath.Join(f.root, "group", name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"/shared/group/host/pwn.txt", "/shared/group/unit/pwn.txt"} {
		_, err := f.w.Write("atlas", p, "x", "")
		wantToolErr(t, err, "leaves its layer")
		_, err = f.w.Info("atlas", p)
		wantToolErr(t, err, "leaves its layer")
	}
	_, err := f.w.Write("atlas", "/shared/group/file", "x", "append")
	wantToolErr(t, err, "is a link")
	_, err = f.w.Ls("atlas", "/shared/group/unit")
	wantToolErr(t, err, "leaves its layer")
	for _, p := range []string{filepath.Join(outside, "pwn.txt"), filepath.Join(outside, "f.txt"), filepath.Join(f.root, "media", "pwn.txt")} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s was written through a link", p)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(f.root, "media", "brief.md")); string(b) != "media only" {
		t.Errorf("media/brief.md changed: %q", b)
	}
	// Inside the layer, writes still work.
	if _, err := f.w.Write("atlas", "/shared/group/notes/a.md", "ok", ""); err != nil {
		t.Fatal(err)
	}
	// The scan reports each escaping link, and not a link that stays in the layer.
	if err := os.Symlink("notes/a.md", filepath.Join(f.root, "group", "inside")); err != nil {
		t.Fatal(err)
	}
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	found, err := f.db.Findings(false, 50)
	if err != nil {
		t.Fatal(err)
	}
	escapes := map[string]bool{}
	for _, x := range found {
		if x.Rule == "shared_link_escape" {
			escapes[x.Evidence] = true
		}
	}
	for _, n := range []string{"host", "unit", "file"} {
		if !escapes["/shared/group/"+n+" is a link that leaves its layer"] {
			t.Errorf("no finding for group/%s: %v", n, escapes)
		}
	}
	if len(escapes) != 3 {
		t.Errorf("findings %v, want exactly host, unit and file", escapes)
	}
}

// The owner's explorer: every layer of the roster, read-only, still confined to each layer.
func TestOwnerBrowsesEveryLayer(t *testing.T) {
	f := newWorkdir(t)
	if got := strings.Join(f.w.Layers(), ","); got != "group,media,sales" {
		t.Errorf("layers %s", got)
	}
	// A unit with no agent yet is a layer too.
	f.w.o.Units = func() []string { return []string{"finance", "sales"} }
	if got := strings.Join(f.w.Layers(), ","); got != "group,finance,media,sales" {
		t.Errorf("layers with units %s", got)
	}
	f.w.o.Units = nil
	f.file(t, "group/plan.md", "shared plan")
	f.file(t, "media/brief.md", "media only")
	f.file(t, "sales/bin.dat", "\xff\xfe\x00")
	es, err := f.w.Ls(Owner, "/shared/media")
	if err != nil || len(es) != 1 || es[0].Name != "brief.md" {
		t.Fatalf("ls %+v %v", es, err)
	}
	c, err := f.w.Read(Owner, "/shared/media/brief.md")
	if err != nil || c.Text != "media only" || c.Binary || c.Size != 10 {
		t.Fatalf("read %+v %v", c, err)
	}
	if c, err = f.w.Read(Owner, "/shared/sales/bin.dat"); err != nil || !c.Binary || c.Text != "" {
		t.Errorf("binary %+v %v", c, err)
	}
	if _, err := f.w.Info(Owner, "/shared/group/plan.md"); err != nil {
		t.Error(err)
	}
	_, err = f.w.Ls(Owner, "/shared/finance")
	wantToolErr(t, err, "not a layer")
	_, err = f.w.Read(Owner, "/shared/group")
	wantToolErr(t, err, "whole layer")
	_, err = f.w.Read(Owner, "/shared/group/../media/brief.md")
	if err != nil {
		t.Errorf("a clean path inside media reads: %v", err)
	}
	// An empty agent id is not the owner.
	_, err = f.w.Ls("", "/shared/media")
	wantToolErr(t, err, "does not know agent")
	_, err = f.w.Write("", "/shared/group/x.md", "x", "")
	wantToolErr(t, err, "does not know agent")
	// An agent still cannot read another unit; the owner cannot follow a link out of a layer.
	_, err = f.w.Read("atlas", "/shared/media/brief.md")
	wantToolErr(t, err, "not mounted for you")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("host"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"host": filepath.Join(outside, "secret"), "unit": "../media/brief.md", "dir": outside} {
		if err := os.Symlink(target, filepath.Join(f.root, "group", name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"/shared/group/host", "/shared/group/unit"} {
		_, err = f.w.Read(Owner, p)
		wantToolErr(t, err, "link")
	}
	_, err = f.w.Read(Owner, "/shared/group/dir/secret")
	wantToolErr(t, err, "leaves its layer")
}

func TestReadCapsAtMaxRead(t *testing.T) {
	f := newWorkdir(t)
	f.file(t, "group/big.txt", strings.Repeat("a", maxRead-1)+"é")
	c, err := f.w.Read(Owner, "/shared/group/big.txt")
	if err != nil || !c.Truncated || c.Binary || len(c.Text) != maxRead-1 {
		t.Fatalf("truncated %v binary %v len %d %v", c.Truncated, c.Binary, len(c.Text), err)
	}
}

// An engine whose hooks carry Stormo's own kind names (tool_start, tool_done) instead of Hermes'
// gets the same terminal inference.
func TestScanAttributionWithKindNamedEvents(t *testing.T) {
	f := newWorkdir(t)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	send := func(kind engine.HookKind, call string, at time.Time) {
		t.Helper()
		deliverySeq++
		e := &engine.HookEvent{Kind: kind, Name: string(kind), Delivery: fmt.Sprintf("k%d-%d", deliverySeq, at.UnixNano()), At: at,
			Session: "s", Tool: "terminal", ToolInput: map[string]any{"command": "make report"}, CallID: call}
		if err := f.m.Ingest("nova", e); err != nil {
			t.Fatal(err)
		}
	}
	t0 := f.now
	send(engine.ToolStart, "k1", t0)
	f.file(t, "group/report.md", "made by a script")
	_ = os.Chtimes(filepath.Join(f.root, "group/report.md"), t0.Add(time.Second), t0.Add(time.Second))
	send(engine.ToolDone, "k1", t0.Add(3*time.Second))
	// Written well after the call ended: nobody is named.
	f.file(t, "group/later.md", "x")
	_ = os.Chtimes(filepath.Join(f.root, "group/later.md"), t0.Add(time.Minute), t0.Add(time.Minute))
	f.now = time.Now().Add(5 * time.Second)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/shared/group/report.md": "nova terminal (inferred)", "/shared/group/later.md": "unknown scan"} {
		info, err := f.w.Info("atlas", path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.LastWriter + " " + info.How; got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
}

// One write that both the file tool's hook and an fs_note claim leaves one claim, so a later
// change by another agent is not credited to the first writer; a read claims nothing.
func TestClaimsDoNotOutliveTheirChange(t *testing.T) {
	f := newWorkdir(t)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	t0 := f.now
	// nova writes with its file tool: the tool_done hook names the path and an fs_note follows.
	f.file(t, "group/plan.md", "nova's draft")
	_ = os.Chtimes(filepath.Join(f.root, "group/plan.md"), t0, t0)
	ingest(t, f.m, "nova", "pre_tool_call", "write_file", map[string]any{"path": "/shared/group/plan.md"}, "w1", t0)
	ingest(t, f.m, "nova", "post_tool_call", "write_file", map[string]any{"path": "/shared/group/plan.md"}, "w1", t0)
	if err := f.w.Note("nova", "/shared/group/plan.md", "created"); err != nil {
		t.Fatal(err)
	}
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	// A minute later scout overwrites it from its terminal.
	t1 := t0.Add(time.Minute)
	ingest(t, f.m, "scout", "pre_tool_call", "terminal", map[string]any{"command": "make plan"}, "s1", t1)
	f.file(t, "group/plan.md", "scout's rewrite")
	_ = os.Chtimes(filepath.Join(f.root, "group/plan.md"), t1.Add(time.Second), t1.Add(time.Second))
	ingest(t, f.m, "scout", "post_tool_call", "terminal", nil, "s1", t1.Add(2*time.Second))
	// atlas reads a file that scout then overwrites: the read names nobody.
	f.file(t, "sales/list.md", "v1")
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	ingest(t, f.m, "atlas", "pre_tool_call", "read_file", map[string]any{"path": "/shared/sales/list.md"}, "r1", t1)
	ingest(t, f.m, "atlas", "post_tool_call", "read_file", map[string]any{"path": "/shared/sales/list.md"}, "r1", t1)
	ingest(t, f.m, "atlas", "pre_tool_call", "search_files", map[string]any{"path": "/shared/sales/list.md"}, "r2", t1)
	ingest(t, f.m, "atlas", "post_tool_call", "search_files", map[string]any{"path": "/shared/sales/list.md"}, "r2", t1)
	f.file(t, "sales/list.md", "v2 by scout")
	_ = os.Chtimes(filepath.Join(f.root, "sales/list.md"), t1.Add(time.Second), t1.Add(time.Second))
	f.now = t1.Add(5 * time.Second)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/shared/group/plan.md": "scout terminal (inferred)",
		"/shared/sales/list.md": "scout terminal (inferred)",
	} {
		info, err := f.w.Info("scout", path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.LastWriter + " " + info.How; got != want {
			t.Errorf("%s: %s, want %s (history %+v)", path, got, want, info.History)
		}
	}
}

func TestClaimMergeKeepsTheToolsName(t *testing.T) {
	f := newWorkdir(t)
	ms := f.now.UnixMilli()
	f.w.claim("group/a.md", "nova", "tool:write_file", ms)
	f.w.claim("group/a.md", "nova", "note", ms+500)
	f.w.claim("group/a.md", "atlas", "note", ms+600)
	if cs := f.w.claims["group/a.md"]; len(cs) != 2 || cs[0] != (claim{"nova", "tool:write_file", ms + 500}) || cs[1].agent != "atlas" {
		t.Errorf("claims %+v", cs)
	}
	// Outside the window it is another change.
	f.w.claim("group/a.md", "nova", "note", ms+claimWindow.Milliseconds()+1000)
	if cs := f.w.claims["group/a.md"]; len(cs) != 3 {
		t.Errorf("claims %+v", cs)
	}
}

// capJob records a running capability job of agent, as the broker's dispatch leaves it.
func capJob(t *testing.T, db *DB, agent, capability string, started time.Time, inputs []string, out string) int64 {
	t.Helper()
	files, _ := json.Marshal(inputs)
	res, err := db.Exec(`INSERT INTO cap_jobs(capability, agent, status, input, created, started, files, out) VALUES(?, ?, 'running', '{}', ?, ?, ?, ?)`,
		capability, agent, started.UnixMilli(), started.UnixMilli(), string(files), out)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (f *wdFixture) at(t *testing.T, key string, mtime time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(f.root, filepath.FromSlash(key)), mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func (f *wdFixture) wantEvent(t *testing.T, key, kind, agent, how, violation string) {
	t.Helper()
	h, err := f.w.history(key, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(h) != 1 || h[0].Kind != kind || h[0].Agent != agent || h[0].How != how || h[0].Violation != violation {
		t.Errorf("%s: %+v, want %s by %s (%s), violation %q", key, h, kind, agent, how, violation)
	}
}

func lockFindings(t *testing.T, db *DB) []string {
	t.Helper()
	fs, err := db.Findings(false, 50)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, f := range fs {
		if f.Rule == "lock_violation" {
			out = append(out, f.Severity+" "+f.Agent+": "+f.Evidence)
		}
	}
	slices.Sort(out)
	return out
}

// A capability job writes into its agent's folders after the agent's cap_start returned and its
// agent cleans up after it ended, with no tool call of the agent running: the job's agent is the
// writer of a change under the job's inputs or out folder while it runs and up to jobGrace after.
// Under the agent's own lock that is no breach; under another's it is, by the job's agent.
func TestScanCreditsCapabilityJobsToTheirAgent(t *testing.T) {
	f := newWorkdir(t)
	f.file(t, "media/ideas/7/.render/s1/frame-1.png", "1")
	f.file(t, "media/ideas/7/.render/s1/frame-2.png", "2")
	if err := f.w.Scan(); err != nil { // takes stock
		t.Fatal(err)
	}
	t0 := f.now
	for _, l := range []struct{ agent, path string }{{"nova", "/shared/media/ideas/7"}, {"nova", "/shared/media/capabilities"}, {"scout", "/shared/group/brief"}} {
		if _, err := f.w.Lock(l.agent, l.path, "hard", "rendering", 0); err != nil {
			t.Fatal(err)
		}
	}
	render := capJob(t, f.db, "nova", "video.render", t0.Add(time.Second), []string{"/shared/media/ideas/7/.render/s1"}, "/shared/media/ideas/7/renders")
	capJob(t, f.db, "nova", "media.tools", t0.Add(time.Second), nil, "/shared/media/capabilities/media-tools/job-1")
	capJob(t, f.db, "atlas", "text.upper", t0.Add(time.Second), nil, "/shared/group/brief/out")

	// While they run: the render's file under nova's own lock; a sibling folder of a job's
	// (job-12 is not job-1's) that no job explains; atlas' job under scout's lock.
	for _, k := range []string{"media/ideas/7/renders/cut.mp4", "media/capabilities/media-tools/job-1/still.png",
		"media/capabilities/media-tools/job-12/still.png", "group/brief/out/a.txt"} {
		f.file(t, k, "x")
		f.at(t, k, t0.Add(2*time.Second))
	}
	f.now = t0.Add(5 * time.Second)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	f.wantEvent(t, "media/ideas/7/renders/cut.mp4", "created", "nova", "capability:video.render (inferred)", "")
	f.wantEvent(t, "media/capabilities/media-tools/job-1/still.png", "created", "nova", "capability:media.tools (inferred)", "")
	f.wantEvent(t, "media/capabilities/media-tools/job-12/still.png", "created", "unknown", "scan", "nova")
	f.wantEvent(t, "group/brief/out/a.txt", "created", "atlas", "capability:text.upper (inferred)", "scout")

	// The render ends; its scratch tree goes 4 s later (the job's agent cleaning up), and what goes
	// after the grace is nobody's.
	end := t0.Add(10 * time.Second)
	if _, err := f.db.Exec(`UPDATE cap_jobs SET status = 'done', finished = ? WHERE id = ?`, end.UnixMilli(), render); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(f.root, "media/ideas/7/.render/s1/frame-1.png"))
	f.now = end.Add(4 * time.Second)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	f.wantEvent(t, "media/ideas/7/.render/s1/frame-1.png", "deleted", "nova", "capability:video.render (inferred)", "")
	_ = os.Remove(filepath.Join(f.root, "media/ideas/7/.render/s1/frame-2.png"))
	f.now = end.Add(jobGrace + 5*time.Second)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	f.wantEvent(t, "media/ideas/7/.render/s1/frame-2.png", "deleted", "unknown", "scan", "nova")

	want := []string{
		"high atlas: /shared/group/brief/out/a.txt created under scout's hard lock",
		"high unknown: /shared/media/capabilities/media-tools/job-12/still.png created under nova's hard lock",
		"high unknown: /shared/media/ideas/7/.render/s1/frame-2.png deleted under nova's hard lock",
	}
	if got := lockFindings(t, f.db); !slices.Equal(got, want) {
		t.Errorf("findings\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Two agents at a terminal at once: nobody is named. A hard lock one of them holds may have been
// breached by the other, so it is a medium finding naming both; one neither holds was breached
// whichever wrote, so it stays high. A soft lock is never breached.
func TestScanFlagsALockTwoBusyAgentsMayHaveBreached(t *testing.T) {
	f := newWorkdir(t)
	for _, k := range []string{"sales/plan.md", "sales/list.md", "group/notes.md"} {
		f.file(t, k, "v1")
	}
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	t0 := f.now
	for _, l := range []struct{ agent, path, kind string }{
		{"atlas", "/shared/sales/plan.md", "hard"}, {"atlas", "/shared/sales/list.md", "soft"}, {"nova", "/shared/group/notes.md", "hard"},
	} {
		if _, err := f.w.Lock(l.agent, l.path, l.kind, "editing", 0); err != nil {
			t.Fatal(err)
		}
	}
	ingest(t, f.m, "atlas", "pre_tool_call", "terminal", map[string]any{"command": "make plan"}, "a1", t0)
	ingest(t, f.m, "scout", "pre_tool_call", "terminal", map[string]any{"command": "make list"}, "s1", t0)
	for _, k := range []string{"sales/plan.md", "sales/list.md", "group/notes.md"} {
		f.file(t, k, "v2")
		f.at(t, k, t0.Add(time.Second))
	}
	f.now = t0.Add(5 * time.Second)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	f.wantEvent(t, "sales/plan.md", "modified", "unknown", "scan", "atlas")
	f.wantEvent(t, "sales/list.md", "modified", "unknown", "scan", "")
	f.wantEvent(t, "group/notes.md", "modified", "unknown", "scan", "nova")
	want := []string{
		"high unknown: /shared/group/notes.md modified under nova's hard lock, written by atlas or scout (both busy)",
		"medium unknown: /shared/sales/plan.md modified under atlas's hard lock, written by atlas or scout (both busy)",
	}
	if got := lockFindings(t, f.db); !slices.Equal(got, want) {
		t.Errorf("findings\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A job of nova runs under nova's lock while atlas is at a terminal: a change under the job's
// folder may be atlas' breach, so it is not credited to the job (a medium finding naming both).
// With nobody else busy, the job's change under its own lock is still no finding.
func TestScanDoesNotCreditAJobWhenAnotherAgentWasBusy(t *testing.T) {
	f := newWorkdir(t)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	t0 := f.now
	if _, err := f.w.Lock("nova", "/shared/group/reel", "hard", "rendering", 0); err != nil {
		t.Fatal(err)
	}
	capJob(t, f.db, "nova", "video.render", t0.Add(time.Second), nil, "/shared/group/reel/out")
	f.file(t, "group/reel/out/alone.mp4", "x")
	f.at(t, "group/reel/out/alone.mp4", t0.Add(2*time.Second))
	f.now = t0.Add(5 * time.Second)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	f.wantEvent(t, "group/reel/out/alone.mp4", "created", "nova", "capability:video.render (inferred)", "")

	t1 := t0.Add(time.Minute)
	ingest(t, f.m, "atlas", "pre_tool_call", "terminal", map[string]any{"command": "cp draft.mp4 /shared/group/reel/out/"}, "a1", t1)
	f.file(t, "group/reel/out/cut.mp4", "x")
	f.at(t, "group/reel/out/cut.mp4", t1.Add(time.Second))
	f.now = t1.Add(5 * time.Second)
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	f.wantEvent(t, "group/reel/out/cut.mp4", "created", "unknown", "scan", "nova")
	want := []string{"medium unknown: /shared/group/reel/out/cut.mp4 created under nova's hard lock, written by atlas or nova (both busy)"}
	if got := lockFindings(t, f.db); !slices.Equal(got, want) {
		t.Errorf("findings\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A deletion is seen by the scan after it happened, so a short command that ran since the last
// scan and ended before this one still counts: scout's rm under atlas' lock, while atlas' job runs
// over the folder, is not credited to the job (a medium finding naming both).
func TestScanWeighsCommandsSinceTheLastScanForADeletion(t *testing.T) {
	f := newWorkdir(t)
	f.file(t, "sales/plans/draft/a.txt", "a")
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	t0 := f.now
	if _, err := f.w.Lock("atlas", "/shared/sales/plans", "hard", "drafting", 0); err != nil {
		t.Fatal(err)
	}
	capJob(t, f.db, "atlas", "text.upper", t0.Add(time.Second), []string{"/shared/sales/plans/draft"}, "")
	ingest(t, f.m, "scout", "pre_tool_call", "terminal", map[string]any{"command": "rm a.txt"}, "s1", t0.Add(time.Second))
	_ = os.Remove(filepath.Join(f.root, "sales/plans/draft/a.txt"))
	ingest(t, f.m, "scout", "post_tool_call", "terminal", nil, "s1", t0.Add(1500*time.Millisecond))
	f.now = t0.Add(5 * time.Second) // the next scan, 3.5 s after the rm ended
	if err := f.w.Scan(); err != nil {
		t.Fatal(err)
	}
	f.wantEvent(t, "sales/plans/draft/a.txt", "deleted", "unknown", "scan", "atlas")
	want := []string{"medium unknown: /shared/sales/plans/draft/a.txt deleted under atlas's hard lock, written by atlas or scout (both busy)"}
	if got := lockFindings(t, f.db); !slices.Equal(got, want) {
		t.Errorf("findings\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
