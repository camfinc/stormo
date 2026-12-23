package loop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/camfinc/stormo/pkg/build"
	"github.com/camfinc/stormo/pkg/config"
	"github.com/camfinc/stormo/pkg/engine"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/learning"
	"github.com/camfinc/stormo/pkg/manifest"
	"go.yaml.in/yaml/v3"
)

// Proposals beside lessons and skills: the schedules the agent changed at runtime
// (learnings/proposals/schedules.yaml, with schedules.meta.json, and scripts/ for the scripts it
// wrote or edited for them) and the settings it changed in its
// engine config (learnings/proposals/settings.json). The dream rewrites them; decisions live in the
// watermark, so a decided proposal is not made again.

// SettingProposal is one runtime setting change waiting for review.
type SettingProposal struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Current is the repo's value ("" when the repo sets none).
	Current   string   `json:"current,omitempty"`
	Sensitive bool     `json:"sensitive,omitempty"`
	Opaque    bool     `json:"opaque,omitempty"`
	PII       []string `json:"pii"`
	Nap       string   `json:"nap"`
}

// SchedulesProposal is schedules.meta.json: the proposal's provenance, what the scrubber redacted,
// and the jobs in it that the repo does not have (a reject drops them from the running agent).
type SchedulesProposal struct {
	Nap         string   `json:"nap"`
	Hash        string   `json:"hash"`
	PII         []string `json:"pii"`
	RuntimeJobs []string `json:"runtimeJobs"`
	// Scripts the agent wrote or edited in its scripts dir, in scripts/ beside schedules.yaml: an
	// accept puts them in agents/<id>/scripts/ with the schedules, a reject keeps them out.
	Scripts []ScriptChange `json:"scripts,omitempty"`
}

// ScriptChange is a script in a schedules proposal.
type ScriptChange struct {
	Name   string `json:"name"`   // path in agents/<id>/scripts/
	Status string `json:"status"` // new, or changed (the repo has another version)
	Sha256 string `json:"sha256"` // the agent's version, as napped
	// Stale: the repo changed this script after the agent's instance booted, so accepting would
	// undo the repo's edit; accept is refused (merge by hand, then reject).
	Stale bool `json:"stale,omitempty"`
}

func proposalsRoot(root, agent string) string {
	return filepath.Join(learningsDir(root, agent), "proposals")
}

// SchedulesScriptsDir holds the schedules proposal's scripts.
func SchedulesScriptsDir(root, agent string) string {
	return filepath.Join(proposalsRoot(root, agent), "scripts")
}

func settingsPath(root, agent string) string {
	return filepath.Join(proposalsRoot(root, agent), "settings.json")
}

// settingSighting is the latest change of one setting across the dream's naps.
type settingSighting struct {
	s   engine.Setting
	nap string
}

// noteSettings records the settings nap's instance changed since it booted. A nap from before the
// booted settings were recorded is compared with the repo, sensitive settings left out (what the
// engine adds to its config itself would read as the agent's change).
func noteSettings(rs engine.RuntimeSettings, nap *Nap, body []byte, repo map[string]string, seen map[string]settingSighting) error {
	live, err := rs.Settings(body)
	if err != nil {
		return err
	}
	booted, fallback := map[string]string(nil), true
	if nap.Baseline != nil && nap.Baseline.Settings != nil {
		booted, fallback = nap.Baseline.Settings, false
	}
	for _, s := range live {
		if fallback {
			if s.Sensitive || repo[s.Key] == s.Value {
				continue
			}
		} else if booted[s.Key] == s.Value {
			continue
		}
		seen[s.Key] = settingSighting{s, nap.ID}
	}
	return nil
}

// writeSettings writes settings.json from the changes seen, leaving out what the repo already
// says, values decided before and settings the engine cannot write back.
func writeSettings(rs engine.RuntimeSettings, agent *manifest.Agent, dir string, seen map[string]settingSighting,
	repo map[string]string, wm *Watermark, scrubber *learning.Scrubber) (int, error) {
	out := []SettingProposal{}
	for _, key := range sortedKeys(seen) {
		c := seen[key]
		if repo[key] == c.s.Value {
			continue
		}
		if d, ok := wm.SettingDecisions[key]; ok && d.Hash == build.Sha256([]byte(c.s.Value)) {
			continue
		}
		if _, err := rs.SettingEdit(agent, c.s); err != nil {
			continue
		}
		text, pii := c.s.Value, []string{}
		if !c.s.Opaque {
			text, pii = scrubber.Scrub(c.s.Value)
		}
		if pii == nil {
			pii = []string{}
		}
		out = append(out, SettingProposal{Key: key, Value: text, Current: repo[key], Sensitive: c.s.Sensitive, Opaque: c.s.Opaque, PII: pii, Nap: c.nap})
	}
	if len(out) == 0 {
		return 0, nil
	}
	body, err := learning.MarshalIndent(out)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	return len(out), os.WriteFile(filepath.Join(dir, "settings.json"), append(body, '\n'), 0o644)
}

