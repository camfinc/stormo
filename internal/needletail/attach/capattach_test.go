package attach

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/sandbox"
	"github.com/camfinc/stormo/internal/needletail/tools"
)

// cap_attach sends a conversation's own upload to a waiting job through the core (never the shared
// space); consume drops it; a marked upload marks the conversation, and a tainted run asks a person.
func TestCapAttach(t *testing.T) {
	home := t.TempDir()
	s := &Store{Home: home}
	video := strings.Repeat("v", 3<<20)
	if _, err := s.Save("convA", Entry{ID: "F1", Name: "clip one.mp4", MIME: "video/mp4", Kind: KindVideo}, []byte(video)); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Save("convA", Entry{ID: "F2", Name: "guest.mp4", MIME: "video/mp4", Kind: KindVideo, Marked: true, Why: "a guest"}, []byte("g"))
	_, _ = s.Save("convB", Entry{ID: "F3", Name: "other.mp4", MIME: "video/mp4", Kind: KindVideo}, []byte("b"))
	type sent struct {
		job  int64
		name string
		n    int
	}
	var got []sent
	tool := s.AttachTool(func(_ context.Context, job int64, name string, body io.Reader, size int64) (json.RawMessage, error) {
		b, _ := io.ReadAll(body)
		if int64(len(b)) != size {
			t.Errorf("sent %d of %d bytes", len(b), size)
		}
		got = append(got, sent{job, name, len(b)})
		return json.RawMessage(`{"status":"queued"}`), nil
	}, false)
	env := &tools.Env{Session: "convA"}
	marked := ""
	ctx := messaging.WithQuarantine(context.Background(), func(why string) error { marked = why; return nil })
	call := func(ctx context.Context, args string) (map[string]any, error) {
		out, err := tool.Run(ctx, env, json.RawMessage(args))
		if err != nil {
			return nil, err
		}
		m, _ := out.(map[string]any)
		return m, nil
	}

	out, err := call(ctx, `{"job":7,"file":"F1","consume":true}`)
	if err != nil || out["consumed"] != true || len(got) != 1 || got[0] != (sent{7, "clip_one.mp4", 3 << 20}) {
		t.Fatalf("attach: %v %v %v", out, err, got)
	}
	if _, err := s.Find("convA", "F1"); err == nil {
		t.Error("consumed, still kept")
	}
	if _, err := call(ctx, `{"job":7,"file":"F3"}`); err == nil {
		t.Error("another conversation's upload sent")
	}
	// a marked upload marks the conversation before anything goes, and the call then waits for a person
	_, err = call(ctx, `{"job":8,"file":"F2"}`)
	var need *messaging.ApprovalNeeded
	if marked == "" || !errors.As(err, &need) {
		t.Errorf("a marked upload: marked %q, %v", marked, err)
	}
	// an already tainted run: a person approves the exact call, nothing goes before
	tainted := messaging.WithUntrusted(messaging.WithQuarantine(context.Background(), func(string) error { return nil }), "read a guest's words")
	s.Save("convA", Entry{ID: "F4", Name: "clean.mp4", MIME: "video/mp4", Kind: KindVideo}, []byte("c"))
	if _, err := call(tainted, `{"job":9,"file":"F4"}`); !errors.As(err, &need) {
		t.Errorf("tainted: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("sent without approval: %v", got)
	}
	// the approved call runs (endorsed)
	if _, err := call(messaging.WithEndorsed(tainted, "A1"), `{"job":9,"file":"F4"}`); err != nil || len(got) != 2 {
		t.Errorf("approved: %v %v", err, got)
	}
	// approvals.marked internal: a tainted run hands the file to its own job, and a marked upload
	// still marks the conversation first
	inside := s.AttachTool(func(_ context.Context, job int64, name string, body io.Reader, size int64) (json.RawMessage, error) {
		b, _ := io.ReadAll(body)
		if int64(len(b)) != size {
			t.Errorf("sent %d of %d bytes", len(b), size)
		}
		got = append(got, sent{job, name, len(b)})
		return json.RawMessage(`{"status":"queued"}`), nil
	}, true)
	if _, err := inside.Run(tainted, env, json.RawMessage(`{"job":10,"file":"F4"}`)); err != nil || len(got) != 3 {
		t.Errorf("internal, tainted: %v %v", err, got)
	}
	marked = ""
	if _, err := inside.Run(ctx, env, json.RawMessage(`{"job":11,"file":"F2"}`)); err != nil || marked == "" || len(got) != 4 {
		t.Errorf("internal, a marked upload: marked %q, %v %v", marked, err, got)
	}
}

// cap_attach path streams a file the agent may read by read_file's rules, and nothing else.
func TestCapAttachPath(t *testing.T) {
	home := t.TempDir()
	s := &Store{Home: home}
	for p, body := range map[string]string{"work/convA/.tmp/luau-1/clip.mp4": strings.Repeat("c", 5<<20), "work/convB/theirs.mp4": "b",
		"memories/RECORDS.md": "private", "sessions/x.jsonl": "x"} {
		full := filepath.Join(home, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var sent []int
	tool := s.AttachTool(func(_ context.Context, job int64, name string, body io.Reader, size int64) (json.RawMessage, error) {
		b, _ := io.ReadAll(body)
		sent = append(sent, len(b))
		return json.RawMessage(`{"status":"queued"}`), nil
	}, false)
	env := &tools.Env{Home: home, Session: "convA", Sandbox: sandbox.Sandbox{Home: home}}
	out, err := tool.Run(context.Background(), env, json.RawMessage(`{"job":4,"path":"work/convA/.tmp/luau-1/clip.mp4"}`))
	if err != nil || len(sent) != 1 || sent[0] != 5<<20 || out.(map[string]any)["file"] != "clip.mp4" {
		t.Fatalf("%v %v %v", out, err, sent)
	}
	for _, args := range []string{`{"job":4,"path":"work/convB/theirs.mp4"}`, `{"job":4,"path":"memories/RECORDS.md"}`, `{"job":4,"path":"sessions/x.jsonl"}`,
		`{"job":4,"path":"../x"}`, `{"job":4,"path":"work/convA/.tmp/luau-1/clip.mp4","file":"F1"}`, `{"job":4,"path":"work/convA/.tmp/luau-1/clip.mp4","consume":true}`} {
		if _, err := tool.Run(context.Background(), env, json.RawMessage(args)); err == nil {
			t.Errorf("%s went", args)
		}
	}
	if _, err := tool.Run(messaging.WithUntrusted(context.Background(), "a guest"), env, json.RawMessage(`{"job":4,"path":"work/convA/.tmp/luau-1/clip.mp4"}`)); err == nil || !strings.Contains(err.Error(), "cannot be made here") {
		t.Errorf("a marked run's file went without a person: %v", err)
	}
	if len(sent) != 1 {
		t.Errorf("sent %v", sent)
	}
}
