package sched

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/config"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// netProbe is a network the test turns on and off.
type netProbe struct {
	mu    sync.Mutex
	up    bool
	calls int
}

func (p *netProbe) ready(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.up {
		return nil
	}
	return errors.New("dial tcp: lookup model.example: no such host")
}

func (p *netProbe) set(up bool) { p.mu.Lock(); p.up = up; p.mu.Unlock() }

func (p *netProbe) count() int { p.mu.Lock(); defer p.mu.Unlock(); return p.calls }

// wakeRig is bareRig with a network the test controls and no timers: the test drives every tick
// as Start's loop does (loopTick), on the rig's clock.
func wakeRig(t *testing.T, now time.Time, jobs ...string) (*rig, *netProbe) {
	t.Helper()
	r := bareRig(t, now, jobs...)
	p := &netProbe{}
	r.s.o.Ready = p.ready
	r.s.after = func(time.Duration, func()) {}
	r.s.wakePhase = 0
	return r, p
}

// loopTick is one tick of Start's loop, its runs waited for.
func (r *rig) loopTick() {
	r.t.Helper()
	r.s.loopTick()
	r.s.Wait()
}

// started is the jobs whose turns ran since the last call, in order.
func (r *rig) started() []string {
	var out []string
	for _, c := range r.turns.taken() {
		out = append(out, c.job)
	}
	return out
}

func (r *rig) logged(part string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.logs, func(l string) bool { return strings.Contains(l, part) })
}

const hourly = `{"kind":"interval","minutes":60}`

// Without a wake (ticks 30 s apart) nothing changes: every due job starts in the same tick and
// the network is never probed.
func TestNoWakeNoHold(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r, p := wakeRig(t, t0, jobJSON("a", hourly, `"2026-10-21T09:00:10Z"`), jobJSON("b", hourly, `"2026-10-21T09:00:20Z"`))
	r.loopTick()
	r.advance(30 * time.Second)
	r.loopTick()
	if got := r.started(); len(got) != 2 {
		t.Fatalf("started %v, want both in one tick", got)
	}
	if p.count() != 0 || r.logged("woke after") {
		t.Errorf("probed %d times on a normal tick (logs %v)", p.count(), r.logs)
	}
}

// The host slept an hour and woke with no network: the jobs due meanwhile are held, not started
// in the wake's second; the network answering lets them go, one at a time, in due order.
func TestWakeHoldsDueJobsUntilTheNetworkAnswers(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r, p := wakeRig(t, t0, jobJSON("b", hourly, `"2026-10-21T09:40:00Z"`), jobJSON("a", hourly, `"2026-10-21T09:30:00Z"`))
	r.loopTick() // 09:00, nothing due
	r.advance(time.Hour)
	r.loopTick()
	if got := r.started(); len(got) != 0 {
		t.Fatalf("started %v in the wake's second, before the network answered", got)
	}
	if !r.logged("woke after 1h0m0s; holding 2 due jobs until the network answers") {
		t.Errorf("no wake line: %v", r.logs)
	}
	r.advance(30 * time.Second)
	r.loopTick()
	if got := r.started(); len(got) != 0 || p.count() != 2 {
		t.Fatalf("still no network: started %v, probes %d", got, p.count())
	}
	p.set(true)
	r.advance(10 * time.Second)
	r.loopTick()
	if !r.logged("network answered after 40s") {
		t.Errorf("no answer line: %v", r.logs)
	}
	if got := r.started(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("after the network answered: %v, want the longest due (a) alone", got)
	}
	r.loopTick() // the same second: the next catch-up waits its turn
	if got := r.started(); len(got) != 0 {
		t.Fatalf("a second catch-up in the same second: %v", got)
	}
	r.advance(wakeStagger)
	r.loopTick()
	if got := r.started(); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("a stagger later: %v, want b", got)
	}
	if j := r.job("b"); j.Str("next_run_at") != "2026-10-21T11:00:45Z" {
		t.Errorf("b's next run %q (an interval after its catch-up)", j.Str("next_run_at"))
	}
}

// A network that answers at once releases the hold in the wake's own tick: the first catch-up
// starts then, the next a stagger later.
func TestWakeWithTheNetworkUp(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r, p := wakeRig(t, t0, jobJSON("a", hourly, `"2026-10-21T09:30:00Z"`), jobJSON("b", hourly, `"2026-10-21T09:40:00Z"`), jobJSON("c", hourly, `"2026-10-21T09:50:00Z"`))
	p.set(true)
	r.loopTick()
	r.advance(time.Hour)
	r.loopTick()
	if !r.logged("woke after 1h0m0s; holding 3 due jobs") || !r.logged("network answered after 0s") {
		t.Errorf("logs %v", r.logs)
	}
	var order []string
	order = append(order, r.started()...)
	for range 3 {
		r.advance(wakeStagger)
		r.loopTick()
		order = append(order, r.started()...)
	}
	if !slices.Equal(order, []string{"a", "b", "c"}) {
		t.Errorf("catch-ups %v, want a, b, c a stagger apart", order)
	}
}