func repoSettings(rs engine.RuntimeSettings, agent *manifest.Agent, agentDir string) (map[string]string, error) {
	list, err := rs.RepoSettings(agent, agentDir)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, s := range list {
		out[s.Key] = s.Value
	}
	return out, nil
}

// ListSettingProposals reads settings.json.
func ListSettingProposals(root, agent string) ([]SettingProposal, error) {
	out := []SettingProposal{}
	body, err := os.ReadFile(settingsPath(root, agent))
	if os.IsNotExist(err) {
		return out, nil
	} else if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("%s settings.json: %w", agent, err)
	}
	return out, nil
}

// Decider names who made a review decision: empty for a person, else the core's review.
type Decider struct {
	By     string
	Reason string
}

// DecideSetting accepts (writes it to the repo through the engine's SettingEdit) or rejects a
// setting proposal, and records the decision.
func DecideSetting(inst *instance.Instance, agentID, key, decision string, who Decider) (*SettingProposal, error) {
	return DecideSettingIf(inst, agentID, key, decision, who, nil)
}

// DecideSettingIf is DecideSetting once check passes on the proposal as it reads now, with the
// agent's learning state locked from that read to the write (a linked device decides exactly the
// value it was shown).
func DecideSettingIf(inst *instance.Instance, agentID, key, decision string, who Decider, check func(SettingProposal) error) (*SettingProposal, error) {
	root := inst.Root
	unlock, err := learning.LockLedger(root, agentID, 10*time.Second)
	if err != nil {
		return nil, err
	}
	defer unlock()
	props, err := ListSettingProposals(root, agentID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(props, func(p SettingProposal) bool { return p.Key == key })
	if i < 0 {
		return nil, fmt.Errorf("%s: no setting proposal %s", agentID, key)
	}
	prop := props[i]
	if check != nil {
		if err := check(prop); err != nil {
			return nil, err
		}
	}
	if decision == "accepted" {
		if len(prop.PII) > 0 {
			return nil, fmt.Errorf("%s: %s was redacted (%v); set it by hand in the agent's files, then reject the proposal", agentID, key, prop.PII)
		}
		agent, err := manifest.Load(root, agentID, inst.Names.Secret)
		if err != nil {
			return nil, err
		}
		eng, err := engineFor(agent.Engine.Kind, inst)
		if err != nil {
			return nil, err
		}
		rs, ok := eng.(engine.RuntimeSettings)
		if !ok {
			return nil, fmt.Errorf("%s: the %s engine has no runtime settings", agentID, eng.Kind())
		}
		edit, err := rs.SettingEdit(agent, engine.Setting{Key: prop.Key, Value: prop.Value, Sensitive: prop.Sensitive, Opaque: prop.Opaque})
		if err != nil {
			return nil, err
		}
		if err := config.SetPath(inst, agentID, edit.File, edit.Path, edit.Value); err != nil {
			return nil, err
		}
	}
	props = slices.Delete(props, i, i+1)
	if len(props) == 0 {
		if err := os.Remove(settingsPath(root, agentID)); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		pruneEmpty(proposalsRoot(root, agentID))
	} else {
		body, err := learning.MarshalIndent(props)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(settingsPath(root, agentID), append(body, '\n'), 0o644); err != nil {
			return nil, err
		}
	}
	wm, err := LoadWatermark(root, agentID)
	if err != nil {
		return nil, err
	}
	wm.SettingDecisions[key] = SkillDecision{Hash: build.Sha256([]byte(prop.Value)), Decision: decision, At: IsoMillis(time.Now()), By: who.By, Reason: who.Reason}
	return &prop, SaveWatermark(root, agentID, wm)
}

// writeSchedules writes schedules.yaml and its meta for the agent's runtime schedules and the scripts
// it wrote for them, unless both match the repo or this exact proposal was decided before. Jobs a
// reviewer rejected are left out.
func writeSchedules(dir string, live, repo []manifest.Schedule, scripts []runtimeScript, nap string, wm *Watermark, scrubber *learning.Scrubber) (bool, error) {
	repoIDs := map[string]bool{}
	for _, s := range repo {
		repoIDs[s.ID] = true
	}
	kept, runtime := []manifest.Schedule{}, []string{}
	for _, s := range live {
		if !repoIDs[s.ID] {
			if slices.Contains(wm.RejectedJobs, s.ID) {
				continue
			}
			if s.Steered {
				continue // it picks its own dates: agent.yaml could only freeze one of them
			}
			if s.At != "" && s.Done {
				continue // a one-time job of its own that ran: nothing left for agent.yaml to keep
			}
			runtime = append(runtime, s.ID)
		} else if s.Steered {
			// accepted before it got its goal: its dates are not a change to agent.yaml
			s = repo[slices.IndexFunc(repo, func(r manifest.Schedule) bool { return r.ID == s.ID })]
		}
		kept = append(kept, s)
	}
	if sameSchedules(kept, repo) && len(scripts) == 0 {
		return false, nil
	}
	body, err := yaml.Marshal(map[string]any{"schedules": kept})
	if err != nil {
		return false, err
	}
	text, pii := scrubber.Scrub(string(body))
	// The hash covers the scripts too, so a decision is on exactly what was reviewed.
	hashed := text
	changes, texts := []ScriptChange{}, map[string]string{}
	for _, sc := range scripts {
		t, found := scrubber.Scrub(sc.Body)
		for _, f := range found {
			if !slices.Contains(pii, f) {
				pii = append(pii, f)
			}
		}
		changes = append(changes, sc.ScriptChange)
		texts[sc.Name] = t
		hashed += "\n" + sc.Name + " " + build.Sha256([]byte(t))
	}
	hash := build.Sha256([]byte(hashed))
	if wm.ScheduleDecision != nil && wm.ScheduleDecision.Hash == hash {
		return false, nil
	}
	if pii == nil {
		pii = []string{}
	}
	sort.Strings(pii)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(dir, "schedules.yaml"), []byte(text), 0o644); err != nil {
		return false, err
	}
	for _, c := range changes {
		dst := filepath.Join(dir, "scripts", c.Name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return false, err
		}
		if err := os.WriteFile(dst, []byte(texts[c.Name]), 0o644); err != nil {
			return false, err
		}
	}
	if len(changes) == 0 {
		changes = nil
	}
	meta, _ := learning.MarshalIndent(SchedulesProposal{Nap: nap, Hash: hash, PII: pii, RuntimeJobs: runtime, Scripts: changes})
	return true, os.WriteFile(filepath.Join(dir, "schedules.meta.json"), append(meta, '\n'), 0o644)
}

