package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/memory"
	"github.com/camfinc/stormo/internal/needletail/sessions"
	"github.com/camfinc/stormo/internal/needletail/skillrun"
	"github.com/camfinc/stormo/internal/needletail/slack/slacktest"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// handOffModel is an OpenAI-compatible server for both models: it records every request as it came
// on the wire and answers with next.
type handOffModel struct {
	mu   sync.Mutex
	reqs []handOffReq
	next func(q handOffReq) (tool string, args any, reply string)
}

type handOffReq struct {
	Model     string      `json:"model"`
	Reasoning string      `json:"reasoning_effort"`
	Messages  []scriptMsg `json:"messages"`
	Tools     []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

func (q handOffReq) offers(name string) bool {
	for _, t := range q.Tools {
		if t.Function.Name == name {
			return true
		}
	}
	return false
}

func (m *handOffModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	var q handOffReq
	_ = json.NewDecoder(r.Body).Decode(&q)
	m.mu.Lock()
	m.reqs = append(m.reqs, q)
	n := len(m.reqs)
	m.mu.Unlock()
	tool, args, reply := m.next(q)
	w.Header().Set("Content-Type", "text/event-stream")
	if tool != "" {
		a, _ := json.Marshal(args)
		as, _ := json.Marshal(string(a))
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_h%d","type":"function","function":{"name":%q,"arguments":%s}}]},"finish_reason":"tool_calls"}]}`+"\n\n", n, tool, as)
	} else {
		b, _ := json.Marshal(reply)
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"content":%s},"finish_reason":"stop"}]}`+"\n\n", b)
	}
	fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`+"\n\ndata: [DONE]\n\n")
}

func (m *handOffModel) on(model string) []handOffReq {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []handOffReq
	for _, q := range m.reqs {
		if q.Model == model {
			out = append(out, q)
		}
	}
	return out
}

// A pinned skill handed over for real, in serve: a DM's turn calls skill_run, the child runs on the
// pinned model and effort (as the wire has them) without skill_run, follow_up or voice, its risky command is
// refused with no card to anyone, what it remembers is the DM's alone, and its report is the
// caller's to answer with. The turn's own model keeps its own effort.
func TestServeHandOff(t *testing.T) {
	m := &handOffModel{}
	m.next = func(q handOffReq) (string, any, string) {
		user, after := lastUser(q.Messages)
		results := 0
		for _, x := range q.Messages {
			if x.Role == "tool" {
				results++
			}
		}
		switch {
		case q.Model == "vendor/model-b" && results == 0:
			return "terminal", map[string]any{"command": "echo RISKYMARKER >> risky.txt"}, ""
		case q.Model == "vendor/model-b" && results == 1:
			return "memory_manage", map[string]any{"action": "save", "text": "The film opens on the teak deck."}, ""
		case q.Model == "vendor/model-b":
			return "", nil, "REPORT: scenes written"
		case after != nil:
			return "", nil, "Handed over. " + after.text()
		case strings.Contains(user, "film"):
			return skillrun.Name, map[string]any{"skill": "diorama", "task": "Write the scenes of idea 7."}, ""
		}
		return "", nil, "ok"
	}
	srv := httptest.NewServer(m)
	defer srv.Close()
	r := newApprovalRig(t, "reasoning: high\nskill_models:\n    diorama: {model: vendor/model-b, reasoning: medium}\napprovals:\n    commands: [{name: marker, pattern: RISKYMARKER}]\n", approvalScript)
	cfgPath := filepath.Join(r.home, "needletail.yaml")
	cfg, _ := os.ReadFile(cfgPath)
	lines := strings.Split(string(cfg), "\n")
	for i, l := range lines {
		if k := strings.Index(l, "base_url:"); k >= 0 {
			lines[i] = l[:k] + "base_url: " + srv.URL + "/v1"
		}
	}
	_ = os.WriteFile(cfgPath, []byte(strings.Join(lines, "\n")), 0o644)
	dir := filepath.Join(r.home, "skills", "creative", "diorama")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: diorama\ndescription: Paper dioramas.\n---\nUse the paper kit.\n"), 0o644)
	r.start()
	defer r.srv.stop()
	const dm = "D0TEAMMATE1"
	r.fake.Send("h1", slacktest.Event{Channel: dm, ChannelType: "im", User: teammate, Text: "make the film", TS: "1700000200.000100"})
	waitFor(t, "the caller's reply", 20*time.Second, func() bool { return len(r.postsTo(dm, "REPORT: scenes written")) == 1 })

	child := m.on("vendor/model-b")
	if len(child) != 3 {
		t.Fatalf("%d requests on the pinned model, want 3", len(child))
	}
	for _, q := range child {
		if q.Reasoning != "medium" || q.offers(skillrun.Name) || q.offers("follow_up") || q.offers("voice") || !q.offers("terminal") {
			t.Errorf("child request: effort %q, tools %+v", q.Reasoning, q.Tools)
		}
	}
	if in, _ := lastUser(child[0].Messages); !strings.Contains(in, "Use the paper kit.") || !strings.Contains(in, "Write the scenes of idea 7.") {
		t.Errorf("child input: %s", in)
	}
	if _, after := lastUser(child[1].Messages); after == nil || !strings.Contains(after.text(), "no person to approve it") {
		t.Errorf("the risky command's answer: %+v", after)
	}
	if _, err := os.Stat(filepath.Join(r.home, "risky.txt")); err == nil {
		t.Error("the risky command ran")
	}
	if c := r.cards(); len(c) != 0 {
		t.Errorf("a hand-off asked a person: %+v", c)
	}
	callerModels := 0
	m.mu.Lock()
	for _, q := range m.reqs {
		if q.Model != "vendor/model-b" {
			callerModels++
			if q.Reasoning != "high" || !q.offers(skillrun.Name) {
				t.Errorf("the caller's own request: model %s effort %q", q.Model, q.Reasoning)
			}
		}
	}
	m.mu.Unlock()
	if callerModels < 2 {
		t.Errorf("%d requests on the agent's own model", callerModels)
	}
	rec, _ := os.ReadFile(filepath.Join(r.home, "memories", "RECORDS.md"))
	if !strings.Contains(string(rec), "The film opens on the teak deck.") || !strings.Contains(string(rec), memory.DMScope(teammate)) {
		t.Errorf("what the hand-off saved is not the DM's:\n%s", rec)
	}
}

