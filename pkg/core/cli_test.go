package core

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/camfinc/stormo/pkg/out"
)

// A core stopped by a signal says so in its log, so a stop reads differently from a kill (no
// line) and a crash (a panic).
func TestServeNamesTheSignalItStopsOn(t *testing.T) {
	for _, s := range []os.Signal{syscall.SIGTERM, syscall.SIGINT} {
		sig := make(chan os.Signal, 1)
		sig <- s
		var b bytes.Buffer
		if got := awaitStop(sig, &b); got != s {
			t.Errorf("stopped on %v, want %v", got, s)
		}
		want := regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z swarm core stopping \(signal ` + regexp.QuoteMeta(s.String()) + `\)\n$`)
		if !want.MatchString(b.String()) {
			t.Errorf("log line %q", b.String())
		}
	}
}

// core status reads the gateway as the owner: a core that requires a token (core.loopback_trust
// off) answers the owner's status, and a refusal is an error, never a sign-in state.
func TestCoreStatusAsksAsTheOwner(t *testing.T) {
	_, inst := fixture(t)
	inst.CoreLoopbackTrust = false
	c, err := StartCore(CoreOptions{Inst: inst, Port: 0, NoFleet: true, DB: testDB(t), Keys: testKeys(t), NoMirror: true}) // mints owner.token
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	prev := activePort
	activePort = c.Addr.Port
	t.Cleanup(func() { activePort = prev })
	want := c.Gateway.Status()

	var b bytes.Buffer
	if err := status(inst, &out.Writer{JSON: true, W: &b}); err != nil {
		t.Fatal(err)
	}
	var ev struct {
		Event string       `json:"event"`
		Data  StatusResult `json:"data"`
	}
	if err := json.Unmarshal(b.Bytes(), &ev); err != nil {
		t.Fatalf("%v: %s", err, b.String())
	}
	if r := ev.Data; ev.Event != "result" || !r.Running || r.Gateway == nil || r.Login != string(want.Login) || r.Login == "" ||
		r.Gateway.Concurrency != want.Concurrency || r.Gateway.Concurrency == 0 {
		t.Fatalf("status %s, want the gateway's (login %q, concurrency %d)", b.String(), want.Login, want.Concurrency)
	}

	// Without the owner token the core refuses: that is said, not read as "not signed in".
	if err := os.Remove(OwnerTokenPath(inst.Root)); err != nil {
		t.Fatal(err)
	}
	b.Reset()
	err = status(inst, &out.Writer{W: &b})
	if err == nil || !strings.Contains(err.Error(), "the core refused the status request: 401") || !strings.Contains(err.Error(), "a token is required") {
		t.Fatalf("a refused status: %v, printed %q", err, b.String())
	}
	if strings.Contains(b.String(), "core login") {
		t.Errorf("a refusal printed as a sign-in state: %q", b.String())
	}
}