// A network that never answers is waited on for two minutes, then the jobs go anyway (their own
// retries and failure reports take over), still staggered.
func TestWakeGivesUpAfterTwoMinutes(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r, p := wakeRig(t, t0, jobJSON("a", hourly, `"2026-10-21T09:30:00Z"`), jobJSON("b", hourly, `"2026-10-21T09:40:00Z"`))
	r.loopTick()
	r.advance(time.Hour)
	r.loopTick()
	for range 3 {
		r.advance(30 * time.Second)
		r.loopTick()
		if got := r.started(); len(got) != 0 {
			t.Fatalf("started %v before the two minutes passed", got)
		}
	}
	r.advance(30 * time.Second)
	r.loopTick()
	if !r.logged("gave up waiting after 2m0s") {
		t.Errorf("no give-up line: %v", r.logs)
	}
	if got := r.started(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("after giving up: %v, want a alone", got)
	}
	if p.count() != 5 {
		t.Errorf("probes %d, want one per tick (5)", p.count())
	}
	r.advance(wakeStagger)
	r.loopTick()
	if got := r.started(); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("then %v, want b", got)
	}
}

// The host falling back asleep during a hold: a short sleep counts no more than one tick toward
// the two minutes, so the wait is not used up asleep; a long one is a new wake.
func TestWakeHoldSurvivesASleep(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r, _ := wakeRig(t, t0, jobJSON("a", hourly, `"2026-10-21T09:30:00Z"`))
	r.loopTick()
	r.advance(time.Hour)
	r.loopTick()
	r.advance(30 * time.Second)
	r.loopTick()
	r.advance(3 * time.Minute) // asleep again, shorter than a wake's gap
	r.loopTick()
	if got := r.started(); len(got) != 0 || r.logged("gave up") {
		t.Fatalf("a short sleep used up the wait: started %v, logs %v", got, r.logs)
	}
	r.advance(35 * time.Minute) // a long one: a new wake, a new wait
	r.loopTick()
	r.mu.Lock()
	wakes := 0
	for _, l := range r.logs {
		if strings.Contains(l, "woke after") {
			wakes++
		}
	}
	r.mu.Unlock()
	if wakes != 2 || !r.logged("woke after 35m0s") {
		t.Errorf("wakes %d, logs %v", wakes, r.logs)
	}
	for range 4 {
		r.advance(30 * time.Second)
		r.loopTick()
	}
	if got := r.started(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("after the new wait: %v", got)
	}
}

