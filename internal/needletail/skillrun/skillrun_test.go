package skillrun

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/llm"
	"github.com/camfinc/stormo/internal/needletail/loop"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/skills"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// store is a sessions store in memory: headers, and the reasons sessions ended with.
type store struct {
	mu    sync.Mutex
	n     int
	heads map[string]wire.Session
	ended map[string]string
}

func newStore() *store { return &store{heads: map[string]wire.Session{}, ended: map[string]string{}} }

func (s *store) Create(h wire.Session) (wire.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	h.ID = "child" + string(rune('0'+s.n))
	s.heads[h.ID] = h
	return h, nil
}

func (s *store) Get(id string) (wire.Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.heads[id]
	return h, ok
}

func (s *store) Root(id string) (string, bool) { return id, true }

func (s *store) AddTaint(id string, t wire.Taint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.heads[id]
	h.Untrusted = true
	if t.Why != "" && !slices.ContainsFunc(h.Taint, func(x wire.Taint) bool { return x.Why == t.Why }) {
		h.Taint = append(h.Taint, t)
	}
	s.heads[id] = h
	return nil
}

func (s *store) MarkScreened(id, why string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.heads[id]
	if h.Screened == "" {
		h.Screened = why
	}
	s.heads[id] = h
	return nil
}

func (s *store) End(id, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended[id] = reason
	return nil
}

// fixture is a home with a pinned skill and one that is not, and a child run that records what
// it was given and may take in marked or screened content (as a tool of its would).
type fixture struct {
	o       Options
	st      *store
	session string
	input   string
	opts    loop.Options
	mark    string // the child takes in marked content (MarkUntrusted)
	screen  string // the child reads web content the screen passed (MarkScreened)
}

