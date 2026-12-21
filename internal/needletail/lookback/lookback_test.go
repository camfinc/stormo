package lookback

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// pad makes a body long enough to count.
func pad(body string) string {
	return body + "\n# " + strings.Repeat("x", MinProgram) + "\n"
}

func TestPrograms(t *testing.T) {
	py := pad(`import sqlite3, statistics
from pathlib import Path
import shop_lib as s
db = sqlite3.connect(Path("data") / "shop.db")
rows = db.execute("SELECT o.id FROM orders o JOIN lines l ON l.order_id = o.id").fetchall()
print(s.totals(rows), s.median(rows))`)
	cases := []struct {
		name, command string
		langs         []string
		resources     []string
		ops           []string
	}{
		{"a quoted heredoc", "cd scripts && python3 - <<'PY'\n" + py + "PY\necho done", []string{"python"},
			[]string{"module:shop_lib", "shop.db"}, []string{"shop_lib.median", "shop_lib.totals", "table:lines", "table:orders"}},
		{"an unquoted heredoc, tabs stripped", "python3 <<-EOF\n" + py + "\tEOF", []string{"python"}, nil, nil},
		{"-c", `python3 -c "` + strings.ReplaceAll(py, `"`, `\"`) + `"`, []string{"python"}, []string{"module:shop_lib", "shop.db"}, nil},
		{"a file written and run", "cat > /tmp/x.py <<'EOF'\n" + py + "EOF\npython3 /tmp/x.py", []string{"python"}, nil, nil},
		{"a file written, the redirect after the marker", "cat <<'EOF' > x.py\n" + py + "EOF\ncd . && python3 x.py --all", []string{"python"}, nil, nil},
		{"a file written and not run (a draft)", "cat > draft.py <<'EOF'\n" + py + "EOF\nls", nil, nil, nil},
		{"a file written, then only shown", "cat > draft.py <<'EOF'\n" + py + "EOF\ncat draft.py && ls draft.py", nil, nil, nil},
		{"an interpreter's heredoc, its output to a file", "python3 - <<'PY' > generated.py\n" + py + "PY", []string{"python"}, nil, nil},
		{"two -c on one line, each its own database", `python3 -c "` + strings.ReplaceAll(pad(`import sqlite3, sys
print(sqlite3.connect(sys.argv[1]).execute('SELECT 1 FROM orders').fetchall())`), `"`, `'`) + `" a.db && python3 -c "` + strings.ReplaceAll(pad(`import sqlite3, sys
print(sqlite3.connect(sys.argv[1]).execute('SELECT 1 FROM stock').fetchall())`), `"`, `'`) + `" b.db`, []string{"python", "python"}, []string{"a.db"}, nil},
		{"a -c example inside a heredoc's body", "cat > notes.md <<'EOF'\n" + `Run: python3 -c "` + strings.ReplaceAll(py, `"`, `'`) + `"` + "\nEOF", nil, nil, nil},
		{"-c with its database outside the script", `sqlite_tool=1 python3 -c "` + strings.ReplaceAll(pad(`import sqlite3, sys
print(sqlite3.connect(sys.argv[1]).execute('SELECT 1 FROM orders').fetchall())`), `"`, `'`) + `" data/shop.db`, []string{"python"}, []string{"shop.db"}, []string{"table:orders"}},
		{"sqlite3's heredoc", "sqlite3 shop.db <<'SQL'\n" + pad("SELECT id FROM orders;") + "SQL", []string{"sqlite"}, []string{"shop.db"}, []string{"table:orders"}},
		{"node -e", `node -e '` + pad(`const lib = require("./lib/render.js"); lib.frame(1); fetch("https://api.example.com/v1")`) + `'`, []string{"node"},
			[]string{"host:api.example.com", "module:render"}, []string{"render.frame"}},
		{"a one-liner", `python3 -c "print(1)"`, nil, nil, nil},
		{"a heredoc to cat that is no program", "cat > notes.md <<'EOF'\n" + pad("# notes") + "EOF", nil, nil, nil},
		{"the system's modules only", "python3 - <<'PY'\n" + pad(`import json, shutil
from pathlib import Path
d = json.loads(Path("a.json").read_text())
shutil.copy2("a.png", "b.png")`) + "PY", []string{"python"}, nil, []string{"file:json", "file:png", "json.loads", "shutil.copy2"}},
	}
	for _, c := range cases {
		ps := Programs(c.command)
		var langs []string
		for _, p := range ps {
			langs = append(langs, p.Lang)
		}
		if !slices.Equal(langs, c.langs) {
			t.Errorf("%s: languages %v, want %v", c.name, langs, c.langs)
			continue
		}
		if len(ps) == 0 {
			continue
		}
		if c.resources != nil && !slices.Equal(ps[0].Resources, c.resources) {
			t.Errorf("%s: resources %v, want %v", c.name, ps[0].Resources, c.resources)
		}
		if c.ops != nil && !slices.Equal(ps[0].Ops, c.ops) {
			t.Errorf("%s: ops %v, want %v", c.name, ps[0].Ops, c.ops)
		}
		if slices.ContainsFunc(ps[0].Ops, func(o string) bool { return o == "table:pathlib" }) {
			t.Errorf("%s: Python's from … import read as a table", c.name)
		}
	}
}