// A hand-off's conversation speaks for its caller's: its audience, the jobs' origin and what
// session_search may see, and is found only by who may see the caller's; one whose caller is gone
// is no one's but the owner's.
func TestHandOffConversation(t *testing.T) {
	store, err := sessions.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []wire.Session{{ID: "slack-D0ANA-dm", Source: "slack"}, {ID: "slack-D0BOB-dm", Source: "slack"}, {ID: "api-1", Source: "api"},
		{ID: "cron-1", Source: "cron"}, {ID: "h-ana", Source: skillrun.Source, Caller: "slack-D0ANA-dm"},
		{ID: "h-cron", Source: skillrun.Source, Caller: "cron-1"}, {ID: "h-gone", Source: skillrun.Source, Caller: "gone"}} {
		if _, err := store.Create(h); err != nil {
			t.Fatal(err)
		}
	}
	ops := &operators{}
	dm := func(c string) string { return map[string]string{"D0ANA": "U0ANA", "D0BOB": "U0BOB"}[c] }
	who, conv := audiences(store, dm, ops), conversationOf(store)
	if a := who("h-ana"); a.Scope != memory.DMScope("U0ANA") || a.Conv != "slack-D0ANA-dm" {
		t.Errorf("audience = %+v", a)
	}
	if o := string(origin(store)("h-ana")); !strings.Contains(o, "D0ANA") {
		t.Errorf("a job it makes delivers to %q", o)
	}
	if f := followUpOrigin(store, who)("h-ana"); f.Session != "slack-D0ANA-dm" || f.Source != "slack" {
		t.Errorf("a script's follow-up is in %+v", f)
	}
	vis := searchable(who, conv, dm, ops)
	all := []string{"slack-D0ANA-dm", "slack-D0BOB-dm", "api-1", "cron-1", "h-ana", "h-cron", "h-gone"}
	for me, want := range map[string][]string{"slack-D0ANA-dm": {"slack-D0ANA-dm", "h-ana"}, "h-ana": {"slack-D0ANA-dm", "h-ana"},
		"slack-D0BOB-dm": {"slack-D0BOB-dm"}, "api-1": {"api-1"}, "cron-1": {"cron-1", "h-cron"}, "h-cron": {"cron-1", "h-cron"}} {
		v, got := vis(me), []string{}
		for _, id := range all {
			if h, _ := store.Get(id); v(id, h.Source) {
				got = append(got, id)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s sees %v, want %v", me, got, want)
		}
	}
	if !handOff(store, "h-ana") || handOff(store, "slack-D0ANA-dm") || handOff(store, "ghost") {
		t.Error("handOff")
	}
}

// A hand-off's recall leaves out the records saved from screened web content while nothing has
// screened it, so an old note never screens it and the conversation that handed it the work.
func TestHandOffRecallTakesInNoWeb(t *testing.T) {
	store, err := sessions.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []wire.Session{{ID: "api-1", Source: "api"}, {ID: "h-plain", Source: skillrun.Source, Caller: "api-1"},
		{ID: "h-screened", Source: skillrun.Source, Caller: "api-1"}} {
		if _, err := store.Create(h); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.MarkScreened("h-screened", "the caller read a page"); err != nil {
		t.Fatal(err)
	}
	rc := recaller(nil, nil, store, nil)
	for id, want := range map[string]bool{"api-1": false, "h-plain": true, "h-screened": false} {
		if got := rc.NoWeb(id); got != want {
			t.Errorf("%s: NoWeb %v, want %v", id, got, want)
		}
	}
}
