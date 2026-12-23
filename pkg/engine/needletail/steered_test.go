package needletail

import "testing"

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
