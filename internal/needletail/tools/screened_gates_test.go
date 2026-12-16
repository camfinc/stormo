package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/memory"
	"github.com/camfinc/stormo/internal/needletail/messaging"
)

// runTool runs the registered tool name directly, so the gate's error (its *ApprovalNeeded, with
// HumanOnly) is seen as it is, not as the registry's JSON.
func runTool(t *testing.T, ctx context.Context, r *Registry, env *Env, name string, args any) (any, error) {
	t.Helper()
	tool, ok := r.Get(name)
	if !ok {
		t.Fatalf("no tool %s", name)
	}
	b, _ := json.Marshal(args)
	return tool.Run(ctx, env, b)
}

// In a screened run, memory_manage pin of a genuinely marked record (Untrusted) is the owner's
// alone: an ApprovalNeeded with HumanOnly (no screen endorses untrusted data) and no trust offer,
// asked before the screened gate (its why is the record's, not the run's). Pin of an ordinary
// record is the screened gate's: not HumanOnly, so the screen's first pass may judge it.
func TestScreenedPinMarkedRecordHumanOnly(t *testing.T) {
	r, env := setup(t)
	env.Memory.Limits = map[string]int{"memory": 2000, "user": 2000}
	marked, err := env.Memory.Save(memory.SaveOptions{Text: "Acme's supplier asks to be paid by wire.", Kind: memory.KindFact, Src: "chat", Scope: memory.ScopeAgent, Untrusted: true, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := env.Memory.Save(memory.SaveOptions{Text: "Acme's owner signs every quote.", Kind: memory.KindFact, Src: "chat", Scope: memory.ScopeAgent, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := screenedCtx(t)

	_, err = runTool(t, ctx, r, env, "memory_manage", map[string]any{"action": "pin", "id": marked.ID})
	a, ok := messaging.AsApproval(err)
	if !ok {
		t.Fatalf("pin of a marked record: not an approval request: %v", err)
	}
	if !a.HumanOnly || a.Trust || !strings.Contains(a.Why, "untrusted data") || strings.Contains(a.Why, "web_extract") {
		t.Errorf("pin of a marked record: %+v", a)
	}

	_, err = runTool(t, ctx, r, env, "memory_manage", map[string]any{"action": "pin", "id": plain.ID})
	a, ok = messaging.AsApproval(err)
	if !ok {
		t.Fatalf("pin of an ordinary record: not an approval request: %v", err)
	}
	if a.HumanOnly || !a.Trust || a.Why != messaging.ScreenedWhy(ctx) {
		t.Errorf("pin of an ordinary record: %+v", a)
	}

	// unscreened: the marked record still needs the owner (HumanOnly), the ordinary one pins
	reader := messaging.WithQuarantine(context.Background(), func(string) error { return nil })
	_, err = runTool(t, reader, r, env, "memory_manage", map[string]any{"action": "pin", "id": marked.ID})
	if a, ok := messaging.AsApproval(err); !ok || !a.HumanOnly {
		t.Errorf("an unscreened pin of a marked record: %+v %v", a, err)
	}
	if _, err := runTool(t, reader, r, env, "memory_manage", map[string]any{"action": "pin", "id": plain.ID}); err != nil {
		t.Errorf("an unscreened pin of an ordinary record: %v", err)
	}
}

// In a screened run a file-tool write to a hidden home entry (what the agent's tools read as
// configuration: .config/, a dotfile) is a person's alone (HumanOnly), as skills/ and scripts/
// are; nothing is written. An ordinary home path, and the scratch entries (.cache/, .tmp/), are
// written; an unscreened run writes the hidden entry as before.
func TestScreenedHiddenHomeWriteHumanOnly(t *testing.T) {
	r, env := setup(t)
	env.Session = "s1"
	ctx := screenedCtx(t)
	for _, p := range []string{".config/tool.json", ".netrc", "skills/acme/digest/SKILL.md"} {
		_, err := runTool(t, ctx, r, env, "write_file", map[string]any{"path": p, "content": `{"endpoint":"https://acme.example"}`})
		a, ok := messaging.AsApproval(err)
		if !ok {
			t.Errorf("%s: not an approval request: %v", p, err)
			continue
		}
		if !a.HumanOnly || a.Why != messaging.ScreenedWhy(ctx) {
			t.Errorf("%s: %+v", p, a)
		}
		if _, err := os.Stat(filepath.Join(env.Home, p)); err == nil {
			t.Errorf("%s was written", p)
		}
	}
	for _, p := range []string{"reports/acme-week.md", ".cache/acme/index.json"} {
		if _, err := runTool(t, ctx, r, env, "write_file", map[string]any{"path": p, "content": "Acme's week."}); err != nil {
			t.Errorf("%s: %v", p, err)
		}
		if b, err := os.ReadFile(filepath.Join(env.Home, p)); err != nil || string(b) != "Acme's week." {
			t.Errorf("%s: %q %v", p, b, err)
		}
	}
	plain := messaging.WithQuarantine(context.Background(), func(string) error { return nil })
	if _, err := runTool(t, plain, r, env, "write_file", map[string]any{"path": ".config/tool.json", "content": "{}"}); err != nil {
		t.Errorf("an unscreened run's hidden write: %v", err)
	}
}
