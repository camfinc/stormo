package instance

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// scrub.kinds: what an instance may choose for a kind of data, and what it may not.
func TestScrubKinds(t *testing.T) {
	load := func(kinds string) (*Instance, error) {
		dir := t.TempDir()
		body := "name: test\nslug: test\nscrub:\n  rules:\n    - {kind: order-id, pattern: '\\bAB\\d+\\b'}\n" + kinds
		if err := os.WriteFile(filepath.Join(dir, File), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(dir)
	}
	i, err := load("  kinds:\n    phone: {lessons: mask, memory: anywhere}\n    order-id: {lessons: mask}\n    card: off\n    email: {lessons: hold, memory: private}\n")
	if err != nil {
		t.Fatal(err)
	}
	if k := i.ScrubKinds; k["phone"] != (ScrubKind{MaskLessons: true, MemoryAnywhere: true}) || k["order-id"] != (ScrubKind{MaskLessons: true}) || k["card"] != (ScrubKind{Off: true}) || k["email"] != (ScrubKind{}) {
		t.Errorf("kinds = %+v", k)
	}
	if got := i.Holds([]string{"email", "order-id", "phone", "secret"}); !slices.Equal(got, []string{"email", "secret"}) {
		t.Errorf("holds = %v", got)
	}
	if i, err = load(""); err != nil || i.ScrubKinds != nil || len(i.Holds([]string{"phone"})) != 1 {
		t.Errorf("nothing set: %+v %v", i, err)
	}
	for bad, says := range map[string]string{
		"secret: off":                    "always masked",
		"secret: {lessons: mask}":        "always masked",
		"shoe-size: off":                 "not a kind of data",
		"phone: on":                      "must be off",
		"phone: {}":                      "must be off",
		"phone: [mask]":                  "must be off",
		"phone: {lessons: ignore}":       "not a setting",
		"phone: {memry: anywhere}":       "not a setting",
		"order-id: {memory: anywhere}":   "only card, email, phone",
		"phone: {memory: {scope: here}}": "must be off",
	} {
		if _, err := load("  kinds:\n    " + bad + "\n"); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
