package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/jail"
	"github.com/camfinc/stormo/internal/needletail/memory"
	"github.com/camfinc/stormo/internal/needletail/messaging"
)

// screenedCtx is a run that took in web content the entry screen passed (no mark).
func screenedCtx(t *testing.T) context.Context {
	t.Helper()
	ctx := messaging.WithQuarantine(context.Background(), func(string) error { return nil })
	if err := messaging.MarkScreened(ctx, "read a page the screen passed (web_extract)"); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// callCtx is call with the run's ctx.
func callCtx(t *testing.T, ctx context.Context, r *Registry, env *Env, name string, args any) (map[string]any, bool) {
	t.Helper()
	b, _ := json.Marshal(args)
	out, failed := r.Call(ctx, env, name, string(b))
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("%s: result is not JSON: %s", name, out)
	}
	return m, failed
}

func needsPerson(m map[string]any, failed bool) bool {
	e, _ := m["error"].(string)
	return failed && strings.Contains(e, "needs a person's approval")
}

// AuthorityWhy: the mark first, else the run's screened web content, else the conversation's
// (env.Screened); nothing in an approved action or a run that took none in.
func TestAuthorityWhy(t *testing.T) {
	_, env := setup(t)
	env.Session = "s1"
	plain := messaging.WithQuarantine(context.Background(), func(string) error { return nil })
	if why := AuthorityWhy(plain, env); why != "" {
		t.Errorf("a plain run: %q", why)
	}
	if why := AuthorityWhy(screenedCtx(t), env); !strings.Contains(why, "web_extract") {
		t.Errorf("a screened run: %q", why)
	}
	env.Screened = func(_ context.Context, s string) string {
		if s == "s1" {
			return "read a page"
		}
		return ""
	}
	if why := AuthorityWhy(plain, env); why != messaging.ScreenedConversation {
		t.Errorf("a screened conversation: %q", why)
	}
	env.Untrusted = func(context.Context, string) string { return "unverified words you may not obey" }
	if why := AuthorityWhy(plain, env); !strings.Contains(why, "may not obey") {
		t.Errorf("the mark comes first: %q", why)
	}
	if why := AuthorityWhy(messaging.WithEndorsed(screenedCtx(t), "ap1"), env); why != "" {
		t.Errorf("an approved action: %q", why)
	}
}

// A screened, unmarked run writes skills/ and scripts/ (which run later as the agent's own) only
// with a person; the rest of the home and /shared stay writable.
func TestScreenedWritesToRunLaterNeedAPerson(t *testing.T) {
	r, env := setup(t)
	env.Session = "s1"
	ctx := screenedCtx(t)
	for _, p := range []string{"skills/acme/digest/SKILL.md", "scripts/report.sh", "Skills/x.md"} {
		if m, failed := callCtx(t, ctx, r, env, "write_file", map[string]any{"path": p, "content": "echo hi"}); !needsPerson(m, failed) {
			t.Errorf("%s: %v", p, m)
		}
		if _, err := os.Stat(filepath.Join(env.Home, p)); err == nil {
			t.Errorf("%s was written", p)
		}
	}
	for _, p := range []string{"notes/acme.md", filepath.Join(env.Sandbox.Shared[0], "acme.md")} {
		if m, failed := callCtx(t, ctx, r, env, "write_file", map[string]any{"path": p, "content": "a note"}); failed {
			t.Errorf("%s refused: %v", p, m)
		}
	}
	// the conversation's screened content (env.Screened) holds the same gate in a fresh run
	env.Screened = func(context.Context, string) string { return "read a page" }
	if m, failed := call(t, r, env, "write_file", map[string]any{"path": "scripts/run.sh", "content": "x"}); !needsPerson(m, failed) {
		t.Errorf("screened conversation: %v", m)
	}
	// unscreened: written
	env.Screened = nil
	if m, failed := call(t, r, env, "write_file", map[string]any{"path": "scripts/run.sh", "content": "x"}); failed {
		t.Errorf("an unscreened run's script: %v", m)
	}
}

// skill_manage in a screened run needs a person, whatever the action.
func TestScreenedSkillManageNeedsAPerson(t *testing.T) {
	r, env := setup(t)
	md := "---\nname: digest\ndescription: Digest Acme's week.\n---\nSummarise.\n"
	m, failed := callCtx(t, screenedCtx(t), r, env, "skill_manage", map[string]any{"action": "create", "name": "digest", "category": "acme", "content": md})
	if !needsPerson(m, failed) || !strings.Contains(m["error"].(string), "skill_manage create") {
		t.Errorf("create: %v", m)
	}
	if _, err := os.Stat(filepath.Join(env.Home, "skills", "acme", "digest")); err == nil {
		t.Error("the skill was made")
	}
}

