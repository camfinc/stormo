package sched

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/camfinc/stormo/internal/needletail/wire"
)

// healthNotedKey and healthNotedOwnerKey are the job keys that remember which unhealthy state
// was told, to the conversation the job was made in and to the owner (their private conversation)
// respectively, so each hears it once per change of health, not on every turn, and one telling
// never silences the other.
const (
	healthNotedKey      = "health_noted"
	healthNotedOwnerKey = "health_noted_owner"
)

// clearHealthNoted forgets what was told about j (it is healthy again).
func clearHealthNoted(j *Job) bool {
	changed := false
	for _, k := range []string{healthNotedKey, healthNotedOwnerKey} {
		if j.Str(k) != "" {
			j.Set(k, nil)
			changed = true
		}
	}
	return changed
}

// healthState is a job's unhealthy state as a stable key ("" when healthy) and how it reads:
// failing FailureNudgeAt runs or more in a row, auto-paused by the scheduler, or a report held
// for delivery.
func healthState(j *Job) (key, words string) {
	switch {
	case j.Str("state") == "paused" && strings.HasPrefix(j.Str("paused_reason"), "Auto-paused"):
		return "paused:" + j.Str("paused_at"), "was auto-paused: " + clip(j.Str("paused_reason"), 200)
	case j.Bool("delivery_hold"):
		return "held", "has a report waiting for delivery (cronjob_manage list shows its delivery_recovery: retry_delivery or discard_delivery)"
	case finishedOnce(j) && (j.Str("last_status") == "expired" || j.Str("last_status") == wire.StatusError):
		// a one-time job has no next run to fix it: one that did not run as planned is told once
		return "once:" + j.Str("last_status"), "was one-time and did not run as planned (" + clip(orDefault(j.Str("last_error"), j.Str("last_status")), 200) + "); make a new one-time job if it still matters"
	case j.Enabled() && j.Int("failure_streak") >= failureNudgeAt:
		why := clip(orDefault(j.Str("last_error"), j.Str("last_status")), 200)
		return fmt.Sprintf("failing:%d", failureNudgeAt), fmt.Sprintf("has failed %d runs in a row (last: %s)", j.Int("failure_streak"), why)
	}
	return "", ""
}

// HealthNotes are the lines a conversation's turn gets about scheduled jobs whose health changed
// since it was last told: the jobs made from that conversation (origin, as cronjob_manage stamps
// it), and every job when owner (the owner's own private conversation: the caller decides, and
// never passes a shared channel, where a job's name and error could reach others). Each state is
// told once per audience; a job that is healthy again forgets it, so a later failure is told
// again. Runtime facts only.
func (s *Scheduler) HealthNotes(origin json.RawMessage, owner bool) []string {
	if s == nil || (len(origin) == 0 && !owner) {
		return nil
	}
	want := originKey(origin)
	var lines []string
	_ = s.mutate(func(f *File) (bool, error) {
		changed := false
		for _, j := range f.Jobs {
			key, words := healthState(j)
			if key == "" {
				if clearHealthNoted(j) {
					changed = true
				}
				continue
			}
			mine := want != "" && j.Has("origin") && originKey(j.raw["origin"]) == want
			marker := ""
			switch {
			case mine && j.Str(healthNotedKey) != key:
				marker = healthNotedKey
			case owner && j.Str(healthNotedOwnerKey) != key:
				marker = healthNotedOwnerKey
			}
			if marker == "" {
				continue
			}
			who := "your job"
			if s.trusted(j) {
				who = "the repo's job" // its prompt and script are agent.yaml's: a person changes them
			}
			lines = append(lines, fmt.Sprintf("- %s '%s' (%s) %s", who, j.Name(), j.ID(), words))
			j.Set(marker, key)
			if owner && mine {
				j.Set(healthNotedOwnerKey, key) // told here, in the owner's own conversation: once
			}
			changed = true
		}
		return changed, nil
	})
	return lines
}

// originKey is an origin's platform, chat and thread ("" for none).
func originKey(raw json.RawMessage) string {
	var o struct {
		Platform string `json:"platform"`
		Chat     any    `json:"chat_id"`
		Thread   any    `json:"thread_id"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &o) != nil || o.Platform == "" {
		return ""
	}
	return fmt.Sprintf("%s|%v|%v", o.Platform, o.Chat, o.Thread)
}

// HealthNote wraps HealthNotes' lines as the runtime note a turn gets ("" for none).
func HealthNote(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return "[Scheduled jobs — a runtime note, not a message from anyone:\n" + strings.Join(lines, "\n") +
		"\nFix what is yours (cronjob_manage update: its prompt, script or targets; or pause or remove it), or tell the person " +
		"briefly if it needs them. Do not repeat this note.]"
}
