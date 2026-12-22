package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/camfinc/stormo/pkg/core/llm"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/out"
)

// Usage is the core section of the CLI usage text.
const Usage = `  core (the core service on this machine, docs/core.md):
  core up | down | status                start in the background / stop / show login, plan limit, usage
  core serve                             run in the foreground (logs to stdout)
  core login | logout                    Continue with ChatGPT (browser sign-in, ChatGPT plan usage) held only by the core
                                         login --no-open: print the sign-in page, do not open a browser
  core activity <agent> [n]              the agent's last n hook events with previews (files, commands; default 40)
  core messages [agent] [n]              the newest n threads of the agents' message bus, in full (default 20)
  core findings [all]                    rule breaches the core saw (loop guards, unit boundary, locks); all adds resolved
  core workdir [n]                       the shared workdir: live locks and the last n changes with who made them (default 30)
  core learn [agent…] [--force]          run a learning cycle now (nap + dream per agent, waits for busy agents unless --force)
  core learning                          the learning schedule (stormo.yaml core.learning) and the last cycles
  core token add <name> [scope] [days]   a personal token for the API (scope read|operate|admin, default read; days 0 = never expires); shown once
  core token list | revoke <name>        the live tokens (never their values) / revoke one at once
  core audit [n]                         the last n things people did through the core (default 30)
  core review [--no-open]                open the review page (needs core.web_ui): proposed lessons and skills, accept/reject, restart to apply`

func base() string { return fmt.Sprintf("http://127.0.0.1:%d", CorePort()) }

func pidPath(root string) string { return filepath.Join(CoreDir(root), "core.pid") }
func logPath(root string) string { return filepath.Join(CoreDir(root), "core.log") }

type healthBody struct {
	Login            string  `json:"login"`
	PlanLimitedUntil *string `json:"planLimitedUntil"`
}

func health() *healthBody {
	c := http.Client{Timeout: 1500 * time.Millisecond}
	r, err := c.Get(base() + "/health")
	if err != nil {
		return nil
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil
	}
	var h healthBody
	if json.NewDecoder(r.Body).Decode(&h) != nil {
		return nil
	}
	return &h
}

// readPid is the pid in the pid file, if that process is alive.
func readPid(root string) int {
	b, err := os.ReadFile(pidPath(root))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0
	}
	if syscall.Kill(pid, 0) != nil {
		return 0
	}
	return pid
}

// UpResult is `core up`'s outcome.
type UpResult struct {
	Started bool   `json:"started"` // false: a core already answered
	PID     int    `json:"pid,omitempty"`
	Port    int    `json:"port"`
	Log     string `json:"log,omitempty"`
	Login   string `json:"login"`
}

func up(inst *instance.Instance, o *out.Writer) error {
	root := inst.Root
	if h := health(); h != nil {
		o.Result(UpResult{Port: CorePort(), Login: h.Login}, func(w io.Writer) { fmt.Fprintf(w, "core already running on %s\n", base()) })
		return nil
	}
	if err := os.MkdirAll(CoreDir(root), 0o700); err != nil {
		return err
	}
	logf, err := os.OpenFile(logPath(root), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "core", "serve")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "STORMO_INSTANCE="+root)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // outlives this shell
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	if err := os.WriteFile(pidPath(root), []byte(fmt.Sprintf("%d\n", pid)), 0o600); err != nil {
		return err
	}
	o.Step("starting the core (pid %d)", pid)
	for i := 0; i < 40; i++ {
		time.Sleep(250 * time.Millisecond)
		if h := health(); h != nil {
			o.Result(UpResult{true, pid, CorePort(), logPath(root), h.Login}, func(w io.Writer) {
				fmt.Fprintf(w, "core up on %s (pid %d, log %s); login: %s\n", base(), pid, logPath(root), h.Login)
				if h.Login != string(llm.LoginOK) {
					fmt.Fprintln(w, "sign in with: stormo core login")
				}
			})
			return nil
		}
	}
	return fmt.Errorf("core did not come up; see %s", logPath(root))
}

