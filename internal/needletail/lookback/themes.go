package lookback

import (
	"slices"
	"strings"
	"time"
)

// Use is one program as a conversation ran it.
type Use struct {
	Program
	Session, Root, Job string // Job: the scheduled job's id, "" for any other conversation
	At                 time.Time
	Failed             bool // its command exited non-zero, timed out or was cancelled
	Screened           bool // its conversation held screened web content
}

// Theme is the programs that work on the same thing the same way.
type Theme struct {
	// Key is the resource the programs share (a database file, else the agent's own modules,
	// else hosts, else none) and Ops what the first of them did with it.
	Key      string   `json:"key"`
	Ops      []string `json:"ops"`
	Programs int      `json:"programs"`
	Distinct int      `json:"distinct"` // different texts
	// Roots, Jobs and Days are counted apart: one hourly job alone makes many roots.
	Roots    int    `json:"conversations"`
	Jobs     int    `json:"jobs"`
	Days     int    `json:"days"`
	Failed   int    `json:"failed"`
	Screened int    `json:"screened"`
	First    string `json:"first"`
	Last     string `json:"last"`
	roots    map[string]bool
	jobs     map[string]bool
	days     map[string]bool
	hashes   map[string]bool
}

// Repeated is whether a theme is worth a saved tool: written in three conversations, or by two
// jobs, or on three days.
func (t Theme) Repeated() bool { return t.Roots >= 3 || t.Jobs >= 2 || t.Days >= 3 }

// MinOverlap is how alike two programs' ops must be (Jaccard) to share a theme.
const MinOverlap = 0.5

// key is what a theme is found by: a program's databases, else its own modules, else its hosts,
// else its language (its ops are then the system modules' calls, file kinds and programs run).
func key(p Program) string {
	var db, mod, hosts []string
	for _, r := range p.Resources {
		switch {
		case strings.HasPrefix(r, "module:"):
			mod = append(mod, strings.TrimPrefix(r, "module:"))
		case strings.HasPrefix(r, "host:"):
			hosts = append(hosts, strings.TrimPrefix(r, "host:"))
		default:
			db = append(db, r)
		}
	}
	switch {
	case len(db) > 0:
		return strings.Join(db, "+")
	case len(mod) > 0:
		return "module " + strings.Join(mod, "+")
	case len(hosts) > 0:
		return "host " + strings.Join(hosts, "+")
	}
	return p.Lang + " (files and system modules)"
}

func overlap(a, b []string) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	in := 0
	for _, x := range a {
		if slices.Contains(b, x) {
			in++
		}
	}
	return float64(in) / float64(len(a)+len(b)-in)
}

// Group puts uses into themes, in time order: a use joins the first theme of its key whose ops
// overlap its own by MinOverlap, else starts one. Themes come most-repeated first.
func Group(uses []Use) []Theme {
	slices.SortStableFunc(uses, func(a, b Use) int { return a.At.Compare(b.At) })
	var themes []*Theme
	for _, u := range uses {
		k := key(u.Program)
		var t *Theme
		for _, c := range themes {
			if c.Key == k && overlap(c.Ops, u.Ops) >= MinOverlap {
				t = c
				break
			}
		}
		if t == nil {
			t = &Theme{Key: k, Ops: u.Ops, roots: map[string]bool{}, jobs: map[string]bool{}, days: map[string]bool{}, hashes: map[string]bool{},
				First: u.At.UTC().Format(time.RFC3339)}
			themes = append(themes, t)
		}
		t.Programs++
		t.roots[u.Root] = true
		if u.Job != "" {
			t.jobs[u.Job] = true
		}
		t.days[u.At.UTC().Format(time.DateOnly)] = true
		t.hashes[u.Hash] = true
		if u.Failed {
			t.Failed++
		}
		if u.Screened {
			t.Screened++
		}
		t.Last = u.At.UTC().Format(time.RFC3339)
	}
	out := make([]Theme, 0, len(themes))
	for _, t := range themes {
		t.Roots, t.Jobs, t.Days, t.Distinct = len(t.roots), len(t.jobs), len(t.days), len(t.hashes)
		if t.Ops == nil {
			t.Ops = []string{}
		}
		out = append(out, *t)
	}
	slices.SortStableFunc(out, func(a, b Theme) int {
		if a.Roots != b.Roots {
			return b.Roots - a.Roots
		}
		return b.Programs - a.Programs
	})
	return out
}
