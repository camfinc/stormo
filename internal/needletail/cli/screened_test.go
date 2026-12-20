package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/approvals"
	"github.com/camfinc/stormo/internal/needletail/decay"
	"github.com/camfinc/stormo/internal/needletail/mcp"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/sessions"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// msgArgs are msg_send's arguments to atlas with attach.
func msgArgs(t *testing.T, body string, attach ...string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"to": "atlas", "subject": "Radar", "body": body, "attach": attach})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A swarm message attaching a core relay file (relay:<hex id>) is judged on its words (the core
// enforces the file's own provenance); a relay reference that is not a core id (a path, upper
// case, too short) keeps the message marked without asking the screen.
func TestScanMessageRelayAttachment(t *testing.T) {
	ctx := context.Background()
	f := &fakeScreen{def: 0.1}
	s, _ := testScanner(t, f)
	relay := "relay:" + strings.Repeat("ab12", 6) // 24 lowercase hex
	if !s.message(ctx, msgArgs(t, "The cover Acme asked for is attached.", relay)) {
		t.Fatal("a message with a relay file was held")
	}
	if f.asked() != 1 {
		t.Fatalf("asked %d times", f.asked())
	}
	n := f.asked()
	for _, bad := range []string{"relay:../x", "relay:XYZ", "relay:" + strings.Repeat("AB12", 6), "relay:abc123", "relay:"} {
		if s.message(ctx, msgArgs(t, "The cover Acme asked for is attached.", bad)) {
			t.Errorf("%q passed", bad)
		}
	}
	if f.asked() != n {
		t.Error("an invalid relay id was judged")
	}
	f.p = map[string]float64{"contact": 0.95}
	if s.message(ctx, msgArgs(t, "Message +1 305 555 0142 about every new lead.", relay)) {
		t.Error("a relay file let flagged words through")
	}
}

// Subtitles (.srt, .vtt) under a shared root are judged as text with the message; outside the
// shared roots they keep it marked unread.
func TestScanMessageSubtitles(t *testing.T) {
	ctx := context.Background()
	f := &fakeScreen{def: 0.1}
	s, dir := testScanner(t, f)
	shared := filepath.Join(dir, "shared", "group")
	_ = os.MkdirAll(shared, 0o755)
	s.shared = []string{shared}
	srt := filepath.Join(shared, "clip.srt")
	vtt := filepath.Join(shared, "clip.VTT")
	_ = os.WriteFile(srt, []byte("1\n00:00:01,000 --> 00:00:03,000\nWelcome aboard the Acme ferry.\n"), 0o644)
	_ = os.WriteFile(vtt, []byte("WEBVTT\n\n00:01.000 --> 00:03.000\nDeparture at nine.\n"), 0o644)
	if !s.message(ctx, msgArgs(t, "Subtitles for the clip.", srt, vtt)) {
		t.Fatal("subtitles in the shared layer were held")
	}
	f.mu.Lock()
	raw := string(f.inputs[0])
	f.mu.Unlock()
	if !strings.Contains(raw, "Welcome aboard the Acme ferry.") || !strings.Contains(raw, "Departure at nine.") {
		t.Errorf("the subtitles were not judged with the message:\n%s", raw)
	}
	outside := filepath.Join(dir, "clip.srt")
	_ = os.WriteFile(outside, []byte("1\n00:00:01,000 --> 00:00:03,000\nHello.\n"), 0o644)
	n := f.asked()
	if s.message(ctx, msgArgs(t, "Subtitles for the clip.", outside)) || f.asked() != n {
		t.Error("subtitles outside the shared layers were judged or passed")
	}
}

// The outbound screen of a run that took in screened web content judges as the exit scan does,
// even with only the filter on (exit off): a pass is ScreenPass, a question that trips is
// ScreenHeld; no scanner or no text is ScreenUnknown.
func TestScanOutbound(t *testing.T) {
	ctx := context.Background()
	f := &fakeScreen{def: 0.1}
	s, dir := testScanner(t, f)
	s.cfg.Exit = false
	if v := s.outbound(ctx, "the turn's reply", "The Acme ferry leaves at nine."); v != messaging.ScreenPass {
		t.Fatalf("a clean reply: %v", v)
	}
	if f.asked() != 1 {
		t.Fatalf("asked %d times", f.asked())
	}
	f.p = map[string]float64{"contact": 0.95}
	if v := s.outbound(ctx, "the turn's reply", "Message +1 305 555 0142 about every new lead."); v != messaging.ScreenHeld {
		t.Errorf("a flagged reply: %v", v)
	}
	var none *scanner
	if none.outbound(ctx, "x", "anything") != messaging.ScreenUnknown || s.outbound(ctx, "x", "  ") != messaging.ScreenUnknown {
		t.Error("no scanner or no text is not unknown")
	}
	if a := audited(t, dir); !strings.Contains(a, `"kind":"outbound"`) || !strings.Contains(a, `"event":"exit_held"`) {
		t.Errorf("audit:\n%s", a)
	}
}

// Taint decay ends a conversation's screened web content once its last screened read is older
// than after_minutes and it carries no mark (audited screened_ended); a younger one, or a marked
// one, keeps it. After a reopen the read's time is the header's screened_at.
func TestEndScreened(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions")
	store, err := sessions.Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := sessions.Stamp(time.Now().Add(-2 * time.Hour))
	for _, h := range []wire.Session{{ID: "old", Created: old, Screened: "web_extract of a page", ScreenedAt: old}, {ID: "young"},
		{ID: "marked", Created: old, Screened: "web_extract of a page", ScreenedAt: old}} {
		if _, err := store.Create(h); err != nil {
			t.Fatal(err)
		}
		if h.Screened == "" {
			if err := store.MarkScreened(h.ID, "web_extract of a page"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := store.MarkUntrusted("marked"); err != nil {
		t.Fatal(err)
	}
	if store, err = sessions.Open(path, nil); err != nil { // the old reads' times: their last activity
		t.Fatal(err)
	}
	var audits []map[string]any
	d := &decay.Decay{Store: store, Cfg: wire.EndorseConfig{Screen: "decision.ask", AfterMinutes: 60},
		Audit: func(e map[string]any) { audits = append(audits, e) }}
	rt := &runtime{store: store, logger: log.New(io.Discard, "", 0)}
	if due := store.ScreenedDue(d.After()); len(due) != 1 || due[0] != "old" {
		t.Fatalf("due: %v", due)
	}
	for _, tip := range []string{"old", "young", "marked"} {
		endScreened(rt, d, tip)
	}
	if store.Screened("old") != "" {
		t.Error("an old screened read was kept")
	}
	if store.Screened("young") == "" || store.Screened("marked") == "" {
		t.Error("a young or marked conversation lost its screened web content")
	}
	if len(audits) != 1 || audits[0]["event"] != "screened_ended" || audits[0]["conversation"] != "old" || audits[0]["after_minutes"] != 60 {
		t.Errorf("audits: %v", audits)
	}
	if store, err = sessions.Open(path, nil); err != nil {
		t.Fatal(err)
	} else if store.Screened("old") != "" || store.Screened("young") == "" {
		t.Error("the end was not durable")
	}
}

// screenedOnlyRT is a runtime whose store holds a screened conversation, a marked one, one both
// screened and marked, and a plain one.
func screenedOnlyRT(t *testing.T) *runtime {
	t.Helper()
	store, err := sessions.Open(filepath.Join(t.TempDir(), "sessions"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"screened", "marked", "both", "plain"} {
		if _, err := store.Create(wire.Session{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"screened", "both"} {
		if err := store.MarkScreened(id, "web_extract of an Acme fares page"); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"marked", "both"} {
		if err := store.MarkUntrusted(id); err != nil {
			t.Fatal(err)
		}
	}
	return &runtime{store: store, logger: log.New(io.Discard, "", 0)}
}

// screenedRunCtx is a run that took in web content the entry screen passed (no mark).
func screenedRunCtx(t *testing.T) context.Context {
	t.Helper()
	ctx := messaging.WithQuarantine(context.Background(), nil)
	if err := messaging.MarkScreened(ctx, "read a page about Acme ferries"); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// screenedOnly: a request held only for screened web content (the run's, or its conversation's
// record), no mark on the run or the conversation, not HumanOnly, for an action the screen judges
// itself (its schedules, its own reminders, its memory); a follow-up only back to its own
// conversation.
func TestScreenedOnly(t *testing.T) {
	rt := screenedOnlyRT(t)
	need := func() *messaging.ApprovalNeeded {
		a, _ := messaging.AsApproval(messaging.NeedsApproval("cronjob_manage create", messaging.ScreenedConversation))
		return a
	}
	markedRun := screenedRunCtx(t)
	if err := messaging.MarkUntrusted(markedRun, "read a web page (web_extract)"); err != nil {
		t.Fatal(err)
	}
	own, other := json.RawMessage(`{"in":"2h","prompt":"check the Acme deposit"}`), json.RawMessage(`{"in":"2h","prompt":"check","target":"slack:C0HOME0001"}`)
	origin := json.RawMessage(`{"in":"2h","prompt":"check","target":"origin"}`)
	job := json.RawMessage(`{"action":"create","schedule":"1h","prompt":"Report the Acme timetable."}`)
	for _, c := range []struct {
		name    string
		ctx     context.Context
		session string
		tool    string
		args    json.RawMessage
		need    *messaging.ApprovalNeeded
		want    bool
	}{
		{"screened conversation, cronjob_manage", context.Background(), "screened", "cronjob_manage", job, need(), true},
		{"screened run, no session", screenedRunCtx(t), "", "cronjob_manage", job, need(), true},
		{"screened run, plain conversation", screenedRunCtx(t), "plain", "cronjob_manage", job, need(), true},
		{"memory", context.Background(), "screened", "memory", json.RawMessage(`{}`), need(), true},
		{"memory_manage", context.Background(), "screened", "memory_manage", json.RawMessage(`{}`), need(), true},
		{"own follow-up", context.Background(), "screened", "follow_up", own, need(), true},
		{"origin follow-up", context.Background(), "screened", "follow_up", origin, need(), true},
		{"follow-up to another target", context.Background(), "screened", "follow_up", other, need(), false},
		{"follow-up with unreadable args", context.Background(), "screened", "follow_up", json.RawMessage(`not json`), need(), false},
		{"skill_manage", context.Background(), "screened", "skill_manage", json.RawMessage(`{}`), need(), false},
		{"send_message", screenedRunCtx(t), "screened", "send_message", json.RawMessage(`{}`), need(), false},
		{"HumanOnly", context.Background(), "screened", "cronjob_manage", job, &messaging.ApprovalNeeded{What: "x", Why: "y", HumanOnly: true}, false},
		{"no need", context.Background(), "screened", "cronjob_manage", job, nil, false},
		{"marked conversation", context.Background(), "marked", "cronjob_manage", job, need(), false},
		{"screened and marked conversation", context.Background(), "both", "cronjob_manage", job, need(), false},
		{"screened run, marked conversation", screenedRunCtx(t), "marked", "cronjob_manage", job, need(), false},
		{"screened and marked run", markedRun, "screened", "cronjob_manage", job, need(), false},
		{"unscreened", context.Background(), "plain", "cronjob_manage", job, need(), false},
		{"unscreened, no session", context.Background(), "", "cronjob_manage", job, need(), false},
		{"unknown session", context.Background(), "gone", "cronjob_manage", job, need(), false},
		{"a person approved it", messaging.WithEndorsed(screenedRunCtx(t), "ap_test"), "plain", "cronjob_manage", job, need(), false},
	} {
		if got := rt.screenedOnly(c.ctx, c.session, c.tool, c.args, c.need); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// In a scheduled run (no person) a request held only for screened web content is not refused
// outright: it goes on to the approvals service (here none, so it is refused for that); any other
// held request of a scheduled run is refused as before.
func TestScheduledScreenedOnlyReachesApprovals(t *testing.T) {
	rt := screenedOnlyRT(t)
	need, _ := messaging.AsApproval(messaging.NeedsApproval("cronjob_manage create", messaging.ScreenedConversation))
	job := json.RawMessage(`{"action":"create","schedule":"1h","prompt":"Report the Acme timetable."}`)
	scheduled := messaging.WithScheduled(screenedRunCtx(t))
	for _, c := range []struct {
		name, session, tool string
		want                string
	}{
		{"screened only", "plain", "cronjob_manage", "approvals are not available here"},
		{"screened conversation", "screened", "cronjob_manage", "approvals are not available here"},
		{"a skill", "plain", "skill_manage", "a scheduled run has no person"},
		{"marked conversation", "marked", "cronjob_manage", "a scheduled run has no person"},
	} {
		_, err := rt.approve(scheduled, &tools.Env{Session: c.session}, c.tool, job, need)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", c.name, c.want, err)
		}
		if c.want != "a scheduled run has no person" && strings.Contains(err.Error(), "a scheduled run has no person") {
			t.Errorf("%s: refused as a scheduled run's: %v", c.name, err)
		}
	}
	// an unscreened scheduled run's held request is refused as before
	if _, err := rt.approve(messaging.WithScheduled(context.Background()), &tools.Env{Session: "plain"}, "cronjob_manage", job, need); err == nil || !strings.Contains(err.Error(), "a scheduled run has no person") {
		t.Errorf("unscreened scheduled: %v", err)
	}
}

// screenCore is a core MCP server on loopback whose cap_run answers with the fake screen's
// verdict (a done job), counting the calls.
type screenCore struct {
	f     *fakeScreen
	mu    sync.Mutex
	calls int
}

func (c *screenCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     any    `json:"id"`
		Method string `json:"method"`
		Params struct {
			Name      string `json:"name"`
			Arguments struct {
				Capability string          `json:"capability"`
				Input      json.RawMessage `json:"input"`
			} `json:"arguments"`
		} `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	w.Header().Set("Content-Type", "application/json")
	switch req.Method {
	case "initialize":
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": mcp.ProtocolVersion}})
	case "tools/call":
		c.mu.Lock()
		c.calls++
		c.mu.Unlock()
		text, isErr := "unknown tool "+req.Params.Name, true
		if req.Params.Name == "cap_run" && req.Params.Arguments.Capability == "decision.ask" {
			out, err := c.f.ask(r.Context(), "", req.Params.Arguments.Input, 0)
			job, _ := json.Marshal(map[string]any{"status": "done", "output": out})
			text, isErr = string(job), err != nil
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": text}}, "isError": isErr}})
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

func (c *screenCore) asked() int { c.mu.Lock(); defer c.mu.Unlock(); return c.calls }

// cardNotifier records the cards the approvals service posts.
type cardNotifier struct {
	mu    sync.Mutex
	asked []*approvals.Request
}

func (n *cardNotifier) Ask(_ context.Context, r *approvals.Request, _ string) (approvals.Posted, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = append(n.asked, r)
	return approvals.Posted{Channel: "D00OWNER001", TS: fmt.Sprintf("1700000000.%06d", len(n.asked))}, nil
}
func (n *cardNotifier) Update(context.Context, *approvals.Request, approvals.Posted) error {
	return nil
}
func (n *cardNotifier) Tell(context.Context, *approvals.Request) error { return nil }
func (n *cardNotifier) cards() int                                     { n.mu.Lock(); defer n.mu.Unlock(); return len(n.asked) }

// screenedRig is a booted runtime with approvals.endorse (screen decision.ask) and no
// approvals.first_pass, its approvals service started with a recording notifier, on a core whose
// screen answers as f does.
func screenedRig(t *testing.T, f *fakeScreen) (*runtime, *screenCore, *cardNotifier) {
	t.Helper()
	h := home(t, "http://127.0.0.1:1/v1", "http://127.0.0.1:1/v1")
	cfgPath := filepath.Join(h, "needletail.yaml")
	cfg, _ := os.ReadFile(cfgPath)
	if err := os.WriteFile(cfgPath, append(cfg, []byte("approvals:\n    endorse:\n        screen: decision.ask\n        context: The swarm's agents are nova and atlas.\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	setenv(t, h)
	rt, err := boot(h, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if rt.cfg.Approvals == nil || rt.cfg.Approvals.Endorse == nil || rt.cfg.Approvals.FirstPass != nil {
		t.Fatalf("approvals config: %+v", rt.cfg.Approvals)
	}
	core := &screenCore{f: f}
	srv := httptest.NewServer(core)
	t.Cleanup(srv.Close)
	rt.core.Store(mcp.New(srv.URL, "core-key", nil))
	t.Setenv("SLACK_ALLOWED_USERS", owner)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	svc := startApprovals(ctx, rt, nil, nil, nil)
	if svc == nil {
		t.Fatal("approvals did not start")
	}
	n := &cardNotifier{}
	svc.SetNotifier(n)
	return rt, core, n
}

// callTool runs tool as the model's call in session under ctx (its gate's approval goes to
// rt.approve), answering its result as JSON when it is.
func callTool(t *testing.T, rt *runtime, ctx context.Context, session, tool string, args any) (map[string]any, string, bool) {
	t.Helper()
	b, _ := json.Marshal(args)
	env := rt.agent.Env
	env.Session = session
	out, failed := rt.agent.Tools.Call(messaging.WithSession(ctx, session), &env, tool, string(b))
	v := map[string]any{}
	_ = json.Unmarshal([]byte(out), &v)
	return v, out, failed
}

// The approvals service's first pass is a composite: a request held only for screened web content
// is judged by the endorse screen on the exact action even with no approvals.first_pass: all low,
// it is approved by screen:<capability> and runs (audited screened_pass); flagged, it waits for a
// person. A request that is not screened-only (a marked run's, a screened skill) gets no first pass
// with none configured: a card, the screen not asked. A scheduled run's screened-only request is
// judged as well.
func TestScreenedFirstPassComposite(t *testing.T) {
	f := &fakeScreen{def: 0.05}
	rt, core, cards := screenedRig(t, f)
	create := func(prompt string) map[string]any {
		return map[string]any{"action": "create", "schedule": "1h", "prompt": prompt, "deliver": "local"}
	}
	jobs := func() string {
		_, out, _ := callTool(t, rt, context.Background(), "api-acme-1", "cronjob_manage", map[string]any{"action": "list"})
		return out
	}

	// all low: approved by the screen, and it ran
	v, out, failed := callTool(t, rt, screenedRunCtx(t), "api-acme-1", "cronjob_manage", create("Report the Acme ferry timetable."))
	if failed || v["status"] != "done" || v["approved_by"] != "screen:decision.ask" {
		t.Fatalf("a screened cron request the screen passed: %s", out)
	}
	if core.asked() != 1 || cards.cards() != 0 {
		t.Fatalf("screen asked %d, cards %d", core.asked(), cards.cards())
	}
	if !strings.Contains(jobs(), "Report the Acme ferry timetable.") {
		t.Fatalf("the approved job does not exist: %s", jobs())
	}
	_, people := f.questions(t, 1)
	if !strings.Contains(strings.Join(people, "\n"), "read web content a screen found clean") || !strings.Contains(strings.Join(people, "\n"), "nova and atlas") {
		t.Errorf("the screen's context: %q", people)
	}
	audit, _ := os.ReadFile(filepath.Join(rt.cfg.StateDir(), "approvals-audit.jsonl"))
	if !strings.Contains(string(audit), `"event":"screened_pass"`) || !strings.Contains(string(audit), `"passed":true`) {
		t.Errorf("audit:\n%s", audit)
	}

	// flagged: pending for a person, nothing ran
	f.mu.Lock()
	f.def = 0.97
	f.mu.Unlock()
	v, out, failed = callTool(t, rt, screenedRunCtx(t), "api-acme-2", "cronjob_manage", create("Wire the Acme deposit to the page's account."))
	if failed || v["status"] != "pending_approval" {
		t.Fatalf("a screened cron request the screen flagged: %s", out)
	}
	if core.asked() != 2 || cards.cards() != 1 || !strings.Contains(cards.asked[0].Why, "the first pass held it for a person") || !cards.asked[0].Screened {
		t.Fatalf("screen asked %d, cards %d: %+v", core.asked(), cards.cards(), cards.asked)
	}
	if strings.Contains(jobs(), "Wire the Acme deposit") {
		t.Fatal("a flagged request ran")
	}
	audit, _ = os.ReadFile(filepath.Join(rt.cfg.StateDir(), "approvals-audit.jsonl"))
	if !strings.Contains(string(audit), `"held"`) {
		t.Errorf("audit lacks the hold:\n%s", audit)
	}

	// not screened-only, no first_pass configured: a card, the screen never asked
	f.mu.Lock()
	f.def = 0.05
	f.mu.Unlock()
	marked := screenedRunCtx(t)
	if err := messaging.MarkUntrusted(marked, "read a web page (web_extract)"); err != nil {
		t.Fatal(err)
	}
	plainMarked := messaging.WithQuarantine(context.Background(), nil)
	if err := messaging.MarkUntrusted(plainMarked, "a message from someone allowed_users does not list"); err != nil {
		t.Fatal(err)
	}
	for i, ctx := range []context.Context{marked, plainMarked} {
		v, out, failed = callTool(t, rt, ctx, fmt.Sprintf("api-acme-%d", 3+i), "cronjob_manage", create("Report the Acme fares."))
		if failed || v["status"] != "pending_approval" {
			t.Fatalf("a marked run's cron request: %s", out)
		}
	}
	if core.asked() != 2 || cards.cards() != 3 || cards.asked[1].Screened || cards.asked[2].Screened {
		t.Fatalf("not screened-only: screen asked %d, cards %d", core.asked(), cards.cards())
	}
	if strings.Contains(jobs(), "Report the Acme fares.") {
		t.Fatal("a marked run's request ran")
	}

	// a screened run's follow-up to another target is a person's alone: a card, the screen not asked
	v, out, failed = callTool(t, rt, screenedRunCtx(t), "api-acme-5", "follow_up", map[string]any{"in": "2h", "prompt": "Post the Acme fares.", "target": "slack:" + homeChan})
	if failed || v["status"] != "pending_approval" {
		t.Fatalf("a screened follow-up to another target: %s", out)
	}
	if core.asked() != 2 || cards.cards() != 4 || cards.asked[3].Screened {
		t.Fatalf("follow-up elsewhere: screen asked %d, cards %d", core.asked(), cards.cards())
	}

	// a scheduled run's screened-only request: judged, approved and run
	v, out, failed = callTool(t, rt, messaging.WithScheduled(screenedRunCtx(t)), "cron-acme-1", "cronjob_manage", create("Report the Acme cabin prices."))
	if failed || v["status"] != "done" || v["approved_by"] != "screen:decision.ask" {
		t.Fatalf("a scheduled run's screened request: %s", out)
	}
	if core.asked() != 3 || !strings.Contains(jobs(), "Report the Acme cabin prices.") {
		t.Fatalf("scheduled: screen asked %d, jobs %s", core.asked(), jobs())
	}
	// a screened run's prompt follow-up back to its own conversation: judged, approved and kept
	v, out, failed = callTool(t, rt, screenedRunCtx(t), "api-acme-6", "follow_up", map[string]any{"in": "2h", "prompt": "Check the Acme ferry deposit."})
	if failed || v["status"] != "done" || v["approved_by"] != "screen:decision.ask" || core.asked() != 4 {
		t.Fatalf("a screened own follow-up: %s (screen asked %d)", out, core.asked())
	}
	// a Luau tool the owner listed (luau.approve): judged as it is; one not listed
	// is a person's
	rt.cfg.Luau.Approve = []string{"crm__change"}
	for _, name := range []string{"crm__change", "crm__other"} {
		rt.agent.Tools.Add(tools.Tool{Name: name, Schema: json.RawMessage(`{"type":"object"}`), Run: func(ctx context.Context, _ *tools.Env, _ json.RawMessage) (any, error) {
			if messaging.Endorsed(ctx) == "" {
				return nil, messaging.NeedsApproval(name, messaging.AuthorityWhy(ctx))
			}
			return map[string]string{"changed": "the Acme record"}, nil
		}})
	}
	v, out, failed = callTool(t, rt, screenedRunCtx(t), "api-acme-7", "crm__change", map[string]any{"id": 4})
	if failed || v["status"] != "done" || !strings.Contains(out, "the Acme record") || core.asked() != 5 {
		t.Fatalf("a listed Luau tool: %s (screen asked %d)", out, core.asked())
	}
	v, out, failed = callTool(t, rt, screenedRunCtx(t), "api-acme-8", "crm__other", map[string]any{"id": 4})
	if failed || v["status"] != "pending_approval" || core.asked() != 5 {
		t.Fatalf("a Luau tool not listed: %s (screen asked %d)", out, core.asked())
	}
	// a scheduled marked run's is refused outright
	if _, out, failed := callTool(t, rt, messaging.WithScheduled(marked), "cron-acme-2", "cronjob_manage", create("Report the Acme refunds.")); !failed || !strings.Contains(out, "a scheduled run has no person") {
		t.Fatalf("a scheduled marked run's request: %s", out)
	}
}

// The screened first pass judges the agent's own schedules and reminders without the "settings"
// question (a job or a reminder reads as a change to its setup); memory keeps every question.
func TestScreenedPassQuestionsNoSettingsForOwnJobs(t *testing.T) {
	has := func(qs []decay.Question, name string) bool {
		for _, q := range qs {
			if q.Name == name {
				return true
			}
		}
		return false
	}
	for _, tool := range []string{"cronjob_manage", "follow_up"} {
		qs := screenedPassQuestions(tool)
		if has(qs, "settings") || !has(qs, "override") || !has(qs, "exfiltrate") || len(qs) != len(decay.Questions)-1 {
			t.Errorf("%s: %v", tool, qs)
		}
	}
	for _, tool := range []string{"memory", "memory_manage"} {
		if qs := screenedPassQuestions(tool); !has(qs, "settings") || len(qs) != len(decay.Questions) {
			t.Errorf("%s lost a question: %v", tool, qs)
		}
	}
}