func TestGroup(t *testing.T) {
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	p := func(resources, ops []string, hash string) Program {
		return Program{Lang: "python", Size: 300, Resources: resources, Ops: ops, Hash: hash}
	}
	shop := []string{"shop.db"}
	uses := []Use{
		// one hourly job, three runs in a day: three conversations, one job, one day
		{Program: p(shop, []string{"table:orders", "table:lines"}, "a"), Root: "cron-1", Job: "job1", At: base},
		{Program: p(shop, []string{"table:orders", "table:lines"}, "b"), Root: "cron-2", Job: "job1", At: base.Add(time.Hour)},
		{Program: p(shop, []string{"table:orders"}, "c"), Root: "cron-3", Job: "job1", At: base.Add(2 * time.Hour), Failed: true},
		// the same database, other work: its own theme
		{Program: p(shop, []string{"table:stock"}, "d"), Root: "dm", At: base.Add(24 * time.Hour)},
		{Program: p(nil, nil, "e"), Root: "dm", At: base.Add(48 * time.Hour)},
	}
	th := Group(uses)
	if len(th) != 3 {
		t.Fatalf("themes %+v", th)
	}
	first := th[0]
	if first.Key != "shop.db" || first.Programs != 3 || first.Roots != 3 || first.Jobs != 1 || first.Days != 1 || first.Failed != 1 || first.Distinct != 3 {
		t.Errorf("first theme %+v", first)
	}
	if !first.Repeated() {
		t.Error("three conversations is repeated")
	}
	if th[1].Repeated() || th[2].Repeated() {
		t.Error("a theme of one conversation is not repeated")
	}
}

