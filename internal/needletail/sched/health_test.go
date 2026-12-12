package sched

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A job's health change is told once to the conversation it was made in (every job to the
// owner's), forgotten when it is healthy again, and told again on the next failure.
func TestHealthNotes(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	dm := `{"platform":"slack","chat_id":"D0000000001","thread_id":null}`
	r := bareRig(t, t0,
		`{"id":"mine","name":"Daily check","prompt":"x","schedule":{"kind":"interval","minutes":60},"enabled":true,"state":"scheduled","created_at":"2026-10-01T00:00:00Z","origin":`+dm+`,"failure_streak":3,"last_error":"refused write","deliver":"origin","repeat":{"times":null,"completed":5}}`,
		`{"id":"repo1","name":"Repo job","prompt":"x","schedule":{"kind":"interval","minutes":60},"enabled":true,"state":"scheduled","failure_streak":4,"last_error":"exit 1","deliver":"local","repeat":{"times":null,"completed":5}}`,
		`{"id":"ok","name":"Fine","prompt":"x","schedule":{"kind":"interval","minutes":60},"enabled":true,"state":"scheduled","created_at":"2026-10-01T00:00:00Z","origin":`+dm+`,"deliver":"origin","repeat":{"times":null,"completed":5}}`)
	lines := r.s.HealthNotes(json.RawMessage(dm), false)
	if len(lines) != 1 || !strings.Contains(lines[0], "'Daily check' (mine) has failed 3 runs in a row (last: refused write)") {
		t.Fatalf("first: %v", lines)
	}
	if again := r.s.HealthNotes(json.RawMessage(dm), false); len(again) != 0 {
		t.Fatalf("told twice: %v", again)
	}
	if other := r.s.HealthNotes(json.RawMessage(`{"platform":"slack","chat_id":"D0000000002","thread_id":null}`), false); len(other) != 0 {
		t.Fatalf("another conversation told: %v", other)
	}
	// the owner, in private, hears every job once, even one its own conversation was told about
	owner := r.s.HealthNotes(nil, true)
	if len(owner) != 2 || !strings.Contains(strings.Join(owner, "\n"), "the repo's job 'Repo job'") {
		t.Fatalf("owner: %v", owner)
	}
	if again := r.s.HealthNotes(nil, true); len(again) != 0 {
		t.Fatalf("owner told twice: %v", again)
	}
	// healthy again: forgotten; failing again: told again
	_ = r.s.mutate(func(f *File) (bool, error) { f.Find("mine").Set("failure_streak", 0); return true, nil })
	r.s.HealthNotes(json.RawMessage(dm), false)
	if r.job("mine").Str(healthNotedKey) != "" {
		t.Fatal("not forgotten when healthy")
	}
	_ = r.s.mutate(func(f *File) (bool, error) { f.Find("mine").Set("failure_streak", 3); return true, nil })
	if back := r.s.HealthNotes(json.RawMessage(dm), false); len(back) != 1 {
		t.Fatalf("not told again: %v", back)
	}
	if note := HealthNote(lines); !strings.HasPrefix(note, "[Scheduled jobs — a runtime note") {
		t.Fatalf("note: %s", note)
	}
}
