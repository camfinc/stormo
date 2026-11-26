package attach

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/sandbox"
	"github.com/camfinc/stormo/internal/needletail/tools"
)

// file_share puts a conversation's own upload in the shared space for another agent: at
// handoffs/<to>/ or a path of the agent's; never a marked upload, never outside its layers, no
// overwrite unless asked; a tainted run's write waits for a person; the core is told of the write.
func TestFileShare(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	group := filepath.Join(base, "shared", "group")
	unit := filepath.Join(base, "shared", "studio")
	other := filepath.Join(base, "shared", "ops")
	for _, d := range []string{home, group, unit, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := &Store{Home: home}
	photo := []byte("\xff\xd8\xff jpeg bytes")
	if _, err := s.Save("convA", Entry{ID: "api-1", Name: "photo one.jpeg", MIME: "image/jpeg", Kind: KindImage}, photo); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Save("convA", Entry{ID: "api-2", Name: "guest.jpeg", MIME: "image/jpeg", Kind: KindImage, Marked: true, Why: "a guest"}, []byte("g"))
	_, _ = s.Save("convB", Entry{ID: "api-3", Name: "other.jpeg", MIME: "image/jpeg", Kind: KindImage}, []byte("b"))
	var noted []string
	env := &tools.Env{Home: home, Session: "convA", Sandbox: sandbox.Sandbox{Home: home, Shared: []string{group, unit}},
		SharedWrite: func(_ context.Context, real string) { noted = append(noted, real) }}
	tool := s.ShareTool()
	ctx := messaging.WithQuarantine(context.Background(), func(string) error { return nil })
	call := func(ctx context.Context, args string) (map[string]any, error) {
		out, err := tool.Run(ctx, env, json.RawMessage(args))
		if err != nil {
			return nil, err
		}
		m, _ := out.(map[string]any)
		return m, nil
	}
	realGroup, _ := filepath.EvalSymlinks(group)

	// to: the group's handoffs/<to>/, under the upload's safe name; the core is told
	out, err := call(ctx, `{"file":"api-1","to":"designer"}`)
	want := filepath.Join(realGroup, Handoffs, "designer", "photo_one.jpeg")
	if err != nil || out["path"] != want || out["bytes"] != len(photo) {
		t.Fatalf("to: %v %v", out, err)
	}
	if b, _ := os.ReadFile(want); string(b) != string(photo) || len(noted) != 1 || noted[0] != want {
		t.Errorf("written %q, noted %v", b, noted)
	}
	// no overwrite unless asked
	if _, err := call(ctx, `{"file":"api-1","to":"designer"}`); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("overwritten without asking: %v", err)
	}
	if _, err := call(ctx, `{"file":"api-1","to":"designer","overwrite":true}`); err != nil {
		t.Errorf("overwrite: %v", err)
	}
	// path: a folder of the agent's unit (ending in /) takes the given name
	out, err = call(ctx, `{"file":"photo one.jpeg","path":"`+unit+`/in/","name":"ref.jpeg"}`)
	if err != nil || !strings.HasSuffix(out["path"].(string), filepath.Join("studio", "in", "ref.jpeg")) {
		t.Errorf("path: %v %v", out, err)
	}
	// outside the agent's layers: another unit's directory, its home
	for _, p := range []string{other + "/x.jpeg", filepath.Join(home, "x.jpeg"), "notes/x.jpeg"} {
		if _, err := call(ctx, `{"file":"api-1","path":"`+p+`"}`); err == nil {
			t.Errorf("%s written", p)
		}
	}
	// arguments: to or path, an agent id
	for _, args := range []string{`{"file":"api-1"}`, `{"file":"api-1","to":"designer","path":"` + group + `/x"}`, `{"file":"api-1","to":"../designer"}`} {
		if _, err := call(ctx, args); err == nil {
			t.Errorf("%s accepted", args)
		}
	}
	// another conversation's upload is never reached; a marked one is refused, nothing written
	if _, err := call(ctx, `{"file":"api-3","to":"designer"}`); err == nil {
		t.Error("another conversation's upload shared")
	}
	if _, err := call(ctx, `{"file":"api-2","to":"designer"}`); err == nil || !strings.Contains(err.Error(), "cap_attach") {
		t.Errorf("a marked upload: %v", err)
	}
	if _, err := os.Stat(filepath.Join(realGroup, Handoffs, "designer", "guest.jpeg")); err == nil {
		t.Error("a marked upload written")
	}
	// a tainted run: a person approves the exact call, nothing written before; the approved one runs
	tainted := messaging.WithUntrusted(ctx, "read a guest's words")
	_, err = call(tainted, `{"file":"api-1","to":"analyst"}`)
	var need *messaging.ApprovalNeeded
	if !errors.As(err, &need) {
		t.Errorf("tainted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(realGroup, Handoffs, "analyst")); err == nil {
		t.Error("written before approval")
	}
	if _, err := call(messaging.WithEndorsed(tainted, "A1"), `{"file":"api-1","to":"analyst"}`); err != nil {
		t.Errorf("approved: %v", err)
	}
}
