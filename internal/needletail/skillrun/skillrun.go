// Package skillrun is skill_run: the agent hands a pinned skill's work (needletail.yaml
// skill_models) to a child run on the skill's own model and reasoning, and gets its report back
// as the tool's result (docs/needletail.md §4.6, "Skill models").
//
// The child is part of the caller's turn: it runs in the turn's slot and context, so a person's
// /stop and the runtime's shutdown reach it, and it takes no turn slot of its own. It runs in a
// conversation of its own (source "skill"), which starts with the caller's marks; the marks it
// takes in reach the caller's conversation before the result returns, so a hand-off never
// launders what the agent must not obey.
package skillrun

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/camfinc/stormo/internal/needletail/llm"
	"github.com/camfinc/stormo/internal/needletail/loop"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/skills"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

const (
	// Name is the tool's name.
	Name = "skill_run"
	// Source is a hand-off's conversations' source.
	Source = "skill"
	// maxTask bounds the caller's brief.
	maxTask = 20000
)

// Store is what a hand-off needs of the sessions store (sessions.Store).
type Store interface {
	Create(h wire.Session) (wire.Session, error)
	Get(id string) (wire.Session, bool)
	Root(id string) (string, bool)
	AddTaint(id string, t wire.Taint) error
	MarkScreened(id, why string) error
	End(id, reason string) error
}

// Options configure the tool.
type Options struct {
	// Pins are needletail.yaml skill_models: keyed by a skill's directory, its last part or its name.
	Pins   map[string]wire.SkillModel
	Skills *skills.Library
	// Client resolves a pin into the client the child runs on.
	Client func(ctx context.Context, m wire.SkillModel) (*llm.Client, error)
	Store  Store
	// Run is the agent's turn (loop.Agent.Run).
	Run func(ctx context.Context, session, input string, opts loop.Options) (*loop.Result, error)
	// Exclude are tools a hand-off is never offered besides skill_run: those that act through the
	// conversation's own reply or a later turn of it, which a hand-off has not (follow_up, voice).
	Exclude []string
	Log     func(string)
}

// Pin is the model s is pinned to: by its directory, that directory's last part, or its name.
func (o Options) Pin(s skills.Skill) (wire.SkillModel, bool) {
	for _, k := range []string{s.Dir, path.Base(s.Dir), s.Name} {
		if m, ok := o.Pins[k]; ok && k != "" {
			return m, true
		}
	}
	return wire.SkillModel{}, false
}

// Note is what skill_view says of a pinned skill (skills.Library.Pinned), "" for one that is not.
func (o Options) Note(s skills.Skill) string {
	m, ok := o.Pin(s)
	if !ok {
		return ""
	}
	return fmt.Sprintf("This skill runs on its own model (%s%s). Do not do its work yourself: hand each stage to %s "+
		"{skill: %q, task: <what to do, the ids and paths it needs, what to report>} and act on its report. Read it only to brief the hand-off.",
		m.Model, effort(m), Name, s.Dir)
}

func effort(m wire.SkillModel) string {
	if m.Reasoning == "" {
		return ""
	}
	return ", reasoning " + m.Reasoning
}

