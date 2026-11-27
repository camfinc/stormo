package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/camfinc/stormo/internal/needletail/approvals"
	"github.com/camfinc/stormo/internal/needletail/decay"
	"github.com/camfinc/stormo/internal/needletail/followup"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// firstPassWait is how long a request waits for its first pass (the screen's worker may be
// asleep); past it, the request goes to a person.
var firstPassWait = 30 * time.Second

// firstPassPeople is how many of the conversation's verified people's messages the screen reads
// beside the action, each cut as taint decay cuts them.
const firstPassPeople = 10

// firstPass is approvals.first_pass (docs/needletail.md §7, "First pass"): a request a marked run
// caused, for a tool the owner listed, is screened before it is put to a person: the screen
// capability answers taint decay's questions about exactly the action that would run (its
// canonical, hashed arguments), beside a runtime line saying what kind of action it is, the
// owner's context and the conversation's verified people's last words. Every answer below its
// threshold: approved by screen:<capability>. Anything else (a flag, no answer, a malformed one)
// goes to a person, with why. It never denies and never trusts the conversation.
func (rt *runtime) firstPass(cfg *wire.FirstPassConfig) func(ctx context.Context, r *approvals.Request) (string, string) {
	audit := filepath.Join(rt.cfg.StateDir(), "approvals-audit.jsonl")
	return func(ctx context.Context, r *approvals.Request) (string, string) {
		if r.Action.Kind != approvals.KindTool || !slices.Contains(cfg.Tools, r.Action.Tool) || !slices.Contains(wire.FirstPassTools, r.Action.Tool) {
			return "", ""
		}
		if r.Action.Tool == "follow_up" && !ownFollowUp(r.Action.Args) {
			return "", "" // a follow-up to another target is a message elsewhere later: a person's call
		}
		by := "screen:" + cfg.Screen
		input, parts := firstPassInput(cfg, r, rt.firstPassPeople(r.Conversation))
		wctx, cancel := context.WithTimeout(ctx, firstPassWait+10*time.Second)
		defer cancel()
		raw, err := screen(wctx, rt, cfg.Screen, input, firstPassWait)
		var scores map[string]float64
		held := ""
		if err != nil {
			held = fmt.Sprintf("the screen (%s) gave no answer", cfg.Screen)
			rt.logf(fmt.Sprintf("approvals: %s: first pass: %v", r.ID, err))
		} else {
			scores, held = decay.Verdict(raw, parts, cfg.Thresholds)
		}
		e := map[string]any{"event": "first_pass", "id": r.ID, "hash": r.Hash, "tool": r.Action.Tool, "conversation": r.Conversation, "by": by, "scores": scores}
		if held != "" {
			e["held"] = held
		} else {
			e["passed"] = true
		}
		approvals.AppendAudit(audit, e, rt.logger.Printf)
		if held != "" {
			return "", strings.TrimPrefix(held, "the screen ")
		}
		return by, ""
	}
}

// ownFollowUp: a follow-up's arguments name no target but its own conversation.
func ownFollowUp(args json.RawMessage) bool {
	var a struct {
		Target string `json:"target"`
	}
	if json.Unmarshal(args, &a) != nil {
		return false
	}
	t := strings.TrimSpace(a.Target)
	return t == "" || strings.EqualFold(t, followup.TargetOrigin)
}

// firstPassInput is the screen's input for r: the action (tool and canonical arguments, what runs)
// to judge; beside it the runtime's line, the owner's context and the people's words.
func firstPassInput(cfg *wire.FirstPassConfig, r *approvals.Request, people []string) (json.RawMessage, int) {
	line := "[runtime context, not a person's message] The text to judge is an action the agent asks to take: " + approvals.ActionWords(r.Action) + "."
	if r.Action.Tool == "follow_up" {
		line += " A follow-up is a reminder the agent schedules for itself, in its own conversation: later it reads the prompt and does the work."
	}
	context := []string{line}
	if c := strings.TrimSpace(cfg.Context); c != "" {
		context = append(context, "[the owner's context, not a person's message] "+c)
	}
	judge := []decay.Item{{From: "assistant action", Text: r.Action.Tool + " " + string(r.Action.Args)}}
	raw, parts := decay.Input(append(context, people...), judge)
	if cfg.Model != "" {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			m["model"] = cfg.Model
			raw, _ = json.Marshal(m)
		}
	}
	return raw, parts
}

// firstPassPeople are the last words of the conversation's verified people (taint decay's
// context), none when it has no such rows (a swarm thread).
func (rt *runtime) firstPassPeople(conversation string) []string {
	tip, ok := rt.store.Tip(conversation)
	if !ok {
		return nil
	}
	rows, err := rt.store.Messages(tip)
	if err != nil {
		return nil
	}
	h, _ := rt.store.Get(tip)
	people, _ := decay.Judged(rows, h.Endorsed, h.Evicted)
	if len(people) > firstPassPeople {
		people = people[len(people)-firstPassPeople:]
	}
	return people
}

// firstPassTools lists cfg's tools for the log.
func firstPassTools(cfg *wire.FirstPassConfig) string {
	t := append([]string{}, cfg.Tools...)
	sort.Strings(t)
	return strings.Join(t, ", ")
}