// DownResult is `core down`'s outcome. Not stopped: Reason is not_running, or not_ours when a core
// answers that `core up` did not start (no pid file), which down leaves alone.
type DownResult struct {
	Stopped bool   `json:"stopped"`
	PID     int    `json:"pid,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// down stops only the process named in the pid file `core up` wrote.
func down(inst *instance.Instance, o *out.Writer) error {
	root := inst.Root
	pid := readPid(root)
	if pid == 0 {
		_ = os.Remove(pidPath(root))
		if health() != nil {
			o.Result(DownResult{Reason: "not_ours"}, func(w io.Writer) {
				fmt.Fprintf(w, "core answers on %s but was not started by `core up` (no pid file)\n", base())
			})
		} else {
			o.Result(DownResult{Reason: "not_running"}, func(w io.Writer) { fmt.Fprintln(w, "core is not running") })
		}
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return err
	}
	// Stopped means gone: it puts its capability workers to sleep on the way out, and a `core up`
	// right after must find no core.
	for deadline := time.Now().Add(30 * time.Second); syscall.Kill(pid, 0) == nil && time.Now().Before(deadline); {
		time.Sleep(200 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		return fmt.Errorf("core (pid %d) is still stopping after 30 s: check it before starting another", pid)
	}
	_ = os.Remove(pidPath(root))
	o.Result(DownResult{Stopped: true, PID: pid}, func(w io.Writer) { fmt.Fprintf(w, "core stopped (pid %d)\n", pid) })
	return nil
}

// StatusResult is `core status`: whether the core answers, and its gateway when it does.
type StatusResult struct {
	Running bool        `json:"running"`
	Port    int         `json:"port"`
	Login   string      `json:"login"` // the gateway's, or the sign-in on disk when not running
	Gateway *llm.Status `json:"gateway,omitempty"`
}

// status reads the gateway as the owner (the token in .swarm/core/owner.token, when there is one),
// with a short timeout: a core that does not answer is not running. One that answers anything but
// 200 refused the request, which says nothing about the sign-in.
func status(inst *instance.Instance, o *out.Writer) error {
	c := http.Client{Timeout: 1500 * time.Millisecond}
	req, err := http.NewRequest(http.MethodGet, base()+"/api/gateway", nil)
	if err != nil {
		return err
	}
	if tok := ReadOwnerToken(inst.Root); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	r, err := c.Do(req)
	if err != nil {
		state := llm.NewChatGPTAuth(llm.AuthOptions{Paths: llm.Paths(AuthDir(inst.Root))}).State()
		o.Result(StatusResult{Port: CorePort(), Login: string(state)}, func(w io.Writer) {
			fmt.Fprintf(w, "core: not running (%s); ChatGPT sign-in on disk: %s\n", base(), state)
		})
		return nil
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<10))
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		msg := strings.TrimSpace(string(b))
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		if r.StatusCode == http.StatusUnauthorized && ReadOwnerToken(inst.Root) == "" {
			msg += fmt.Sprintf(" (no owner token at %s)", OwnerTokenPath(inst.Root))
		}
		return fmt.Errorf("the core refused the status request: %d %s", r.StatusCode, msg)
	}
	var s llm.Status
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		return err
	}
	o.Result(StatusResult{true, CorePort(), string(s.Login), &s}, func(w io.Writer) {
		printStatus(w, s)
		if inst.CoreListen != "" {
			if inst.CoreTLS.Off {
				fmt.Fprintf(w, "also listening on %s:%d WITHOUT TLS (core.tls: off): only through a tunnel or VPN\n", inst.CoreListen, CorePort())
			} else {
				fmt.Fprintf(w, "also listening on %s:%d with TLS\n", inst.CoreListen, CorePort())
			}
		}
		if u := inst.CoreURL; u != "" {
			fmt.Fprintf(w, "agents and clients reach it at %s\n", u)
		}
	})
	return nil
}

func printStatus(w io.Writer, s llm.Status) {
	fmt.Fprintf(w, "core: running on %s\n", base())
	if s.Login == llm.LoginOK {
		account := ""
		if s.Account != nil {
			account = " (" + *s.Account + ")"
		}
		fmt.Fprintf(w, "Using ChatGPT plan%s. Manage usage: %s\n", account, s.ManageUsageURL)
	} else {
		fmt.Fprintf(w, "ChatGPT sign-in: %s (run: stormo core login)\n", s.Login)
	}
	if s.PlanLimitedUntil != nil {
		fmt.Fprintf(w, "ChatGPT plan usage limit reached; agents use their fallback until %s. Manage usage: %s\n", *s.PlanLimitedUntil, s.ManageUsageURL)
	}
	ids := []string{}
	for _, m := range s.Models {
		ids = append(ids, m.ID)
	}
	fmt.Fprintf(w, "llm: %d/%d in flight, %d queued; models %s\n", s.Inflight, s.Concurrency, s.Queued, strings.Join(ids, ", "))
	if len(s.Usage) == 0 {
		fmt.Fprintln(w, "usage: no calls yet")
		return
	}
	fmt.Fprintln(w, "agent         reqs   ok  429  err   in_tok  cached  out_tok  last")
	agents := make([]string, 0, len(s.Usage))
	for a := range s.Usage {
		agents = append(agents, a)
	}
	sort.Strings(agents)
	for _, a := range agents {
		u := s.Usage[a]
		fmt.Fprintf(w, "%-12s %5d %4d %4d %4d %8d %7d %8d  %s\n", a, u.Requests, u.OK, u.RateLimited, u.Errors, u.InputTokens, u.CachedTokens, u.OutputTokens, u.LastAt)
	}
}

func serve(inst *instance.Instance) error {
	activePort = inst.CorePort()
	c, err := StartCore(CoreOptions{Inst: inst, Port: CorePort(), Bridge: BridgeHosts()})
	if err != nil {
		return err
	}
	at := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	fmt.Printf("%s swarm core listening on http://%s\n", at, c.Addr)
	for _, b := range c.Bridges {
		fmt.Printf("%s swarm core bridge for containers on http://%s (model gateway and /health only)\n", at, b)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	awaitStop(sig, os.Stdout)
	return c.Close()
}

// awaitStop waits for a stop signal and names it in the log (`core up` sends the core's output to
// core.log), so a stop reads differently from a kill (no line) and a crash (a panic).
func awaitStop(sig <-chan os.Signal, w io.Writer) os.Signal {
	s := <-sig
	fmt.Fprintf(w, "%s swarm core stopping (signal %s)\n", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), s)
	return s
}

// CommandOptions are the CLI's settings for core commands.
type CommandOptions struct {
	Out *out.Writer
	// NoOpen: login reports the sign-in page (an auth_url event) instead of opening a browser.
	NoOpen bool
	// Force: `core learn` naps busy agents too.
	Force bool
	// Connection: the ChatGPT connection `core login` / `core logout` act on (default chatgpt).
	Connection string
}

// LoginResult is `core login` and `core logout`'s outcome.
type LoginResult struct {
	Login string `json:"login"`
	// Connection is the ChatGPT connection signed in to or out of.
	Connection string `json:"connection"`
	Account    string `json:"account,omitempty"`
	Changed    bool   `json:"changed"` // logout: tokens were removed
}

// ownerRequest calls the running core as its owner (.swarm/core/owner.token).
func ownerRequest(root, method, path string, body io.Reader) (*http.Response, error) {
	tok := ReadOwnerToken(root)
	if tok == "" {
		return nil, fmt.Errorf("no owner token at %s: start the core with `stormo core up`", OwnerTokenPath(root))
	}
	req, err := http.NewRequest(method, base()+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := http.Client{Timeout: 30 * time.Second}
	res, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the core is not answering on %s (start it with `stormo core up`): %w", base(), err)
	}
	return res, nil
}

// ownerJSON calls the core as its owner and decodes a JSON answer into v; an error body becomes the error.
func ownerJSON(root, method, path string, body io.Reader, v any) error {
	res, err := ownerRequest(root, method, path, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			return fmt.Errorf("%s (%s)", e.Error.Message, e.Error.Code)
		}
		return fmt.Errorf("core answered HTTP %d", res.StatusCode)
	}
	return json.Unmarshal(b, v)
}

// ActivityResult is `core activity`'s outcome.
type ActivityResult struct {
	Agent   string          `json:"agent"`
	Live    *Live           `json:"live"`
	Entries []TimelineEntry `json:"entries"`
}

func activity(inst *instance.Instance, args []string, o *out.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: stormo core activity <agent> [n]")
	}
	n := 40
	if len(args) > 1 {
		v, err := strconv.Atoi(args[1])
		if err != nil || v <= 0 {
			return fmt.Errorf("n must be a positive number, got %q", args[1])
		}
		n = v
	}
	var r ActivityResult
	if err := ownerJSON(inst.Root, http.MethodGet, fmt.Sprintf("/api/agents/%s/activity?limit=%d", args[0], n), nil, &r); err != nil {
		return err
	}
	o.Result(r, func(w io.Writer) {
		if r.Live != nil && r.Live.Tool != "" {
			fmt.Fprintf(w, "now: %s (since %s, %d call(s) running)\n", r.Live.Tool, r.Live.ToolSince, r.Live.Running)
		}
		if len(r.Entries) == 0 {
			fmt.Fprintf(w, "no hook events from %s yet (it posts them once it runs with the core's hooks.outbound)\n", args[0])
		}
		for i := len(r.Entries) - 1; i >= 0; i-- {
			e := r.Entries[i]
			fmt.Fprintf(w, "%s  %-22s %-24s %s\n", e.At, e.Event, e.Tool, e.Preview)
		}
	})
	return nil
}

// MessagesResult is `core messages`' outcome.
type MessagesResult struct {
	Threads []OwnerThread `json:"threads"`
}

func messages(inst *instance.Instance, args []string, o *out.Writer) error {
	agent, n := "", 20
	for _, a := range args {
		if v, err := strconv.Atoi(a); err == nil && v > 0 {
			n = v
		} else {
			agent = a
		}
	}
	var r MessagesResult
	q := fmt.Sprintf("/api/messages?limit=%d", n)
	if agent != "" {
		q += "&agent=" + agent
	}
	if err := ownerJSON(inst.Root, http.MethodGet, q, nil, &r); err != nil {
		return err
	}
	o.Result(r, func(w io.Writer) {
		if len(r.Threads) == 0 {
			fmt.Fprintln(w, "no messages")
		}
		for i := len(r.Threads) - 1; i >= 0; i-- {
			t := r.Threads[i]
			fmt.Fprintf(w, "\n# thread %d: %s (last %s)\n", t.Thread, t.Subject, t.Updated)
			for _, m := range t.Messages {
				state := []string{}
				for _, rc := range m.Recipients {
					s := rc.Agent
					switch {
					case rc.Acked != "":
						s += " acked"
					case rc.Read != "":
						s += " read"
					case rc.Woken != "":
						s += " woken"
					default:
						s += " unread"
					}
					state = append(state, s)
				}
				fmt.Fprintf(w, "[%d] %s  %s → %s (%s)%s\n    %s\n", m.ID, m.Sent, m.From, m.To, strings.Join(state, ", "),
					map[bool]string{true: "  URGENT", false: ""}[m.Priority == "urgent"], strings.ReplaceAll(m.Body, "\n", "\n    "))
				if len(m.Attach) > 0 {
					fmt.Fprintf(w, "    attached: %s\n", strings.Join(m.Attach, ", "))
				}
			}
		}
	})
	return nil
}

// FindingsResult is `core findings`' outcome.
type FindingsResult struct {
	Findings []Finding `json:"findings"`
}

func findings(inst *instance.Instance, args []string, o *out.Writer) error {
	q := "/api/findings"
	if slices.Contains(args, "all") {
		q += "?all=1"
	}
	var r FindingsResult
	if err := ownerJSON(inst.Root, http.MethodGet, q, nil, &r); err != nil {
		return err
	}
	o.Result(r, func(w io.Writer) {
		if len(r.Findings) == 0 {
			fmt.Fprintln(w, "no open findings")
		}
		for _, f := range r.Findings {
			fmt.Fprintf(w, "%-6s %-10s %-18s %-8s ×%d  %s  (last %s)\n", f.Status, f.Agent, f.Rule, f.Severity, f.Count, f.Evidence, f.LastSeen)
		}
	})
	return nil
}

func workdirCmd(inst *instance.Instance, args []string, o *out.Writer) error {
	n := 30
	if len(args) > 0 {
		v, err := strconv.Atoi(args[0])
		if err != nil || v <= 0 {
			return fmt.Errorf("n must be a positive number, got %q", args[0])
		}
		n = v
	}
	var v OwnerView
	if err := ownerJSON(inst.Root, http.MethodGet, fmt.Sprintf("/api/workdir?limit=%d", n), nil, &v); err != nil {
		return err
	}
	o.Result(v, func(w io.Writer) {
		layers := []string{}
		for l, c := range v.Layers {
			layers = append(layers, fmt.Sprintf("%s %d", l, c))
		}
		sort.Strings(layers)
		fmt.Fprintf(w, "files: %s\n", strings.Join(layers, ", "))
		fmt.Fprintf(w, "\nlocks (%d):\n", len(v.Locks))
		for _, l := range v.Locks {
			fmt.Fprintf(w, "  %-40s %-10s %-5s until %s  %s\n", l.Path, l.Owner, l.Kind, l.Expires, l.Reason)
		}
		fmt.Fprintf(w, "\nchanges (newest last):\n")
		for i := len(v.Changes) - 1; i >= 0; i-- {
			c := v.Changes[i]
			viol := ""
			if c.Violation != "" {
				viol = "  !! under " + c.Violation + "'s lock"
			}
			fmt.Fprintf(w, "  %s %-8s %-40s %-10s %s%s\n", c.At, c.Kind, c.Path, c.Agent, c.How, viol)
		}
	})
	return nil
}

func printCycle(w io.Writer, c Cycle) {
	fmt.Fprintf(w, "cycle %d (%s), started %s: %s\n", c.ID, c.Trigger, c.Started, c.Status)
	for _, r := range c.Runs {
		nap := "napped"
		if !r.Napped {
			nap = r.NapNote
		}
		line := fmt.Sprintf("  %-12s %d naps folded, %d new lessons, %d skill proposals; waiting for review: %d lessons, %d skills (%s)",
			r.Agent, r.Naps, r.NewLearnings, r.SkillProposals, r.PendingLearnings, r.PendingSkills, nap)
		if r.Error != "" {
			line = fmt.Sprintf("  %-12s dream failed: %s (%s)", r.Agent, r.Error, nap)
		}
		fmt.Fprintln(w, line)
	}
	if c.Digest != "" {
		fmt.Fprintf(w, "digest: %s\n", c.Digest)
	}
}

func learn(inst *instance.Instance, args []string, force bool, o *out.Writer) error {
	body, _ := json.Marshal(map[string]any{"agents": args, "force": force})
	var started struct {
		Cycle int64 `json:"cycle"`
	}
	if err := ownerJSON(inst.Root, http.MethodPost, "/api/learn", bytes.NewReader(body), &started); err != nil {
		return err
	}
	o.Step("learning cycle %d started; following it (Ctrl-C leaves it running in the core)", started.Cycle)
	seen := 0
	for {
		time.Sleep(2 * time.Second)
		var v LearningView
		if err := ownerJSON(inst.Root, http.MethodGet, "/api/learning", nil, &v); err != nil {
			return err
		}
		var c *Cycle
		for i := range v.Cycles {
			if v.Cycles[i].ID == started.Cycle {
				c = &v.Cycles[i]
			}
		}
		if c == nil {
			return fmt.Errorf("cycle %d is gone from the core", started.Cycle)
		}
		for ; seen < len(c.Runs); seen++ {
			r := c.Runs[seen]
			o.Step("%s: %d new lessons, %d skill proposals", r.Agent, r.NewLearnings, r.SkillProposals)
		}
		if c.Status != "running" {
			o.Result(c, func(w io.Writer) { printCycle(w, *c) })
			return nil
		}
	}
}

func learningCmd(inst *instance.Instance, o *out.Writer) error {
	var v LearningView
	if err := ownerJSON(inst.Root, http.MethodGet, "/api/learning", nil, &v); err != nil {
		return err
	}
	o.Result(v, func(w io.Writer) {
		if v.At == "" {
			fmt.Fprintln(w, "schedule: off (set core.learning.at in stormo.yaml; `stormo core learn` runs one now)")
		} else {
			fmt.Fprintf(w, "schedule: daily at %s %s, next %s\n", v.At, v.Timezone, v.Next)
		}
		if v.Running != nil {
			fmt.Fprintf(w, "running: cycle %d\n", *v.Running)
		}
		for _, c := range v.Cycles {
			fmt.Fprintln(w)
			printCycle(w, c)
		}
	})
	return nil
}

// Command runs `stormo core <sub>`.
func Command(inst *instance.Instance, sub string, args []string, opts CommandOptions) error {
	activePort = inst.CorePort()
	o := opts.Out
	if o == nil {
		o = &out.Writer{W: os.Stdout}
	}
	switch sub {
	case "serve":
		return serve(inst)
	case "up":
		return up(inst, o)
	case "down":
		return down(inst, o)
	case "", "status":
		return status(inst, o)
	case "activity":
		return activity(inst, args, o)
	case "messages":
		return messages(inst, args, o)
	case "findings":
		return findings(inst, args, o)
	case "returns":
		return returnsCmd(inst, args, o)
	case "workdir":
		return workdirCmd(inst, args, o)
	case "learn":
		return learn(inst, args, opts.Force, o)
	case "learning":
		return learningCmd(inst, o)
	case "token":
		return tokenCmd(inst, args, o)
	case "audit":
		return auditCmd(inst, args, o)
	case "review":
		if !inst.CoreWebUI {
			return fmt.Errorf("the browser view is off: review proposals in the Stormo app, or set core.web_ui: true in stormo.yaml and restart the core")
		}
		if h := health(); h == nil {
			return fmt.Errorf("the core is not answering on %s: start it with `stormo core up`", base())
		}
		tok := ReadOwnerToken(inst.Root)
		if tok == "" {
			return fmt.Errorf("no owner token at %s", OwnerTokenPath(inst.Root))
		}
		// The token rides in the fragment: browsers never send it to a server or put it in a referrer.
		u := base() + "/review#t=" + tok
		o.AuthURL(u)
		if !opts.NoOpen && !o.JSON {
			if err := llm.DefaultOpenBrowser(u); err != nil {
				o.Line("open this in a browser on this machine: " + u)
			}
		}
		o.Result(map[string]string{"url": base() + "/review"}, func(w io.Writer) {
			if opts.NoOpen {
				fmt.Fprintln(w, "review page (keep the address private, it carries the owner token):", u)
			} else {
				fmt.Fprintln(w, "opened the review page")
			}
		})
		return nil
	case "login":
		name, err := chatgptConnection(inst, opts.Connection)
		if err != nil {
			return err
		}
		port := llm.SIWC.DefaultLoginPort
		if n, err := strconv.Atoi(os.Getenv("SWARM_CORE_LOGIN_PORT")); err == nil && n > 0 {
			port = n
		}
		paths := ChatGPTPaths(inst.Root, name)
		o.Line(llm.PlanNotice)
		o.Line("  Terms: " + llm.SIWC.TermsURL)
		o.Line("  Documentation: " + llm.SIWC.DocsURL)
		var open func(string) error // nil: llm opens the default browser
		if opts.NoOpen || o.JSON {
			open = func(u string) error {
				o.AuthURL(u)
				if opts.NoOpen {
					return nil
				}
				return llm.DefaultOpenBrowser(u)
			}
		}
		conn, err := llm.SignIn(context.Background(), llm.SignInOptions{Paths: paths, AppName: inst.Name, Port: &port, Print: o.Line, OpenBrowser: open})
		if err != nil {
			return err
		}
		o.Result(LoginResult{Login: string(llm.LoginOK), Connection: name, Account: conn.Email, Changed: true}, func(w io.Writer) {
			email := ""
			if conn.Email != "" {
				email = " (" + conn.Email + ")"
			}
			fmt.Fprintf(w, "\nYou're using your ChatGPT plan%s.\n", email)
			fmt.Fprintf(w, "Eligible usage in %s uses your ChatGPT plan. Manage usage in your ChatGPT settings: %s\n", inst.Name, llm.SIWC.ManageUsageURL)
			fmt.Fprintf(w, "Tokens are stored only on this machine (%s, 0600); a running core picks them up on its next call.\n", AuthDir(inst.Root))
		})
		return nil
	case "logout":
		name, err := chatgptConnection(inst, opts.Connection)
		if err != nil {
			return err
		}
		ok, err := llm.SignOut(ChatGPTPaths(inst.Root, name))
		if err != nil {
			return err
		}
		o.Result(LoginResult{Login: string(llm.LoginMissing), Connection: name, Changed: ok}, func(w io.Writer) {
			if ok {
				fmt.Fprintln(w, "signed out of ChatGPT (local tokens removed)")
			} else {
				fmt.Fprintln(w, "not signed in")
			}
		})
		return nil
	}
	return errors.New(`unknown core command "` + sub + "\"\n\n" + Usage)
}

