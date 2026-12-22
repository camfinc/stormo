package core

import (
	"bytes"
	"os"
	"regexp"
	"syscall"
	"testing"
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
