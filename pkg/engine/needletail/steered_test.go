package needletail

import (
	"strings"
	"testing"
)

// A self-steering job is told apart when the live jobs are read back (it is never proposed), and
// a merge with the repo's jobs keeps it whole.
func TestSteeredJobReadAndMerged(t *testing.T) {
	live := `{"jobs":[{"id":"a1","name":"Trip","prompt":"x","schedule":{"kind":"once","run_at":"2027-01-02T09:00:00Z"},"enabled":true,"state":"scheduled","created_at":"2026-12-01T00:00:00Z","goal":"Know when it sells.","goal_notes":"n","repeat":{"times":8,"completed":2}}]}`
	merged, err := mergeCron(`{"jobs":[]}`, live)
	if err != nil {
		t.Fatal(err)
	}
	got, err := (&Needletail{}).ReadSchedules([]byte(merged))
	if err != nil || len(got) != 1 || !got[0].Steered || got[0].Done {
		t.Fatalf("%+v %v", got, err)
	}
}

// One the repo took before it got its goal keeps the dates and looks it has.
func TestSteeredJobKeepsItsDatesOverTheRepo(t *testing.T) {
	base := `{"jobs":[{"id":"a1","name":"Trip","prompt":"new","schedule":{"kind":"once","run_at":"2026-12-10T09:00:00Z"},"enabled":true,"state":"scheduled","repeat":{"times":1,"completed":0}}]}`
	live := `{"jobs":[{"id":"a1","name":"Trip","prompt":"x","schedule":{"kind":"once","run_at":"2027-01-02T09:00:00Z"},"enabled":true,"state":"scheduled","goal":"Know.","repeat":{"times":8,"completed":2}}]}`
	merged, err := mergeCron(base, live)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2027-01-02", `"times": 8`, `"completed": 2`, `"new"`} {
		if !strings.Contains(merged, want) {
			t.Errorf("lacks %s:\n%s", want, merged)
		}
	}
	off, _ := mergeCron(strings.Replace(base, `"enabled":true`, `"enabled":false`, 1), live)
	if !strings.Contains(off, `"enabled": false`) {
		t.Error("the repo could not switch it off")
	}
}

// Switched off and on again in the repo, it goes on where it was; a closed one stays closed.
func TestSteeredJobSwitchedOffAndOn(t *testing.T) {
	base := `{"jobs":[{"id":"a1","schedule":{"kind":"once","run_at":"2026-12-10T09:00:00Z"},"enabled":true,"state":"scheduled","repeat":{"times":1,"completed":0}}]}`
	off := strings.Replace(strings.Replace(base, `true`, `false`, 1), `"scheduled"`, `"paused"`, 1)
	live := `{"jobs":[{"id":"a1","schedule":{"kind":"once","run_at":"2027-01-02T09:00:00Z"},"enabled":true,"state":"scheduled","goal":"Know.","repeat":{"times":8,"completed":2}}]}`
	merged := live
	for i, b := range []string{off, base} {
		var err error
		if merged, err = mergeCron(b, merged); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(merged, "2027-01-02") || !strings.Contains(merged, `"times": 8`) || strings.Contains(merged, `"enabled": true`) != (i == 1) {
			t.Fatalf("step %d:\n%s", i, merged)
		}
	}
	done := strings.Replace(strings.Replace(live, `true`, `false`, 1), `"scheduled"`, `"completed"`, 1)
	if merged, _ = mergeCron(base, done); !strings.Contains(merged, `"completed",`) || strings.Contains(merged, `"enabled": true`) {
		t.Fatalf("opened again:\n%s", merged)
	}
}
