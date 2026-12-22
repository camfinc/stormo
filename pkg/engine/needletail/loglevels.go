package needletail

import (
	"regexp"
	"slices"

	"github.com/camfinc/stormo/pkg/engine"
)

// logStamp is a Go logger's date and time (log.LstdFlags, as the runtime's logger writes them),
// when the line has them.
const logStamp = `(?:\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(?:\.\d+)? )?`

// logLevels are the shapes of the failures the runtime logs: its logger writes no level, so each is
// a line the runtime itself writes, anchored at the line's start after the stamp, and a line that
// only quotes an error in its text is not one. Errors: a turn that failed (the API's
// "turn session=… ms=… error=…", which every reserved turn writes; a gateway's
// "<platform>: <session>: turn failed: …"), a scheduled run whose status is error
// ("cron: job <id>: error (…)"; busy, interrupted, silent and no_change are not failures, as the
// scheduler counts them), a follow-up dropped after its last attempt, and a crash (Go's own
// "panic: ", "fatal error: "). Warnings: what it tries again or works around (a model endpoint that
// failed, the endpoint chain waiting, a delivery that failed, a follow-up tried again, the
// commands left unconfined). A turn a person stopped (or the shutdown cut short) ends
// "error=context canceled" and is neither.
var logLevels = []engine.LogLevel{
	{Level: "error", Re: regexp.MustCompile(`^` + logStamp + `turn session=\S+ ms=\d+(?: tip=\S+ steps=\d+ tokens=\d+)? error=`), Unless: regexp.MustCompile(` error=context canceled$`)},
	{Level: "error", Re: regexp.MustCompile(`^` + logStamp + `cron: job \S+: error\b`)},
	{Level: "error", Re: regexp.MustCompile(`^` + logStamp + `[a-z]+: \S+: turn failed: `)},
	{Level: "error", Re: regexp.MustCompile(`^` + logStamp + `follow-up \S+ failed after \d+ attempts`)},
	{Level: "error", Re: regexp.MustCompile(`^(?:panic|fatal error): `)},
	{Level: "warning", Re: regexp.MustCompile(`^` + logStamp + `llm endpoint=\d+ status=\d+ code=`)},
	{Level: "warning", Re: regexp.MustCompile(`^` + logStamp + `llm chain failed: `)},
	{Level: "warning", Re: regexp.MustCompile(`^` + logStamp + `cron: job \S+: (?:delivery attempt failed |\S+(?: \(.*\))?; delivery: )`)},
	{Level: "warning", Re: regexp.MustCompile(`^` + logStamp + `follow-up \S+ failed \(attempt \d+ of \d+\)`)},
	{Level: "warning", Re: regexp.MustCompile(`^` + logStamp + `JAIL OFF: `)},
}

// LogLevels are the shapes of the runtime's failures in its levelless log (logLevels).
func (n *Needletail) LogLevels() []engine.LogLevel { return slices.Clone(logLevels) }
