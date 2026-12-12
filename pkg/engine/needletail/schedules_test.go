package needletail

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/manifest"
)

// render → Read → Merge: the repo's definitions win, the live run state and the agent's own jobs
// are kept.
func TestSchedules(t *testing.T) {
	inst, a := atlas(t)
	n := New(&instance.Instance{Names: inst.Names})
	rendered, err := renderJobs(a.Schedules)
	if err != nil {
		t.Fatal(err)
	}
	read, err := n.ReadSchedules(rendered)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 1 || read[0].ID != a.Schedules[0].ID || read[0].Cron != "0 9 * * 1-5" || read[0].Enabled || read[0].Deliver != "slack" {
		t.Errorf("read = %+v", read)
	}
	if again, _ := renderJobs(read); string(again) != string(rendered) {
		t.Errorf("render(read(render)) differs:\n%s\n%s", again, rendered)
	}
	live, err := os.ReadFile("testdata/jobs.json")
	if err != nil {
		t.Fatal(err)
	}
	merged, err := n.MergeSchedules(rendered, live)
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ Jobs []map[string]any }
	if err := json.Unmarshal(merged, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Jobs) != 2 {
		t.Fatalf("jobs = %d", len(m.Jobs))
	}
	repo, agent := m.Jobs[0], m.Jobs[1]
	if repo["prompt"] != a.Schedules[0].Prompt || repo["enabled"] != false || repo["schedule"].(map[string]any)["expr"] != "0 9 * * 1-5" {
		t.Errorf("repo definition lost: %v", repo)
	}
	if repo["last_run_at"] != "2026-10-12T09:00:00Z" || repo["failure_streak"] != float64(2) || repo["running"] != true ||
		repo["repeat"].(map[string]any)["completed"] != float64(4) {
		t.Errorf("live state lost: %v", repo)
	}
	if agent["id"] != "agentmade01" || agent["prompt"] != "Ping <me>" {
		t.Errorf("agent job = %v", agent)
	}
	status, err := n.Schedules(merged)
	if err != nil {
		t.Fatal(err)
	}
	if !status[0].Failed || status[0].FailureStreak != 2 || status[0].LastError != "exit 1" || status[1].Failed || status[1].NextRunAt.IsZero() {
		t.Errorf("status = %+v", status)
	}
}

// DropSchedules removes the named jobs from either shape, keeping the rest as written.
func TestDropSchedules(t *testing.T) {
	n := &Needletail{}
	obj := `{"v": 1, "jobs": [{"id": "a", "prompt": "<keep>"}, {"id": "b"}, {"id": 7}]}`
	out, err := n.DropSchedules([]byte(obj), []string{"b", "7"})
	if err != nil || !strings.Contains(string(out), `"<keep>"`) || strings.Contains(string(out), `"b"`) || strings.Contains(string(out), "7") || !strings.HasPrefix(string(out), "{\n  \"v\": 1,") {
		t.Errorf("object: %s %v", out, err)
	}
	out, err = n.DropSchedules([]byte(`[{"id": "a"}, {"id": "b"}]`), []string{"a"})
	if err != nil || strings.Contains(string(out), `"a"`) || !strings.Contains(string(out), `"b"`) {
		t.Errorf("list: %s %v", out, err)
	}
	if out, _ := n.DropSchedules([]byte(obj), nil); string(out) != obj {
		t.Errorf("no ids changed the file: %s", out)
	}
}

// A one-time schedule (at) renders as the engine's "once" job with one run, and reads back.
func TestOnceScheduleRoundTrip(t *testing.T) {
	at := "2027-03-13T09:00:00+01:00"
	rendered, err := renderJobs([]manifest.Schedule{{ID: "recheck", Name: "Recheck", At: at, Prompt: "Check", Agent: true, Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	var m struct{ Jobs []map[string]any }
	if err := json.Unmarshal(rendered, &m); err != nil {
		t.Fatal(err)
	}
	sch := m.Jobs[0]["schedule"].(map[string]any)
	if sch["kind"] != "once" || sch["run_at"] != at || m.Jobs[0]["repeat"].(map[string]any)["times"] != float64(1) {
		t.Fatalf("rendered: %v", m.Jobs[0])
	}
	read, err := New(&instance.Instance{}).ReadSchedules(rendered)
	if err != nil || len(read) != 1 || read[0].At != at || read[0].Times != 0 || read[0].Done {
		t.Fatalf("read: %+v %v", read, err)
	}
	if again, _ := renderJobs(read); string(again) != string(rendered) {
		t.Errorf("render(read(render)) differs:\n%s\n%s", again, rendered)
	}
}

// rechecks (the owner's opt-in to a run setting one-time rechecks) renders and reads back.
func TestRechecksRoundTrip(t *testing.T) {
	rendered, err := renderJobs([]manifest.Schedule{{ID: "review", Every: "7d", Prompt: "Review", Agent: true, Enabled: true, Rechecks: 2}})
	if err != nil {
		t.Fatal(err)
	}
	read, err := New(&instance.Instance{}).ReadSchedules(rendered)
	if err != nil || read[0].Rechecks != 2 {
		t.Fatalf("read: %+v %v", read, err)
	}
	if again, _ := renderJobs(read); string(again) != string(rendered) {
		t.Errorf("render(read(render)) differs")
	}
}
