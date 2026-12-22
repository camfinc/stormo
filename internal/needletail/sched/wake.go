package sched

// A host that sleeps (a laptop's lid, a paused VM) wakes with every job due meanwhile, before
// its network works: started in the wake's second they fail on the model or on their tools'
// calls, and a failed run waits for its next slot. So a wake holds the due jobs until the network
// answers (or wakeWait passes), then starts them a few seconds apart; and a run whose model could
// not be reached before any step runs again once (finish, rerunKey).

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/camfinc/stormo/internal/needletail/config"
)

const (
	// wakeGapTicks ticks of wall clock between two of the loop's ticks (at least wakeGapMin) is the
	// host waking: a tick, however busy, never takes that long.
	wakeGapTicks = 10
	wakeGapMin   = 2 * time.Minute
	// wakeWait is the longest due jobs wait for the network after a wake, counted in observed
	// time; wakeProbeEvery how often it is asked meanwhile, each probe at most wakeProbeTimeout.
	wakeWait         = 2 * time.Minute
	wakeProbeEvery   = 5 * time.Second
	wakeProbeTimeout = 5 * time.Second
	// wakeStagger separates the catch-ups' starts; wakeSpread bounds the agent's own phase before
	// its first (agentPhase), so agents whose networks answer in the same second start apart.
	wakeStagger = 5 * time.Second
	wakeSpread  = 15 * time.Second
	// rerunAfter is how long a run whose model could not be reached before any step waits for its
	// one re-run; rerunKey is the job key (cron/jobs.json) that keeps the re-run's time.
	rerunAfter = 5 * time.Minute
	rerunKey   = "rerun_at"
)

// wakeState is what the scheduler knows of the host's sleep: the loop's last tick, the hold a
// wake put on due jobs, and the catch-ups still to start once it ended.
type wakeState struct {
	mu      sync.Mutex
	last    time.Time // the loop's last tick
	hold    *wakeHold
	catchUp []string  // the jobs due when the hold ended, in due order, not started yet
	next    time.Time // no catch-up starts before it
	kicking bool      // a hold's kick is armed (one at a time)

	probeOnce     sync.Once
	probeHosts    []string
	probeHealthAt string
}

// wakeHold is one wake's hold on due jobs.
type wakeHold struct {
	gap time.Duration
	// waited is the time observed since the wake: each tick's step counts at most one tick, so a
	// host that falls asleep again does not use up the wait asleep
	waited time.Duration
	told   bool // its first line was logged
}

// loopTick is one of Start's ticks: whether the host woke since the last one, then Tick. Only
// the loop's ticks tell a wake (a Tick alone, a test's or a command's, never starts a hold).
func (s *Scheduler) loopTick() {
	s.noticeWake(s.o.Now())
	s.Tick()
}

func (s *Scheduler) wakeGap() time.Duration { return max(wakeGapTicks*s.o.Tick, wakeGapMin) }

// noticeWake compares the wall clock with the loop's last tick: a gap of wakeGap or more is the
// host waking (a new hold, even during one: it slept again); a hold's wait grows by the step.
// The wall clock (Round(0) drops the monotonic reading, which may stand still while the host
// sleeps) is what moved the jobs' due times.
func (s *Scheduler) noticeWake(now time.Time) {
	w := &s.wake
	w.mu.Lock()
	defer w.mu.Unlock()
	last := w.last
	w.last = now
	if last.IsZero() {
		return // the first tick: overdue jobs at a start are Boot's
	}
	step := now.Round(0).Sub(last.Round(0))
	switch {
	case step >= s.wakeGap():
		w.hold, w.catchUp = &wakeHold{gap: step}, nil
	case w.hold != nil && step > 0:
		w.hold.waited += min(step, s.o.Tick)
	}
}

func (s *Scheduler) holding() bool {
	s.wake.mu.Lock()
	defer s.wake.mu.Unlock()
	return s.wake.hold != nil
}