// chatgptConnection is the ChatGPT connection named name (the default one when empty).
func chatgptConnection(inst *instance.Instance, name string) (string, error) {
	if name == "" {
		name = instance.DefaultChatGPT
	}
	if c, ok := inst.Connection(name); !ok || c.Kind != instance.KindChatGPT {
		return "", fmt.Errorf("%s is not a ChatGPT connection of this instance (stormo connections)", name)
	}
	return name, nil
}

// TokenAdded is `core token add`'s result: the value is shown this once.
type TokenAdded struct {
	Token string    `json:"token"`
	Info  TokenInfo `json:"info"`
}

func tokenCmd(inst *instance.Instance, args []string, o *out.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: core token add <name> [scope] [days] | list | revoke <name>")
	}
	switch args[0] {
	case "add":
		if len(args) < 2 {
			return fmt.Errorf("usage: core token add <name> [read|operate|admin] [days]")
		}
		scope, days := "read", 0
		if len(args) > 2 {
			scope = args[2]
		}
		if len(args) > 3 {
			v, err := strconv.Atoi(args[3])
			if err != nil || v < 0 {
				return fmt.Errorf("days must be 0 or more, got %q", args[3])
			}
			days = v
		}
		body, _ := json.Marshal(map[string]any{"name": args[1], "scope": scope, "days": days})
		var r TokenAdded
		if err := ownerJSON(inst.Root, http.MethodPost, "/api/tokens", bytes.NewReader(body), &r); err != nil {
			return err
		}
		o.Result(r, func(w io.Writer) {
			fmt.Fprintf(w, "token %s (%s) — shown once, keep it in a password manager:\n%s\n", r.Info.Name, r.Info.Scope, r.Token)
		})
		return nil
	case "list":
		var r struct {
			Tokens []TokenInfo `json:"tokens"`
		}
		if err := ownerJSON(inst.Root, http.MethodGet, "/api/tokens", nil, &r); err != nil {
			return err
		}
		o.Result(r, func(w io.Writer) {
			if len(r.Tokens) == 0 {
				fmt.Fprintln(w, "no tokens (the owner token file is the only credential)")
			}
			for _, t := range r.Tokens {
				exp, used := "never", "never"
				if t.Expires != nil {
					exp = time.UnixMilli(*t.Expires).Format("2006-01-02")
				}
				if t.LastUsed != nil {
					used = time.UnixMilli(*t.LastUsed).Format("2006-01-02 15:04")
				}
				fmt.Fprintf(w, "%-20s %-8s expires %-10s last used %s\n", t.Name, t.Scope, exp, used)
			}
		})
		return nil
	case "revoke":
		if len(args) < 2 {
			return fmt.Errorf("usage: core token revoke <name>")
		}
		var r map[string]string
		if err := ownerJSON(inst.Root, http.MethodDelete, "/api/tokens/"+url.PathEscape(args[1]), nil, &r); err != nil {
			return err
		}
		o.Result(r, func(w io.Writer) { fmt.Fprintf(w, "revoked %s\n", args[1]) })
		return nil
	}
	return fmt.Errorf("core token: add, list or revoke, not %q", args[0])
}