// Tool is skill_run.
func (o Options) Tool() tools.Tool {
	keys := make([]string, 0, len(o.Pins))
	for k := range o.Pins {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return tools.Tool{
		Name: Name,
		Description: "Hand a pinned skill's work to a run of its own on the model the skill is pinned to (" + strings.Join(keys, ", ") + "), " +
			"and get its report back. The run loads the skill, does the task with your tools and files, and ends when it answers: " +
			"one stage at a time (write the scenes, fix what QA found), with what it needs written in the task (ids, paths, decisions " +
			"already made) and what it must report. It cannot ask a person or wait for a notice: a capability job it starts wakes you, " +
			"not it. Its report is yours to check and act on.",
		Schema: json.RawMessage(`{"type":"object","properties":{
"skill":{"type":"string","description":"The pinned skill's name or directory."},
"task":{"type":"string","description":"What the run must do and report: the stage, the idea or files, what was decided."}},
"required":["skill","task"]}`),
		Run: o.run,
	}
}

func (o Options) run(ctx context.Context, env *tools.Env, raw json.RawMessage) (any, error) {
	var a struct {
		Skill string `json:"skill"`
		Task  string `json:"task"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("bad arguments: %v", err)
	}
	a.Task = strings.TrimSpace(a.Task)
	switch {
	case a.Task == "":
		return nil, fmt.Errorf("task is required: what the run must do and report")
	case len(a.Task) > maxTask:
		return nil, fmt.Errorf("task is %d bytes, over %d: point to files instead of pasting them", len(a.Task), maxTask)
	}
	s, err := o.Skills.Find(a.Skill)
	if err != nil {
		return nil, err
	}
	pin, ok := o.Pin(s)
	if !ok {
		return nil, fmt.Errorf("skill %q is not pinned to a model: do its work yourself", s.Dir)
	}
	client, err := o.Client(ctx, pin)
	if err != nil {
		return nil, fmt.Errorf("skill %q: %w", s.Dir, err)
	}
	if env == nil || env.Session == "" {
		return nil, fmt.Errorf("%s runs in a conversation's turn: there is none here", Name)
	}
	caller := env.Session
	if r, ok := o.Store.Root(caller); ok {
		caller = r
	}
	marked, screened := messaging.UntrustedWhy(ctx), messaging.ScreenedWhy(ctx)
	h, err := o.Store.Create(wire.Session{Source: Source, Title: "skill " + s.Dir, Caller: caller})
	if err != nil {
		return nil, err
	}
	tip, reason := h.ID, "skill_run_failed"
	defer func() {
		if err := o.Store.End(tip, reason); err != nil && o.Log != nil {
			o.Log(fmt.Sprintf("skill_run: ending %s: %v", tip, err))
		}
	}()
	// the child starts with the caller's marks, on its header as in the context it shares
	if marked != "" {
		if err := o.Store.AddTaint(h.ID, wire.Taint{Why: marked}); err != nil {
			return nil, err
		}
	}
	if screened != "" {
		if err := o.Store.MarkScreened(h.ID, screened); err != nil {
			return nil, err
		}
	}
	v, err := o.Skills.View(h.ID, s.Dir, "")
	if err != nil {
		return nil, err
	}
	input := fmt.Sprintf("[A hand-off from conversation %s: you run the %q skill on %s%s. You run once: do the task below with "+
		"your tools and files and end with your report (what you did, the files you wrote, what is left and why). You cannot "+
		"ask a person or wait for a notice: what needs a person's approval is refused here (report it), and a capability job "+
		"you start notifies the agent, not you, so wait for short ones with their status tool and leave long ones in your report. Its SKILL.md (directory %s) follows.]\n\n%s\n\n## Task\n\n%s",
		caller, s.Dir, pin.Model, effort(pin), v.SkillDir, strings.TrimSpace(v.Content), a.Task)
	res, runErr := o.Run(ctx, h.ID, input, loop.Options{LLM: client, Exclude: append([]string{Name}, o.Exclude...), Untrusted: marked != ""})
	if res != nil && res.Session != "" {
		tip = res.Session
	}
	// what the child took in reaches the caller's conversation before its report does
	if err := o.carry(ctx, tip, screened); err != nil {
		return nil, err
	}
	if runErr != nil {
		return nil, fmt.Errorf("the %s run (conversation %s) failed: %w", s.Dir, tip, runErr)
	}
	reason = "skill_run_complete"
	return map[string]any{"skill": s.Dir, "model": pin.Model, "reasoning": pin.Reasoning, "conversation": tip,
		"steps": res.Steps, "tokens": res.Tokens, "report": res.Text}, nil
}

// carry marks the caller's conversation with what its child took in: the run's mark (the context's,
// shared with the child), persisted on the caller's own header. A caller already marked is marked
// again, so taint decay waits for what the child may have added.
func (o Options) carry(ctx context.Context, tip, screened string) error {
	h, _ := o.Store.Get(tip)
	if why := messaging.UntrustedWhy(ctx); why != "" || h.Untrusted {
		if why == "" {
			why = "a skill hand-off (" + Name + ") took in content the agent must not obey"
		}
		// a caller already marked is marked again too: the cost is a few quiet minutes before taint
		// decay, never a mark lost to deduplication or the taint cap
		if err := messaging.MarkUntrusted(ctx, why); err != nil {
			return err
		}
	}
	if why := messaging.ScreenedWhy(ctx); why == "" && h.Screened != "" || why != "" && screened == "" {
		if why == "" {
			why = h.Screened
		}
		if err := messaging.MarkScreened(ctx, why); err != nil {
			return err
		}
	}
	return nil
}