// A catch-up that cannot start (the jobs' lane is busy) does not use the stagger's slot: the next
// one that can, starts; the busy one starts once the lane is free and its slot comes.
func TestWakeStaggerSkipsABusyJob(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	script := `{"id":"s","name":"s","script":"ok.sh","no_agent":true,"schedule":` + hourly + `,"enabled":true,"state":"scheduled","next_run_at":"2026-10-21T09:40:00Z","deliver":"local","repeat":{"times":null,"completed":0}}`
	r, p := wakeRig(t, t0, jobJSON("a", hourly, `"2026-10-21T09:30:00Z"`), script)
	if err := os.WriteFile(filepath.Join(r.home, "scripts", "ok.sh"), []byte("echo fine\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p.set(true)
	r.loopTick()
	r.advance(time.Hour)
	r.turns.mu.Lock()
	r.turns.busy = true
	r.turns.mu.Unlock()
	r.loopTick()
	if got := r.job("s").Str("last_status"); got != wire.StatusOK {
		t.Fatalf("the script-only job did not take the slot the busy one left: %q", got)
	}
	if got := r.job("a").Str("last_status"); got != "" {
		t.Fatalf("a ran on a busy lane: %q", got)
	}
	r.turns.mu.Lock()
	r.turns.busy = false
	r.turns.mu.Unlock()
	r.loopTick()
	if got := r.started(); len(got) != 0 {
		t.Fatalf("a started in the same second as s: %v", got)
	}
	r.advance(wakeStagger)
	r.loopTick()
	if got := r.started(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("a stagger later: %v", got)
	}
}

// Each agent waits its own phase before its first catch-up, so agents whose networks answer in
// the same second do not all start then; the phase is fixed per agent and under wakeSpread.
func TestWakePhase(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r, p := wakeRig(t, t0, jobJSON("a", hourly, `"2026-10-21T09:30:00Z"`))
	r.s.wakePhase = 7 * time.Second
	p.set(true)
	r.loopTick()
	r.advance(time.Hour)
	r.loopTick()
	if got := r.started(); len(got) != 0 {
		t.Fatalf("started before the agent's phase: %v", got)
	}
	r.advance(7 * time.Second)
	r.loopTick()
	if got := r.started(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("after the phase: %v", got)
	}
	a, b := agentPhase("agent-one", "/home/a"), agentPhase("agent-two", "/home/b")
	if a != agentPhase("agent-one", "/home/a") || a < 0 || a >= wakeSpread || b < 0 || b >= wakeSpread {
		t.Errorf("phases %v %v", a, b)
	}
	if agentPhase("", "/home/a") != agentPhase("", "/home/a") {
		t.Error("the home's phase is not fixed")
	}
}

// The default probe: the model endpoints' hosts other than the core's, dialled (DNS included);
// any that answers is the network back. An agent whose chain is only the core asks its /health.
func TestDefaultProbe(t *testing.T) {
	cfg := &config.Config{}
	cfg.Core = &wire.CoreConfig{KeyEnv: "CORE_KEY"}
	cfg.Model.Primary = wire.Endpoint{BaseURL: "http://core.internal:8650/v1", KeyEnv: "CORE_KEY", Model: "m"}
	cfg.Model.Fallbacks = []wire.Endpoint{{BaseURL: "https://models.example/api/v1", KeyEnv: "CLOUD_KEY", Model: "m"},
		{BaseURL: "http://other.example:8080/v1", KeyEnv: "OTHER_KEY", Model: "m"}, {BaseURL: "https://models.example/v2", KeyEnv: "CLOUD_KEY"}}
	hosts, health := probeTargets(cfg, "http://core.internal:8650")
	if !slices.Equal(hosts, []string{"models.example:443", "other.example:8080"}) || health != "" {
		t.Errorf("hosts %v health %q", hosts, health)
	}
	cfg.Model.Fallbacks = nil
	if hosts, health := probeTargets(cfg, "http://core.internal:8650"); len(hosts) != 0 || health != "http://core.internal:8650" {
		t.Errorf("core only: hosts %v health %q", hosts, health)
	}
	// an endpoint on the core's address is the core's, whatever its key
	cfg.Core = nil
	cfg.Model.Primary.KeyEnv = "OTHER"
	if hosts, _ := probeTargets(cfg, "http://core.internal:8650/"); len(hosts) != 0 {
		t.Errorf("the core's address dialled as the network: %v", hosts)
	}
	if hosts, health := probeTargets(nil, ""); len(hosts) != 0 || health != "" {
		t.Errorf("nothing known: %v %q", hosts, health)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := closed.Addr().String()
	closed.Close()
	ctx := context.Background()
	if err := probeNetwork(ctx, []string{gone, ln.Addr().String()}, ""); err != nil {
		t.Errorf("one host answers: %v", err)
	}
	if err := probeNetwork(ctx, []string{gone}, ""); err == nil {
		t.Error("no host answers, yet ready")
	}
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	if err := probeNetwork(ctx, nil, srv.URL); err != nil {
		t.Errorf("the core answers: %v", err)
	}
	code = http.StatusServiceUnavailable
	if err := probeNetwork(ctx, nil, srv.URL+"/"); err == nil {
		t.Error("a 503 from the core is ready")
	}
	if err := probeNetwork(ctx, nil, ""); err != nil {
		t.Errorf("nothing to probe: %v", err)
	}

	// the scheduler's own default reads the home's needletail.yaml (none here: nothing to probe)
	t.Setenv("SWARM_CORE_URL", "")
	s := New(Options{Home: t.TempDir()})
	if err := s.ready(ctx); err != nil {
		t.Errorf("default probe with nothing to probe: %v", err)
	}
}

// What the default probe asks on a home `stormo build` made (the example agent): its model
// endpoints' hosts, so a real wake waits for them; and the agent's phase comes from its name.
func TestDefaultProbeOnABuiltHome(t *testing.T) {
	home := buildHome(t)
	t.Setenv("SWARM_CORE_URL", "")
	t.Setenv("SWARM_AGENT", "agent-one")
	var logs []string
	s := New(Options{Home: home, Log: func(l string) { logs = append(logs, l) }})
	hosts, health := s.agentProbe()
	if len(hosts) == 0 || health != "" {
		t.Fatalf("hosts %v health %q (logs %v)", hosts, health, logs)
	}
	for _, h := range hosts {
		if _, port, err := net.SplitHostPort(h); err != nil || port == "" {
			t.Errorf("host %q is not host:port", h)
		}
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "takes a connection") {
		t.Errorf("logs %v", logs)
	}
	if s.wakePhase != agentPhase("agent-one", home) {
		t.Errorf("phase %v, want the agent name's %v", s.wakePhase, agentPhase("agent-one", home))
	}
}

// A hold arms one kick at a time: the ticks it brings, and the ticker's own, never pile up kicks.
func TestWakeArmsOneKick(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r, _ := wakeRig(t, t0, jobJSON("a", hourly, `"2026-10-21T09:30:00Z"`))
	var mu sync.Mutex
	var armed []func()
	r.s.after = func(_ time.Duration, f func()) { mu.Lock(); armed = append(armed, f); mu.Unlock() }
	r.loopTick()
	r.advance(time.Hour)
	for range 3 {
		r.loopTick()
		r.advance(time.Second)
	}
	mu.Lock()
	n := len(armed)
	fire := armed[0]
	mu.Unlock()
	if n != 1 {
		t.Fatalf("kicks armed %d, want 1 while none fired", n)
	}
	fire() // the kick fires: the next holding tick arms the next one
	r.loopTick()
	mu.Lock()
	defer mu.Unlock()
	if len(armed) != 2 {
		t.Errorf("kicks armed %d after one fired, want 2", len(armed))
	}
}