// holdDue keeps the due jobs from starting while a wake's hold lasts: it asks the network once a
// tick (with a kick every wakeProbeEvery, so the ticks come that often) until it answers or
// wakeWait passed, then the jobs due become the catch-ups: the first after the agent's phase, the
// others wakeStagger apart (catchUpReady). True while it holds.
func (s *Scheduler) holdDue(now time.Time, due []string) bool {
	w := &s.wake
	w.mu.Lock()
	h := w.hold
	if h == nil {
		w.mu.Unlock()
		return false
	}
	first := !h.told
	h.told = true
	w.mu.Unlock()
	if first {
		what := fmt.Sprintf("%d due jobs", len(due))
		switch len(due) {
		case 0:
			what = "due jobs (none yet)"
		case 1:
			what = "1 due job"
		}
		s.logf("woke after %s; holding %s until the network answers", h.gap.Round(time.Second), what)
	}
	err := s.probe()
	w.mu.Lock()
	var line string
	switch {
	case w.hold != h:
		w.mu.Unlock()
		return true // another wake started meanwhile: its own hold decides
	case err == nil:
		line = fmt.Sprintf("network answered after %s", h.waited.Round(time.Second))
	case h.waited >= wakeWait:
		line = fmt.Sprintf("gave up waiting after %s for the network (%v)", h.waited.Round(time.Second), err)
	default:
		arm := !w.kicking
		w.kicking = true
		w.mu.Unlock()
		if arm {
			s.after(wakeProbeEvery, func() {
				s.wake.mu.Lock()
				s.wake.kicking = false
				s.wake.mu.Unlock()
				s.kickTick()
			})
		}
		return true
	}
	w.hold = nil
	w.catchUp = append([]string(nil), due...)
	w.next = now.Add(s.wakePhase)
	w.mu.Unlock()
	if len(due) > 1 {
		line += fmt.Sprintf("; the %d due jobs start %s apart", len(due), wakeStagger)
	}
	s.logf("%s", line)
	if s.wakePhase > 0 && len(due) > 0 {
		s.after(s.wakePhase, s.kickTick)
	}
	return false
}

// catchUpReady is whether a due job may start now: a catch-up (held through a wake) once its
// turn in the stagger came; any other job as always.
func (s *Scheduler) catchUpReady(id string, now time.Time) bool {
	s.wake.mu.Lock()
	defer s.wake.mu.Unlock()
	return !slices.Contains(s.wake.catchUp, id) || !now.Before(s.wake.next)
}

// caughtUp notes that a catch-up started: the next waits wakeStagger (a kick then). A catch-up
// that could not start (the lane busy) took no turn, so the next one in line may.
func (s *Scheduler) caughtUp(id string, now time.Time) {
	w := &s.wake
	w.mu.Lock()
	i := slices.Index(w.catchUp, id)
	if i < 0 {
		w.mu.Unlock()
		return
	}
	w.catchUp = slices.Delete(w.catchUp, i, i+1)
	w.next = now.Add(wakeStagger)
	more := len(w.catchUp) > 0
	w.mu.Unlock()
	if more {
		s.after(wakeStagger, s.kickTick)
	}
}

// dropCatchUps takes out of the catch-ups the jobs no longer due (paused, removed, rescheduled).
func (s *Scheduler) dropCatchUps(due []string) {
	s.wake.mu.Lock()
	s.wake.catchUp = slices.DeleteFunc(s.wake.catchUp, func(id string) bool { return !slices.Contains(due, id) })
	s.wake.mu.Unlock()
}

func (s *Scheduler) kickTick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// agentPhase is how long an agent's first catch-up waits after a hold ends, fixed per agent (its
// name, else its home) and under wakeSpread: agents that wake together do not start together.
func agentPhase(name, home string) time.Duration {
	key := name
	if key == "" {
		key = home
	}
	sum := sha256.Sum256([]byte(key))
	return time.Duration(binary.BigEndian.Uint64(sum[:8])%uint64(wakeSpread/time.Millisecond)) * time.Millisecond
}

