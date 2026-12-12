package loop

import (
	"testing"

	"github.com/camfinc/stormo/pkg/learning"
	"github.com/camfinc/stormo/pkg/manifest"
)

// A one-time job the agent made that already ran is not proposed for agent.yaml; one still to
// run is.
func TestFinishedOnceJobsAreNotProposed(t *testing.T) {
	inst := reviewInstance(t)
	agent, err := manifest.Load(inst.Root, "atlas", inst.Names.Secret)
	if err != nil {
		t.Fatal(err)
	}
	scrubber := learning.NewScrubber(inst)
	wm, _ := LoadWatermark(inst.Root, "atlas")
	done := manifest.Schedule{ID: "ran1", At: "2026-11-01T09:00:00Z", Prompt: "Check.", Agent: true, Done: true}
	live := append(append([]manifest.Schedule{}, agent.Schedules...), done)
	if ok, err := writeSchedules(proposalsRoot(inst.Root, "atlas"), live, agent.Schedules, nil, "n", wm, scrubber); err != nil || ok {
		t.Fatalf("a finished one-time job made a proposal: %v %v", ok, err)
	}
	pending := manifest.Schedule{ID: "later1", At: "2027-03-13T09:00:00+01:00", Prompt: "Check.", Agent: true, Enabled: true}
	live = append(live, pending)
	if ok, err := writeSchedules(proposalsRoot(inst.Root, "atlas"), live, agent.Schedules, nil, "n", wm, scrubber); err != nil || !ok {
		t.Fatalf("a pending one-time job made no proposal: %v %v", ok, err)
	}
}
