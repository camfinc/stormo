package loop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/camfinc/stormo/pkg/build"
	"github.com/camfinc/stormo/pkg/engine"
)

// A new agent's first nap may hold its skills' usage and nothing learned yet: no memory made
// learnings/ before the dream writes the usage there, which failed every dream it would ever have.
func TestFirstDreamWithOnlySkillUsage(t *testing.T) {
	inst := reviewInstance(t)
	learnings := learningsDir(inst.Root, "atlas")
	if err := os.RemoveAll(learnings); err != nil {
		t.Fatal(err)
	}
	store := FsStore{Root: t.TempDir()}
	usage := []byte(`{"crm-api":{"use_count":1}}`)
	sha := build.Sha256(usage)
	if err := store.Put(BlobKey("atlas", engine.Learning, sha), usage); err != nil {
		t.Fatal(err)
	}
	nap, _ := json.Marshal(Nap{ID: "nap-a", Agent: "atlas", Unit: "sales", Engine: "hermes", Instance: "instance", TakenAt: "2026-12-10T10:00:00Z",
		Files: []NapFile{{Path: "skills/.usage.json", Class: engine.Learning, Sha256: sha, Size: len(usage)}}})
	if err := store.Put(NapKey("atlas", "nap-a"), nap); err != nil {
		t.Fatal(err)
	}
	if _, err := Dream(inst, "atlas", store); err != nil {
		t.Fatalf("the first dream failed: %v", err)
	}
	if got := read(t, filepath.Join(learnings, "skill-usage.json")); got != string(usage) {
		t.Errorf("skill-usage.json = %q", got)
	}
	if wm, err := LoadWatermark(inst.Root, "atlas"); err != nil || wm.LastNap == nil || *wm.LastNap != "nap-a" {
		t.Errorf("watermark = %+v, %v: the nap was not folded", wm, err)
	}
}