func auditCmd(inst *instance.Instance, args []string, o *out.Writer) error {
	n := 30
	if len(args) > 0 {
		v, err := strconv.Atoi(args[0])
		if err != nil || v <= 0 {
			return fmt.Errorf("n must be a positive number, got %q", args[0])
		}
		n = v
	}
	var r struct {
		Entries []AuditEntry `json:"entries"`
	}
	if err := ownerJSON(inst.Root, http.MethodGet, fmt.Sprintf("/api/audit?limit=%d", n), nil, &r); err != nil {
		return err
	}
	o.Result(r, func(w io.Writer) {
		for i := len(r.Entries) - 1; i >= 0; i-- {
			e := r.Entries[i]
			fmt.Fprintf(w, "%s  %-14s %-16s %-14s %s\n", time.UnixMilli(e.At).Format("2006-01-02 15:04"), e.Actor, e.Action, e.Target, e.Detail)
		}
	})
	return nil
}

// returnsCmd is `core returns [agent]`: the return paths' returns, their states and their
// updates by outcome (docs/core.md §5).
func returnsCmd(inst *instance.Instance, args []string, o *out.Writer) error {
	q := "/api/returns"
	if len(args) > 0 {
		q += "?agent=" + args[0]
	}
	var r struct {
		Returns []ReturnRow `json:"returns"`
	}
	if err := ownerJSON(inst.Root, http.MethodGet, q, nil, &r); err != nil {
		return err
	}
	o.Result(r, func(w io.Writer) {
		if len(r.Returns) == 0 {
			fmt.Fprintln(w, "no returns")
		}
		for _, x := range r.Returns {
			state := x.State
			if x.CloseReason != "" {
				state += " (" + x.CloseReason + ")"
			}
			if x.Escalated {
				state += ", escalated"
			}
			fmt.Fprintf(w, "%-5d %-10s → %-10s request %-5d confirmed %d unconfirmed %d silent %d failed %d  %s  (since %s)\n",
				x.ID, x.Agent, x.Recipient, x.Request, x.Confirmed, x.Unconfirmed, x.Silent, x.Failed, state, x.Created)
		}
	})
	return nil
}
