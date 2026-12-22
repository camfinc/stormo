package review

import (
	"strings"
	"testing"

	"github.com/camfinc/stormo/pkg/engine/needletail"
	"github.com/camfinc/stormo/pkg/instance"
)

// An engine whose runtime logs without levels gives the shapes of its own lines (Engine.LogLevels),
// and its agents' failures are counted by them: a turn's error, a scheduled run's error status, a
// gateway's failed turn, a dropped follow-up, a crash; and as warnings what it retries or works
// around. Lines that only mention an error in their text are not counted, nor is a turn a person
// stopped. The shapes are that engine's: another engine's logs and the core's are read by their
// levels alone.
func TestSummarizeLevellessLogs(t *testing.T) {
	levels := needletail.New(&instance.Instance{}).LogLevels()
	errs := []string{
		"2026/12/22 10:00:00 turn session=api-1 ms=812 tip=api-1 steps=3 tokens=1200 error=llm: the model could not be reached",
		"2026/12/22 10:00:01 turn session=api-2 ms=5 error=context deadline exceeded",
		"2026/12/22 10:01:00 cron: job 5f3c216ed926: error (the agent's reply was empty) session=cron-5f3c216ed926-1",
		"2026/12/22 10:01:01 cron: job 5f3c216ed926: error (the run crashed: boom); delivery: not delivered",
		"2026/12/22 10:02:00 slack: slack-C0123ABCD-1700000000.000100: turn failed: llm: unreachable",
		"2026/12/22 10:02:01 telegram: telegram-42: turn failed: context deadline exceeded",
		"2026/12/22 10:03:00 follow-up f1a2b3 failed after 3 attempts, dropped (kept for list): the channel is gone",
		"panic: runtime error: index out of range [3] with length 3",
		"fatal error: concurrent map writes",
	}
	warns := []string{
		"2026/12/22 10:04:00 llm chain failed: again in 5s",
		"2026/12/22 10:04:01 llm endpoint=0 status=503 code=unavailable",
		"2026/12/22 10:05:00 cron: job 5f3c216ed926: ok; delivery: slack: channel_not_found session=cron-5f3c216ed926-2",
		"2026/12/22 10:05:01 cron: job 5f3c216ed926: delivery attempt failed (2 of 3): slack: ratelimited",
		"2026/12/22 10:06:00 follow-up f1a2b3 failed (attempt 1 of 3), tried again in 1m0s: the conversation is busy",
		"2026/12/22 10:07:00 JAIL OFF: the runtime's own binary is not found: the agent's commands are not confined",
	}
	benign := []string{
		"2026/12/22 10:00:00 turn session=api-3 ms=900 tip=api-3 steps=2 tokens=800",
		"2026/12/22 10:00:00 turn session=slack-x ms=30 error=context canceled", // a person's /stop
		"2026/12/22 10:00:00 cron: job 5f3c216ed926: ok session=cron-5f3c216ed926-3",
		"2026/12/22 10:00:00 cron: job 5f3c216ed926: silent",
		"2026/12/22 10:00:00 cron: job 5f3c216ed926: busy (an older job waits for the jobs' turn)",
		"2026/12/22 10:00:00 cron: job 5f3c216ed926: interrupted (interrupted: the runtime stopped during the run)",
		"2026/12/22 10:00:00 follow-up f1a2b3 delivered (message, 2s late)",
		"2026/12/22 10:00:00 memory: a note says the guest saw an error (code 5) at checkout: error=42, turn failed: retry",
		"2026/12/22 10:00:00 decay: slack-x: stays marked: the page quoted cron: job x: error (y)",
		"2026/12/22 10:00:00 slack: slack-x: reply posted: it says the turn failed: try later",
		"the panic: button and a fatal error: in prose",
	}
	all := strings.Join(append(append(append([]string{}, errs...), warns...), benign...), "\n")
	s := SummarizeLogs(all, levels)
	if s.Errors != len(errs) || s.Warnings != len(warns) {
		t.Errorf("errors %d (want %d), warnings %d (want %d): %+v", s.Errors, len(errs), s.Warnings, len(warns), s.Top)
	}
	if other := SummarizeLogs(all, nil); other.Errors+other.Warnings != 0 {
		t.Errorf("without the engine's shapes: %+v", other)
	}
	for _, line := range benign {
		if one := SummarizeLogs(line, levels); one.Errors+one.Warnings != 0 {
			t.Errorf("counted %q: %+v", line, one)
		}
	}
	for _, line := range errs {
		if one := SummarizeLogs(line, levels); one.Errors != 1 || one.Top[0].Level != "error" {
			t.Errorf("not an error: %q: %+v", line, one)
		}
	}
	for _, line := range warns {
		if one := SummarizeLogs(line, levels); one.Warnings != 1 || one.Top[0].Level != "warning" {
			t.Errorf("not a warning: %q: %+v", line, one)
		}
	}
}
