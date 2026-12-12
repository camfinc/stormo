package jail

import (
	"slices"
	"testing"
)

// A screened run's command (SharedWritable, only with a read-only home) gets the shared layers
// read-write, the home as a tainted command's; without it they stay read-only. Args carry
// --shared-writable through parse, which refuses it without a read-only home.
func TestSharedWritable(t *testing.T) {
	spec := Spec{Home: "/opt/data", Shared: []string{"/shared/group", "/shared/sales"}, ReadOnlyHome: true, Writable: []string{"/opt/data/work/conv"}}
	access := func(s Spec) map[string]Rule {
		out := map[string]Rule{}
		for _, r := range s.Rules() {
			out[r.Path] = r
		}
		return out
	}
	ro := access(spec)
	for _, d := range spec.Shared {
		if ro[d].Access != RO {
			t.Errorf("tainted %s: %+v", d, ro[d])
		}
	}
	if slices.Contains(spec.Args(), "--shared-writable") {
		t.Errorf("args without SharedWritable: %v", spec.Args())
	}

	spec.SharedWritable = true
	rw := access(spec)
	for _, d := range spec.Shared {
		if rw[d].Access != RW {
			t.Errorf("screened %s: %+v", d, rw[d])
		}
	}
	if rw[spec.Home].Access != 0 || rw["/opt/data/work/conv"].Access != RW || !rw["/opt/data/work/conv"].NoFollow {
		t.Errorf("screened home or work directory: %+v %+v", rw[spec.Home], rw["/opt/data/work/conv"])
	}
	args := spec.Args()
	if !slices.Contains(args, "--shared-writable") {
		t.Fatalf("args = %v", args)
	}
	parsed, path, argv, err := parse(append(args[1:], "/bin/sh", "sh"))
	if err != nil || !parsed.SharedWritable || !parsed.ReadOnlyHome || len(parsed.Shared) != 2 || path != "/bin/sh" || len(argv) != 1 {
		t.Fatalf("roundtrip %+v %s %v %v", parsed, path, argv, err)
	}
	if _, _, _, err := parse([]string{"--home", "/opt/data", "--shared", "/shared/group", "--shared-writable", "--", "/bin/sh", "sh"}); err == nil {
		t.Error("--shared-writable without a read-only home accepted")
	}
}
