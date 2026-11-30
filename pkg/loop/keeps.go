package loop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/camfinc/stormo/pkg/engine"
)

// State keeps (docs/tables.md, "An agent's internal data"): naps go once the dream folds them,
// so an agent's own data (its state: the scripts' databases and files under the state dir, the
// runtime's state) would be recoverable only from the last few. Before a prune deletes anything,
// the newest nap of each day leaves a keep, <agent>/keeps/<YYYYMMDD>.json: that nap's state files
// only (never learning material or raw sessions). Their bodies stay while a keep names them, and a
// keep goes after KeepStateDays.

// KeepStateDays is how many days of daily state keeps stay.
const KeepStateDays = 30

// StateKeep is one day's keep.
type StateKeep struct {
	Day     string    `json:"day"` // YYYYMMDD (UTC)
	Nap     string    `json:"nap"`
	TakenAt string    `json:"takenAt"`
	Files   []NapFile `json:"files"`
}

// KeepKey is the store key of agent's keep for day (YYYYMMDD).
func KeepKey(agent, day string) string { return agent + "/keeps/" + day + ".json" }

// napDay is the UTC day a nap id names ("" when it does not start with one).
func napDay(id string) string {
	if len(id) < 9 || id[8] != 'T' || strings.Trim(id[:8], "0123456789") != "" {
		return ""
	}
	return id[:8]
}

// updateKeeps writes a keep for each day whose newest nap is newer than the day's keep, removes
// keeps older than KeepStateDays, and returns the bodies the remaining keeps name.
func updateKeeps(s Store, agent string, ids []string, now time.Time) (map[string]bool, error) {
	newest := map[string]string{}
	for _, id := range ids { // oldest first
		if d := napDay(id); d != "" {
			newest[d] = id
		}
	}
	cutoff := now.UTC().AddDate(0, 0, -KeepStateDays).Format("20060102")
	for day, id := range newest {
		if day < cutoff {
			continue
		}
		var k StateKeep
		if ok, err := ReadJSON(s, KeepKey(agent, day), &k); err != nil {
			return nil, err
		} else if ok && k.Nap >= id {
			continue
		}
		var n Nap
		if ok, err := ReadJSON(s, NapKey(agent, id), &n); err != nil || !ok {
			continue // a nap being written or gone: the next prune keeps the day
		}
		keep := StateKeep{Day: day, Nap: id, TakenAt: n.TakenAt, Files: []NapFile{}}
		for _, f := range n.Files {
			if f.Class == engine.State {
				keep.Files = append(keep.Files, f)
			}
		}
		body, err := json.MarshalIndent(keep, "", " ")
		if err != nil {
			return nil, err
		}
		if err := s.Put(KeepKey(agent, day), body); err != nil {
			return nil, err
		}
	}
	keys, err := s.List(agent + "/keeps/")
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, key := range keys {
		day := strings.TrimSuffix(strings.TrimPrefix(key, agent+"/keeps/"), ".json")
		if day < cutoff {
			if err := s.Delete(key); err != nil {
				return nil, err
			}
			continue
		}
		var k StateKeep
		if ok, err := ReadJSON(s, key, &k); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		for _, f := range k.Files {
			used[BlobKey(agent, f.Class, f.Sha256)] = true
		}
	}
	return used, nil
}

// StateKeeps lists agent's keeps, newest first.
func StateKeeps(s Store, agent string) ([]StateKeep, error) {
	keys, err := s.List(agent + "/keeps/")
	if err != nil {
		return nil, err
	}
	out := []StateKeep{}
	for _, key := range keys {
		var k StateKeep
		if ok, err := ReadJSON(s, key, &k); err != nil {
			return nil, err
		} else if ok {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day > out[j].Day })
	return out, nil
}

// ExportStateKeep writes the state files of agent's keep for day (YYYYMMDD or YYYY-MM-DD) under
// dir, at their home paths, for a person to put back. dir must be new or empty.
func ExportStateKeep(s Store, agent, day, dir string) (*StateKeep, error) {
	day = strings.ReplaceAll(day, "-", "")
	var k StateKeep
	if ok, err := ReadJSON(s, KeepKey(agent, day), &k); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("%s has no state keep for %s (stormo state keeps %s lists them)", agent, day, agent)
	}
	if es, err := os.ReadDir(dir); err == nil && len(es) > 0 {
		return nil, fmt.Errorf("%s is not empty: export into a new folder", dir)
	}
	for _, f := range k.Files {
		body, err := s.Get(BlobKey(agent, f.Class, f.Sha256))
		if err != nil {
			return nil, err
		}
		if body == nil {
			return nil, fmt.Errorf("%s: the body of %s is missing from the store", day, f.Path)
		}
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		if rel, err := filepath.Rel(dir, p); err != nil || strings.HasPrefix(rel, "..") {
			return nil, fmt.Errorf("%s: %s leaves the folder", day, f.Path)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, body, 0o600); err != nil {
			return nil, err
		}
	}
	return &k, nil
}