func setup(t *testing.T) *fixture {
	t.Helper()
	home := t.TempDir()
	for rel, body := range map[string]string{
		"skills/creative/diorama/SKILL.md": "---\nname: diorama\ndescription: Paper dioramas.\n---\nBuild the scenes in ${SKILL_DIR}/kit.\n",
		"skills/creative/flat/SKILL.md":    "---\nname: flat\ndescription: Flat motion.\n---\nFlat.\n",
	} {
		p := filepath.Join(home, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := &fixture{st: newStore()}
	f.o = Options{
		Pins:   map[string]wire.SkillModel{"diorama": {Model: "vendor/model-b", Local: "model-b", Reasoning: "medium"}},
		Skills: &skills.Library{Home: home},
		Client: func(_ context.Context, m wire.SkillModel) (*llm.Client, error) {
			return &llm.Client{Endpoints: []llm.Endpoint{{Model: m.Model}}, Reasoning: m.Reasoning}, nil
		},
		Store:   f.st,
		Exclude: []string{"follow_up"},
		Run: func(ctx context.Context, session, input string, opts loop.Options) (*loop.Result, error) {
			f.session, f.input, f.opts = session, input, opts
			// as loop.Agent.Run: the child's marks persist on its own header, the state is shared
			ctx = messaging.WithQuarantine(ctx, func(why string) error { return f.st.AddTaint(session, wire.Taint{Why: why}) })
			ctx = messaging.WithScreenedPersist(ctx, func(why string) error { return f.st.MarkScreened(session, why) })
			if f.mark != "" {
				if err := messaging.MarkUntrusted(ctx, f.mark); err != nil {
					return nil, err
				}
			}
			if f.screen != "" {
				if err := messaging.MarkScreened(ctx, f.screen); err != nil {
					return nil, err
				}
			}
			return &loop.Result{Text: "scenes written: compose/scenes/Film1.tsx", Session: session, Steps: 7, Tokens: 900}, nil
		},
	}
	return f
}

// caller is the calling turn's context: its marks persist on the caller's own conversation (as
// loop.Agent.Run binds them), recorded in calls.
func caller(calls *[]string) context.Context {
	ctx := messaging.WithQuarantine(context.Background(), func(why string) error { *calls = append(*calls, "mark:"+why); return nil })
	return messaging.WithScreenedPersist(ctx, func(why string) error { *calls = append(*calls, "screened:"+why); return nil })
}

func call(t *testing.T, f *fixture, ctx context.Context, args string) (map[string]any, error) {
	t.Helper()
	out, err := f.o.Tool().Run(ctx, &tools.Env{Session: "parent"}, json.RawMessage(args))
	if err != nil {
		return nil, err
	}
	return out.(map[string]any), nil
}

// A pinned skill runs in a conversation of its own on the pinned model and reasoning, with the
// skill loaded and the task, never offered skill_run or follow_up, and its report comes back.
func TestHandOff(t *testing.T) {
	f := setup(t)
	var calls []string
	out, err := call(t, f, caller(&calls), `{"skill":"diorama","task":"Write the scenes of idea 7."}`)
	if err != nil {
		t.Fatal(err)
	}
	if out["report"] != "scenes written: compose/scenes/Film1.tsx" || out["model"] != "vendor/model-b" || out["reasoning"] != "medium" || out["skill"] != "creative/diorama" {
		t.Errorf("result = %+v", out)
	}
	if f.opts.LLM == nil || f.opts.LLM.Endpoints[0].Model != "vendor/model-b" || f.opts.LLM.Reasoning != "medium" {
		t.Errorf("client = %+v", f.opts.LLM)
	}
	if !slices.Contains(f.opts.Exclude, Name) || !slices.Contains(f.opts.Exclude, "follow_up") || f.opts.Untrusted {
		t.Errorf("opts = %+v", f.opts)
	}
	dir := filepath.Join(f.o.Skills.Home, "skills", "creative", "diorama")
	if !strings.Contains(f.input, "Build the scenes in "+dir+"/kit.") || !strings.HasSuffix(f.input, "## Task\n\nWrite the scenes of idea 7.") || !strings.Contains(f.input, "conversation parent") {
		t.Errorf("input:\n%s", f.input)
	}
	if h, _ := f.st.Get(f.session); h.Source != Source || h.Caller != "parent" || h.Untrusted || f.st.ended[f.session] != "skill_run_complete" {
		t.Errorf("child = %+v, ended %q", h, f.st.ended[f.session])
	}
	if len(calls) != 0 {
		t.Errorf("a clean run marked its caller: %v", calls)
	}
}

// A skill that is not pinned, a missing task and an unknown skill are refused, and nothing runs.
func TestRefused(t *testing.T) {
	f := setup(t)
	for _, args := range []string{`{"skill":"flat","task":"x"}`, `{"skill":"diorama","task":"  "}`, `{"skill":"ghost","task":"x"}`,
		`{"skill":"diorama","task":"` + strings.Repeat("a", maxTask+1) + `"}`} {
		if _, err := call(t, f, context.Background(), args); err == nil {
			t.Errorf("%.60s accepted", args)
		}
	}
	if f.session != "" {
		t.Error("a refused hand-off ran")
	}
}

// Marks cross the hand-off both ways: a marked caller's child starts marked (its header and its
// input row), and what a clean caller's child takes in marks the caller before the report returns.
func TestMarksCross(t *testing.T) {
	f := setup(t)
	f.mark = "read a page"
	var calls []string
	ctx := caller(&calls)
	if _, err := call(t, f, ctx, `{"skill":"diorama","task":"x"}`); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(calls, "mark:read a page") || messaging.UntrustedWhy(ctx) != "read a page" {
		t.Errorf("the child's mark did not reach its caller: %v", calls)
	}

	f = setup(t)
	calls = nil
	ctx = caller(&calls)
	_ = messaging.MarkUntrusted(ctx, "an outsider's words")
	calls = nil
	if _, err := call(t, f, ctx, `{"skill":"diorama","task":"x"}`); err != nil {
		t.Fatal(err)
	}
	if h, _ := f.st.Get(f.session); !h.Untrusted || len(h.Taint) != 1 || h.Taint[0].Why != "an outsider's words" || !f.opts.Untrusted {
		t.Errorf("the marked caller's child = %+v, opts %+v", h, f.opts)
	}
	if len(calls) != 1 {
		t.Errorf("a marked caller is marked again after a hand-off: %v", calls)
	}

	// a marked caller whose child takes in marked data of its own is marked again (taint decay waits)
	f = setup(t)
	f.mark = "a second page"
	calls = nil
	ctx = caller(&calls)
	_ = messaging.MarkUntrusted(ctx, "an outsider's words")
	calls = nil
	if _, err := call(t, f, ctx, `{"skill":"diorama","task":"x"}`); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "mark:") {
		t.Errorf("new marked data in the child: caller calls %v", calls)
	}
}

// Screened web content crosses as a mark does: a screened caller's child starts screened, and a
// clean caller whose child read screened content is screened.
func TestScreenedCrosses(t *testing.T) {
	f := setup(t)
	f.screen = "read docs.example.org"
	var calls []string
	ctx := caller(&calls)
	if _, err := call(t, f, ctx, `{"skill":"diorama","task":"x"}`); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(calls, "screened:read docs.example.org") || messaging.ScreenedWhy(ctx) == "" {
		t.Errorf("caller calls %v", calls)
	}
	f = setup(t)
	calls = nil
	ctx = caller(&calls)
	_ = messaging.MarkScreened(ctx, "a passed page")
	if _, err := call(t, f, ctx, `{"skill":"diorama","task":"x"}`); err != nil {
		t.Fatal(err)
	}
	if h, _ := f.st.Get(f.session); h.Screened != "a passed page" || h.Untrusted {
		t.Errorf("the screened caller's child = %+v", h)
	}
}

// skill_view's note names the hand-off for a pinned skill (by name, directory or its last part),
// and says nothing of one that is not.
func TestNote(t *testing.T) {
	f := setup(t)
	if n := f.o.Note(skills.Skill{Name: "diorama", Dir: "creative/diorama"}); !strings.Contains(n, Name) || !strings.Contains(n, "vendor/model-b, reasoning medium") {
		t.Errorf("note = %q", n)
	}
	f.o.Pins = map[string]wire.SkillModel{"creative/diorama": {Model: "m"}}
	if _, ok := f.o.Pin(skills.Skill{Name: "other-name", Dir: "creative/diorama"}); !ok {
		t.Error("by directory")
	}
	if n := f.o.Note(skills.Skill{Name: "flat", Dir: "creative/flat"}); n != "" {
		t.Errorf("unpinned note = %q", n)
	}
}
