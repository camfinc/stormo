package core

import (
	"encoding/json"
	"testing"
)

// agent_list gives each agent's owner-written id, name, unit and role, its state, channels and
// capabilities, marks the caller, and filters by unit; without a fleet it answers empty.
func TestAgentList(t *testing.T) {
	dir, inst := fixture(t)
	f := NewFleet(FleetOptions{Inst: inst, ReposDir: dir, Ps: ps})
	f.Refresh()
	tool := AgentTools(func() *Fleet { return f }, nil)[0]
	call := func(args string) map[string]any {
		t.Helper()
		v, err := tool.Run(ToolCall{Agent: "atlas", Args: json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(v)
		out := map[string]any{}
		_ = json.Unmarshal(b, &out)
		return out
	}
	all := call(`{}`)["agents"].([]any)
	var atlas map[string]any
	for _, a := range all {
		if m := a.(map[string]any); m["id"] == "atlas" {
			atlas = m
		}
	}
	if atlas == nil || atlas["you"] != true || atlas["unit"] != "sales" || atlas["running"] != true || atlas["name"] != "Atlas" {
		t.Fatalf("atlas = %v", atlas)
	}
	for _, k := range []string{"endpoint", "activity", "model", "desk"} {
		if _, ok := atlas[k]; ok {
			t.Errorf("agent_list shows %s", k)
		}
	}
	for _, a := range call(`{"unit":"media"}`)["agents"].([]any) {
		if a.(map[string]any)["unit"] != "media" {
			t.Fatalf("unit filter: %v", a)
		}
	}
	none, _ := AgentTools(func() *Fleet { return nil }, nil)[0].Run(ToolCall{Agent: "atlas", Args: json.RawMessage(`{}`)})
	if len(none.(map[string]any)["agents"].([]any)) != 0 {
		t.Fatal("no fleet, yet agents")
	}
}
