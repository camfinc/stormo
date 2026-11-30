package loop

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/camfinc/stormo/pkg/engine"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/learning"
)

// stateNap writes a nap holding a state file and a raw one, with old bodies (past blobGrace).
func stateNap(t *testing.T, s FsStore, id, state string) {
	t.Helper()
	files := []NapFile{}
	for _, f := range []struct {
		path, body string
		class      engine.FileClass
	}{{"state/app/orders.db", state, engine.State}, {"sessions/" + id + ".jsonl", "raw " + id, engine.Raw}} {
		sum := sha256.Sum256([]byte(f.body))
		sha := hex.EncodeToString(sum[:])
		key := BlobKey("atlas", f.class, sha)
		if err := s.Put(key, []byte(f.body)); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-2 * blobGrace)
		_ = os.Chtimes(filepath.Join(s.Root, key), past, past)
		files = append(files, NapFile{Path: f.path, Class: f.class, Sha256: sha, Size: len(f.body)})
	}
	b, _ := learning.MarshalIndent(Nap{ID: id, Agent: "atlas", TakenAt: IsoMillis(time.Now()), Files: files})
	if err := s.Put(NapKey("atlas", id), b); err != nil {
		t.Fatal(err)
	}
	ptr, _ := learning.MarshalCompact(map[string]string{"nap": id})
	_ = s.Put("atlas/latest.json", ptr)
}

func TestPruneKeepsEachDaysStateForThirtyDays(t *testing.T) {
	root := t.TempDir()
	inst := &instance.Instance{Root: root}
	s := FsStore{Root: filepath.Join(root, "store")}
	day := func(ago int) string { return time.Now().UTC().AddDate(0, 0, -ago).Format("20060102") }
	// three days, two naps each, then three newest naps today
	ids := []string{day(3) + "T010000000Z-x", day(3) + "T230000000Z-x", day(2) + "T010000000Z-x", day(2) + "T230000000Z-x",
		day(1) + "T010000000Z-x", day(1) + "T230000000Z-x", day(0) + "T000001000Z-x", day(0) + "T000002000Z-x", day(0) + "T000003000Z-x"}
	for i, id := range ids {
		stateNap(t, s, id, "orders v"+string(rune('a'+i)))
	}
	last := ids[len(ids)-1]
	if err := SaveWatermark(root, "atlas", &Watermark{LastNap: &last}); err != nil {
		t.Fatal(err)
	}
	r, err := Prune(inst, "atlas", s, 0)
	if err != nil || r.Naps != 6 || r.Kept != 3 {
		t.Fatalf("prune %+v %v", r, err)
	}
	keeps, err := StateKeeps(s, "atlas")
	if err != nil || len(keeps) != 4 {
		t.Fatalf("keeps %+v %v", keeps, err)
	}
	// the newest nap of each day, its state only (raw sessions never stay)
	if keeps[1].Day != day(1) || keeps[1].Nap != ids[5] || len(keeps[1].Files) != 1 || keeps[1].Files[0].Class != engine.State {
		t.Errorf("yesterday's keep %+v", keeps[1])
	}
	out := filepath.Join(t.TempDir(), "restore")
	k, err := ExportStateKeep(s, "atlas", day(3)[:4]+"-"+day(3)[4:6]+"-"+day(3)[6:], out)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "state/app/orders.db")); string(b) != "orders vb" || k.Nap != ids[1] {
		t.Errorf("exported %q from %s", b, k.Nap)
	}
	if _, err := ExportStateKeep(s, "atlas", day(3), out); err == nil {
		t.Error("exported into a folder that is not empty")
	}
	// the morning naps' state went with them; the raw bodies of every pruned nap went too
	for _, id := range []string{ids[0], ids[2], ids[4]} {
		var n Nap
		if ok, _ := ReadJSON(s, NapKey("atlas", id), &n); ok {
			t.Errorf("%s kept", id)
		}
	}
	sum := sha256.Sum256([]byte("raw " + ids[1]))
	if ok, _ := s.Exists(BlobKey("atlas", engine.Raw, hex.EncodeToString(sum[:]))); ok {
		t.Error("a pruned nap's raw body stayed")
	}
	// past KeepStateDays a keep goes, and then its bodies
	old := time.Now().UTC().AddDate(0, 0, -(KeepStateDays + 2)).Format("20060102")
	b, _ := learning.MarshalIndent(StateKeep{Day: old, Nap: old + "T000000000Z-x", Files: keeps[3].Files})
	_ = s.Put(KeepKey("atlas", old), b)
	if _, err := Prune(inst, "atlas", s, 0); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.Exists(KeepKey("atlas", old)); ok {
		t.Error("an old keep stayed")
	}
	if keeps, _ := StateKeeps(s, "atlas"); len(keeps) != 4 {
		t.Errorf("keeps now %d", len(keeps))
	}
}
