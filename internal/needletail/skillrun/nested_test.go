package skillrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/config"
	"github.com/camfinc/stormo/internal/needletail/llm"
	"github.com/camfinc/stormo/internal/needletail/loop"
	"github.com/camfinc/stormo/internal/needletail/memory"
	"github.com/camfinc/stormo/internal/needletail/sandbox"
	"github.com/camfinc/stormo/internal/needletail/sessions"
	"github.com/camfinc/stormo/internal/needletail/skills"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// nested is a real agent whose model hands the diorama over at once; child answers the pinned
// model's requests (r ends when the runtime cancels the call).
func nested(t *testing.T, child func(r *http.Request) string) *loop.Agent {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var q struct {
			Model    string `json:"model"`
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &q)
		w.Header().Set("Content-Type", "text/event-stream")
		reply := "done"
		if q.Model == "model-b" {
			reply = child(r)
		} else if len(q.Messages) > 0 && q.Messages[len(q.Messages)-1].Role == "user" {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"skill_run","arguments":"{\"skill\":\"diorama\",\"task\":\"x\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"content":%q},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n", reply)
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	dir := filepath.Join(home, "skills", "creative", "diorama")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: diorama\ndescription: Paper dioramas.\n---\nKit.\n"), 0o644)
	_ = os.WriteFile(filepath.Join(home, "SOUL.md"), []byte("# Atlas"), 0o644)
	store, err := sessions.Open(filepath.Join(home, "sessions"), nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Home: home}
	cfg.Limits = wire.Limits{Turns: 5, CommandTimeout: 10}
	lib := &skills.Library{Home: home}
	a := &loop.Agent{Cfg: cfg, LLM: &llm.Client{Endpoints: []llm.Endpoint{{BaseURL: srv.URL, Key: "k", Model: "model-a"}}}, Store: store,
		Tools: tools.NewRegistry(tools.Builtins()...),
		Env:   tools.Env{Home: home, Sandbox: sandbox.Sandbox{Home: home}, CommandTimeout: 10 * time.Second, Skills: lib, Memory: &memory.Store{Home: home, Limits: map[string]int{"memory": 2200, "user": 1375}}}}
	a.Tools.Add(Options{Pins: map[string]wire.SkillModel{"diorama": {Model: "model-b"}}, Skills: lib, Store: store, Run: a.Run,
		Client: func(_ context.Context, m wire.SkillModel) (*llm.Client, error) {
			return &llm.Client{Endpoints: []llm.Endpoint{{BaseURL: srv.URL, Key: "k", Model: m.Model}}}, nil
		}}.Tool())
	return a
}

// A hand-off runs inside its caller's turn without waiting on it, many callers at once too (the
// turns' learning locks are few: each caller and its child share one).
func TestNestedRunsDoNotWaitOnEachOther(t *testing.T) {
	a := nested(t, func(*http.Request) string { return "report" })
	var wg sync.WaitGroup
	done := make(chan struct{})
	for i := range 80 { // more turns than locks
		id := fmt.Sprintf("s%d", i)
		if _, err := a.Store.Create(wire.Session{ID: id}); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, err := a.Run(context.Background(), id, "hi", loop.Options{}); err != nil || res.Text != "done" {
				t.Errorf("%s: %+v %v", id, res, err)
			}
		}()
	}
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("nested runs wait on each other")
	}
}

// Stopping the caller's turn stops its hand-off's model call, and the child's conversation ends.
func TestStopReachesTheChild(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	a := nested(t, func(r *http.Request) string {
		close(started)
		<-r.Context().Done()
		close(stopped)
		return ""
	})
	_, _ = a.Store.Create(wire.Session{ID: "s1"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan error, 1)
	go func() { _, err := a.Run(ctx, "s1", "hi", loop.Options{}); out <- err }()
	<-started
	cancel()
	for what, ch := range map[string]chan struct{}{"the child's model call": stopped} {
		select {
		case <-ch:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s goes on after the stop", what)
		}
	}
	select {
	case err := <-out:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the caller's turn: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the caller's turn goes on after the stop")
	}
}
