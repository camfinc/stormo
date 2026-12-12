package core

import (
	"slices"
	"strings"
)

// AgentTools are the core's roster tool: who the swarm's agents are and what they do, as their
// owner wrote it (agent.yaml name, unit and role), whether each is running, its channel kinds and
// the capabilities granted to it. No jobs, prompts, conversations or chat ids: what an agent may
// learn about a colleague is what its owner published about it (docs/core.md, the roster).
func AgentTools(fleet func() *Fleet, broker *Broker) []MCPTool {
	return []MCPTool{{
		Name: "agent_list",
		Description: "The swarm's agents: id, name, unit, role (what each does, as the owner wrote it), whether it is running, " +
			"its channel kinds and its capabilities. Read it to see who covers something before you build your own watch, " +
			"and whom to ask (msg_send) or hand a dated follow-up to.",
		InputSchema: schema(nil, map[string]any{"unit": str("optional: only this unit's agents")}),
		Run: func(c ToolCall) (any, error) {
			var req struct {
				Unit string `json:"unit"`
			}
			if err := decodeArgs(c, &req); err != nil {
				return nil, err
			}
			f := fleet()
			if f == nil {
				return map[string]any{"agents": []any{}, "note": "the core keeps no fleet here"}, nil
			}
			out := []map[string]any{}
			for _, a := range f.Snapshot().Agents {
				if req.Unit != "" && !strings.EqualFold(a.Unit, req.Unit) {
					continue
				}
				caps := []string{}
				if broker != nil {
					for _, cp := range broker.Granted(a.ID) {
						caps = append(caps, cp.Name)
					}
				}
				channels := append([]string{}, a.Channels...)
				slices.Sort(channels)
				row := map[string]any{"id": a.ID, "name": a.Name, "unit": a.Unit, "role": a.Role, "running": a.State == "running",
					"channels": channels, "capabilities": caps}
				if a.ID == c.Agent {
					row["you"] = true
				}
				out = append(out, row)
			}
			return map[string]any{"agents": out}, nil
		},
	}}
}