// Memory in a screened run: nothing goes to the always-shown memory (hot save, memory tool, pin)
// without a person; a plain save keeps Web provenance (a later search shows web: true and takes
// it in as screened); it may change its Web records, never another record.
func TestScreenedMemory(t *testing.T) {
	r, env := setup(t)
	env.Memory.Limits = map[string]int{"memory": 2000, "user": 2000}
	ctx := screenedCtx(t)
	if m, failed := callCtx(t, ctx, r, env, "memory_manage", map[string]any{"action": "save", "text": "Acme's ferry runs daily.", "hot": true}); !needsPerson(m, failed) {
		t.Errorf("hot save: %v", m)
	}
	if m, failed := callCtx(t, ctx, r, env, "memory", map[string]any{"action": "add", "target": "memory", "content": "Acme ships on Fridays."}); !needsPerson(m, failed) {
		t.Errorf("memory add: %v", m)
	}
	m, failed := callCtx(t, ctx, r, env, "memory_manage", map[string]any{"action": "save", "text": "Acme's spring timetable starts on 1 March.", "scope": "agent", "force": true})
	if failed || m["status"] != memory.StatusCreated || m["untrusted"] == true {
		t.Fatalf("save: %v", m)
	}
	webID, _ := m["id"].(string)
	if recs, _ := os.ReadFile(filepath.Join(env.Home, "memories/RECORDS.md")); !strings.Contains(string(recs), `"web":true`) {
		t.Errorf("records:\n%s", recs)
	}
	// a later, unscreened reader: shown web: true, and takes it in as screened (no mark)
	reader := messaging.WithQuarantine(context.Background(), func(string) error { return nil })
	if m, failed := callCtx(t, reader, r, env, "memory_search", map[string]any{"query": "spring timetable"}); failed || !strings.Contains(mustJSON(m), `"web":true`) {
		t.Errorf("search: %v", m)
	}
	if messaging.ScreenedWhy(reader) == "" || messaging.UntrustedWhy(reader) != "" {
		t.Errorf("the reader: screened %q, marked %q", messaging.ScreenedWhy(reader), messaging.UntrustedWhy(reader))
	}
	own, err := env.Memory.Save(memory.SaveOptions{Text: "Acme's owner signs every quote.", Kind: memory.KindFact, Src: "chat", Scope: memory.ScopeAgent, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{"action": "update", "id": own.ID, "importance": 5},
		{"action": "delete", "id": own.ID},
		{"action": "pin", "id": webID},
		{"action": "pin", "id": own.ID},
	} {
		if m, failed := callCtx(t, ctx, r, env, "memory_manage", args); !needsPerson(m, failed) {
			t.Errorf("%v: %v", args, m)
		}
	}
	if m, failed := callCtx(t, ctx, r, env, "memory_manage", map[string]any{"action": "update", "id": webID, "importance": 4}); failed {
		t.Errorf("update of its own web record: %v", m)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// The screened jail: the tainted jail's read-only home, with the shared layers writable; the
// tainted one keeps them read-only.
func TestScreenedCommandEnvSharedWritable(t *testing.T) {
	_, env := setup(t)
	env.Session = "conv1"
	env.Jail = &jail.Launcher{Self: "/runtime", Spec: jail.Spec{Home: env.Home, Shared: env.Sandbox.Shared}}
	screened, err := readOnlyCommandEnv(env, "x", true)
	if err != nil {
		t.Fatal(err)
	}
	if !screened.Jail.Spec.ReadOnlyHome || !screened.Jail.Spec.SharedWritable || env.Jail.Spec.SharedWritable {
		t.Errorf("screened spec %+v, trusted %+v", screened.Jail.Spec, env.Jail.Spec)
	}
	tainted, err := readOnlyCommandEnv(env, "x", false)
	if err != nil {
		t.Fatal(err)
	}
	if !tainted.Jail.Spec.ReadOnlyHome || tainted.Jail.Spec.SharedWritable {
		t.Errorf("tainted spec %+v", tainted.Jail.Spec)
	}
}

// A screened run's command says what its jail allows, so its start directory is not read as the
// mark; a marked run's and a plain one's say nothing of it.
func TestScreenedNote(t *testing.T) {
	_, env := setup(t)
	env.Session = "conv1"
	env.Jail = &jail.Launcher{Self: "/runtime", Spec: jail.Spec{Home: env.Home, Shared: env.Sandbox.Shared}}
	screened, err := readOnlyCommandEnv(env, "read a page", true)
	if err != nil {
		t.Fatal(err)
	}
	note := screenedNote(screened, screened.WorkDir)
	for _, want := range []string{"not marked", "started in " + screened.WorkDir, env.Sandbox.Shared[0], "without the network"} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q: %s", want, note)
		}
	}
	if got := joinNotes(noteBackground, note); !strings.HasPrefix(got, noteBackground+"; ") {
		t.Errorf("joined: %s", got)
	}
	marked, err := readOnlyCommandEnv(env, "may not obey", false)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := screenedNote(marked, marked.WorkDir), screenedNote(env, env.Home); a != "" || b != "" {
		t.Errorf("marked %q, plain %q", a, b)
	}
}