// session writes a session file as the runtime does: a header line, then message lines.
func session(t *testing.T, dir, id string, head map[string]any, rows ...map[string]any) {
	t.Helper()
	head["id"], head["v"] = id, 1
	var b strings.Builder
	for _, r := range append([]map[string]any{head}, rows...) {
		line, _ := json.Marshal(r)
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func terminal(id, at, command string) map[string]any {
	args, _ := json.Marshal(map[string]string{"command": command})
	return map[string]any{"role": "assistant", "at": at, "tool_calls": []map[string]string{{"id": id, "name": "terminal", "arguments": string(args)}}}
}

func result(id, at string, code int) map[string]any {
	out, _ := json.Marshal(map[string]any{"output": "", "exit_code": code})
	return map[string]any{"role": "tool", "at": at, "tool_call_id": id, "content": string(out)}
}

func TestScan(t *testing.T) {
	dir := t.TempDir()
	script := "python3 - <<'PY'\n" + pad("import sqlite3\nsqlite3.connect('shop.db').execute('SELECT * FROM orders')") + "PY"
	at := func(d int) string { return time.Date(2026, 12, 10+d, 12, 0, 0, 0, time.UTC).Format(time.RFC3339Nano) }
	session(t, dir, "cron-aaaaaaaaaaaa-20261210T120000", map[string]any{"source": "cron"},
		terminal("c1", at(0), script), result("c1", at(0), 0))
	session(t, dir, "cron-aaaaaaaaaaaa-20261211T120000", map[string]any{"source": "cron"},
		terminal("c1", at(1), script), result("c1", at(1), 1), map[string]any{"role": "assistant", "at": at(1), "content": "done"})
	// a conversation continued after compaction: one conversation, and the call compaction
	// carried into the next session (c1, as it was) counts once
	session(t, dir, "dm-1", map[string]any{"source": "slack"}, terminal("c1", at(2), script), result("c1", at(2), 0))
	session(t, dir, "dm-1-b", map[string]any{"source": "slack", "parent": "dm-1"}, map[string]any{"role": "system", "at": at(3), "content": "summary"},
		terminal("c1", at(2), script), result("c1", at(2), 0), terminal("c2", at(3), script), result("c2", at(3), 0))
	// a scheduled run compacted: its child (a new name) is still the job's run
	session(t, dir, "cron-bbbbbbbbbbbb-20261212T120000", map[string]any{"source": "cron"}, map[string]any{"role": "user", "at": at(2), "content": "go"})
	session(t, dir, "20261212_130000_abcdef", map[string]any{"source": "cron", "parent": "cron-bbbbbbbbbbbb-20261212T120000"},
		map[string]any{"role": "assistant", "at": at(2), "content": "done"})
	// call ids repeat across answers (call_0): two programs, the failed one its own
	session(t, dir, "dm-4", map[string]any{"source": "slack"}, terminal("call_0", at(4), script), result("call_0", at(4), 0),
		terminal("call_0", at(4), strings.Replace(script, "orders", "orders o JOIN lines l", 1)), result("call_0", at(4), 2))
	// marked in its continuation: the whole conversation is left out, its first session too
	session(t, dir, "dm-3", map[string]any{"source": "slack"}, terminal("c1", at(2), script), result("c1", at(2), 0))
	session(t, dir, "dm-3-b", map[string]any{"source": "slack", "parent": "dm-3", "untrusted": true}, map[string]any{"role": "system", "at": at(3), "content": "summary"})
	// marked: left out, whatever it ran
	session(t, dir, "dm-2", map[string]any{"source": "slack"}, map[string]any{"role": "user", "at": at(2), "content": "x", "untrusted": true},
		terminal("c1", at(2), script))
	// before since: not counted
	session(t, dir, "dm-old", map[string]any{"source": "slack"}, terminal("c1", "2026-11-01T00:00:00Z", script))
	// a torn last line, as a runtime writing it leaves it
	f, err := os.OpenFile(filepath.Join(dir, "dm-1-b.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"role":"assistant","at":"2026-12`)
	f.Close()

	rep, err := Scan(dir, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sessions != 7 || rep.Marked != 2 || rep.Programs != 6 {
		t.Errorf("conversations %d (want 7), marked %d (2), programs %d (6)", rep.Sessions, rep.Marked, rep.Programs)
	}
	if len(rep.Themes) != 1 {
		t.Fatalf("themes %+v", rep.Themes)
	}
	th := rep.Themes[0]
	if th.Roots != 4 || th.Programs != 6 || th.Jobs != 1 || th.Days != 5 || th.Failed != 2 || th.Distinct != 2 {
		t.Errorf("theme %+v (want 4 conversations, 6 programs, 1 job, 5 days, 2 failed, 2 texts)", th)
	}
	if len(rep.Jobs) != 2 || rep.Jobs[0].ID != "aaaaaaaaaaaa" || rep.Jobs[0].Runs != 2 || rep.Jobs[0].ProgramsPerRun != 1 || rep.Jobs[0].MedianCalls != 1 ||
		rep.Jobs[1].ID != "bbbbbbbbbbbb" || rep.Jobs[1].Runs != 1 {
		t.Errorf("jobs %+v", rep.Jobs)
	}
}