// ReadSchedulesProposal is the schedules proposal and its meta; nil when there is none.
func ReadSchedulesProposal(root, agent string) ([]manifest.Schedule, *SchedulesProposal, error) {
	dir := proposalsRoot(root, agent)
	body, err := os.ReadFile(filepath.Join(dir, "schedules.yaml"))
	if os.IsNotExist(err) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	var doc struct {
		Schedules []manifest.Schedule `yaml:"schedules"`
	}
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return nil, nil, fmt.Errorf("%s schedules.yaml: %w", agent, err)
	}
	meta := &SchedulesProposal{Hash: build.Sha256(body), PII: []string{}, RuntimeJobs: []string{}}
	if b, err := os.ReadFile(filepath.Join(dir, "schedules.meta.json")); err == nil {
		if err := json.Unmarshal(b, meta); err != nil {
			return nil, nil, fmt.Errorf("%s schedules.meta.json: %w", agent, err)
		}
	}
	if doc.Schedules == nil {
		doc.Schedules = []manifest.Schedule{}
	}
	return doc.Schedules, meta, nil
}

// DecideSchedules accepts the schedules proposal (agent.yaml's schedules: becomes it, and its scripts
// go to agents/<id>/scripts/ first, since a schedule may name only a script the repo has) or rejects
// it (the runtime jobs and scripts in it are dropped on the agent's next start), and records the
// decision.
func DecideSchedules(inst *instance.Instance, agentID, decision string, who Decider) (*SchedulesProposal, error) {
	unlock, err := learning.LockLedger(inst.Root, agentID, 10*time.Second)
	if err != nil {
		return nil, err
	}
	defer unlock()
	root := inst.Root
	list, meta, err := ReadSchedulesProposal(root, agentID)
	if err != nil {
		return nil, err
	}
	if meta == nil {
		return nil, fmt.Errorf("%s: no schedules proposal", agentID)
	}
	if decision == "accepted" {
		if len(meta.PII) > 0 {
			return nil, fmt.Errorf("%s: the schedules proposal was redacted (%v); copy what you want into agent.yaml by hand, then reject it", agentID, meta.PII)
		}
		for _, c := range meta.Scripts {
			if c.Stale {
				return nil, fmt.Errorf("%s: the repo changed scripts/%s after the agent edited it; merge what you want by hand, then reject the proposal", agentID, c.Name)
			}
		}
		undo, err := acceptScripts(root, agentID, meta.Scripts)
		if err != nil {
			return nil, err
		}
		if err := config.SetPath(inst, agentID, "agent.yaml", []string{"schedules"}, list); err != nil {
			undo()
			return nil, err
		}
	}
	wm, err := LoadWatermark(root, agentID)
	if err != nil {
		return nil, err
	}
	if decision == "rejected" {
		for _, id := range meta.RuntimeJobs {
			if !slices.Contains(wm.RejectedJobs, id) {
				wm.RejectedJobs = append(wm.RejectedJobs, id)
			}
		}
		sort.Strings(wm.RejectedJobs)
		for _, c := range meta.Scripts {
			if wm.RejectedScripts == nil {
				wm.RejectedScripts = map[string]string{}
			}
			wm.RejectedScripts[c.Name] = c.Sha256
		}
	}
	wm.ScheduleDecision = &SkillDecision{Hash: meta.Hash, Decision: decision, At: IsoMillis(time.Now()), By: who.By, Reason: who.Reason}
	if err := SaveWatermark(root, agentID, wm); err != nil {
		return nil, err
	}
	dir := proposalsRoot(root, agentID)
	for _, f := range []string{"schedules.yaml", "schedules.meta.json"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	if err := os.RemoveAll(SchedulesScriptsDir(root, agentID)); err != nil {
		return nil, err
	}
	pruneEmpty(dir)
	return meta, nil
}

// scriptPath: a relative, clean path with no hidden or parent segments.
func scriptPath(name string) bool {
	if name == "" || filepath.IsAbs(name) || filepath.ToSlash(filepath.Clean(name)) != name {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg[0] == '.' {
			return false
		}
	}
	return true
}

// acceptScripts copies a schedules proposal's scripts into agents/<id>/scripts/; undo puts back what
// was there, for when agent.yaml then refuses the schedules.
func acceptScripts(root, agentID string, scripts []ScriptChange) (undo func(), err error) {
	type prev struct {
		path string
		body []byte // nil: the file did not exist
	}
	done := []prev{}
	undo = func() {
		for _, p := range slices.Backward(done) {
			if p.body == nil {
				_ = os.Remove(p.path)
			} else {
				_ = os.WriteFile(p.path, p.body, 0o644)
			}
		}
	}
	for _, c := range scripts {
		if !scriptPath(c.Name) {
			undo()
			return nil, fmt.Errorf("%s: proposed script %q is not a path inside scripts/", agentID, c.Name)
		}
		body, err := os.ReadFile(filepath.Join(SchedulesScriptsDir(root, agentID), c.Name))
		if err != nil {
			undo()
			return nil, fmt.Errorf("%s: proposed script %s: %w", agentID, c.Name, err)
		}
		dst := filepath.Join(manifest.AgentDir(root, agentID), "scripts", c.Name)
		old, err := os.ReadFile(dst)
		if err != nil && !os.IsNotExist(err) {
			undo()
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			undo()
			return nil, err
		}
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			undo()
			return nil, err
		}
		done = append(done, prev{dst, old})
	}
	return undo, nil
}

// PendingChanges counts an agent's open runtime proposals: its schedules (one proposal) and each
// setting.
func PendingChanges(root, agent string) int {
	n := 0
	if fileExists(filepath.Join(proposalsRoot(root, agent), "schedules.yaml")) {
		n++
	}
	if props, err := ListSettingProposals(root, agent); err == nil {
		n += len(props)
	}
	return n
}