// probe asks whether the network answers (Options.Ready, else ready's own), at most
// wakeProbeTimeout.
func (s *Scheduler) probe() error {
	ctx, cancel := context.WithTimeout(s.runCtx, wakeProbeTimeout)
	defer cancel()
	return s.ready(ctx)
}

// ready is Options.Ready, else the probe of what the agent's model chain needs: needletail.yaml's
// endpoints other than the core's (any that takes a connection), or the core's /health when the
// core is the whole chain; nothing to ask is ready.
func (s *Scheduler) ready(ctx context.Context) error {
	if s.o.Ready != nil {
		return s.o.Ready(ctx)
	}
	w := &s.wake
	w.probeOnce.Do(func() { w.probeHosts, w.probeHealthAt = s.agentProbe() })
	return probeNetwork(ctx, w.probeHosts, w.probeHealthAt)
}

// agentProbe is what ready asks for this agent: probeTargets of its needletail.yaml and the
// core's address (SWARM_CORE_URL, which the env's scrub keeps), logged once.
func (s *Scheduler) agentProbe() (hosts []string, health string) {
	cfg, err := config.Load(s.o.Home, os.Getenv)
	if err != nil {
		s.logf("wake probe: the model endpoints are unknown (%v): it asks the core, if any", err)
		cfg = nil
	}
	hosts, health = probeTargets(cfg, os.Getenv("SWARM_CORE_URL"))
	switch {
	case len(hosts) > 0:
		s.logf("wake probe: after a wake, due jobs wait until one of %s takes a connection", strings.Join(hosts, ", "))
	case health != "":
		s.logf("wake probe: after a wake, due jobs wait until the core's /health answers")
	default:
		s.logf("wake probe: nothing to ask (no model endpoint outside the core, no core): after a wake, due jobs only start staggered")
	}
	return hosts, health
}

// probeTargets is what the probe asks: the host:port of each model endpoint (primary, then
// fallbacks) that is not the core's (its key is the core's, or it is at the core's address), and,
// when there is none, the core's base URL for its /health.
func probeTargets(cfg *config.Config, coreURL string) (hosts []string, health string) {
	core := hostPort(coreURL)
	if cfg != nil {
		for _, ep := range cfg.Endpoints() {
			hp := hostPort(ep.BaseURL)
			onCore := hp == core || cfg.Core != nil && ep.KeyEnv != "" && ep.KeyEnv == cfg.Core.KeyEnv
			if hp != "" && !onCore && !slices.Contains(hosts, hp) {
				hosts = append(hosts, hp)
			}
		}
	}
	if len(hosts) == 0 {
		health = coreURL
	}
	return hosts, health
}

// hostPort is a URL's host:port (the scheme's port when it names none); "" when it has no host.
func hostPort(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// probeNetwork dials hosts at once (a name lookup and a TCP connection, nothing sent): the first
// that connects is the network answering. With no hosts, health's /health must answer 200.
func probeNetwork(ctx context.Context, hosts []string, health string) error {
	if len(hosts) > 0 {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		errc := make(chan error, len(hosts))
		var d net.Dialer
		for _, h := range hosts {
			go func() {
				c, err := d.DialContext(ctx, "tcp", h)
				if err == nil {
					_ = c.Close()
				}
				errc <- err
			}()
		}
		var errs []string
		for range hosts {
			err := <-errc
			if err == nil {
				return nil
			}
			errs = append(errs, err.Error())
		}
		return errors.New(strings.Join(errs, "; ")) // one line: the give-up's log line carries it
	}
	if health == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(health, "/")+"/health", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the core's /health answered HTTP %d", resp.StatusCode)
	}
	return nil
}

// rerunPending is whether j's next run is the re-run finish set (rerunKey): its time stands, not
// the schedule's (reanchor, expireOnce leave it).
func rerunPending(j *Job) bool {
	r, ok := parseStamp(j.Str(rerunKey))
	if !ok {
		return false
	}
	n, ok := parseStamp(j.Str("next_run_at"))
	return ok && n.Equal(r)
}
