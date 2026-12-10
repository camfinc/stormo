package instance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mk(t *testing.T, dir, yaml string) string {
	t.Helper()
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, File), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFindOrder(t *testing.T) {
	tmp := t.TempDir()
	a := mk(t, filepath.Join(tmp, "a"), "slug: acme\n")
	b := mk(t, filepath.Join(tmp, "b"), "slug: acme\n")
	deep := filepath.Join(a, "agents", "x")
	os.MkdirAll(deep, 0o755)
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	bin := filepath.Join(b, "stormo", "bin", "stormo") // an engine built inside instance b
	cases := []struct {
		name string
		cwd  string
		env  map[string]string
		args []string
		exe  string
		want string
	}{
		{"flag wins", deep, map[string]string{"STORMO_INSTANCE": b}, []string{"start", "--instance", a}, "", a},
		{"flag=", deep, nil, []string{"--instance=" + b}, "", b},
		{"env next", deep, map[string]string{"STORMO_INSTANCE": b}, nil, "", b},
		{"walk up from cwd", deep, nil, nil, bin, a},
		{"then above the binary", tmp, nil, nil, bin, b},
		{"nothing", tmp, nil, nil, "", ""},
	}
	for _, c := range cases {
		if got := Find(c.cwd, env(c.env), c.exe, c.args); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDefaultsAndPins(t *testing.T) {
	tmp := t.TempDir()
	i, err := Load(mk(t, filepath.Join(tmp, "d"), "slug: acme\n"))
	if err != nil {
		t.Fatal(err)
	}
	if i.Name != "acme Stormo" || i.Org != "acme" || i.Author != "acme" || i.Aws.Bucket != Unset || i.Aws.Efs.FileSystemID != Unset {
		t.Errorf("%+v", i)
	}
	if (i.Names != Names{"acme-stormo", "acme/stormo", "acme-state", "acme-knowledge", "acme-shared-docs"}) {
		t.Errorf("names = %+v", i.Names)
	}
	p, err := Load(mk(t, filepath.Join(tmp, "p"), "slug: acme\nnames: {resource: acme-swarm, state_dir: acme-data}\ndeploy: {aws: {account: 123456789012}}\n"))
	if err != nil || p.Names.Resource != "acme-swarm" || p.Names.StateDir != "acme-data" || p.Names.Secret != "acme/stormo" || p.Aws.Account != "123456789012" {
		t.Errorf("%+v %v", p, err)
	}
	for _, bad := range []string{"name: X\n", "slug: Acme\n"} {
		if _, err := Load(mk(t, filepath.Join(tmp, "bad"), bad)); err == nil || !strings.Contains(err.Error(), "slug is required") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestCoreLearning(t *testing.T) {
	tmp := t.TempDir()
	off, err := Load(mk(t, filepath.Join(tmp, "off"), "slug: acme\n"))
	if err != nil || off.CoreLearning.At != "" || off.CoreLearning.StaggerMinutes != 2 || off.CoreLearning.QuietWaitMinutes != 30 {
		t.Fatalf("defaults: no schedule, stagger 2, quiet wait 30: %+v %v", off.CoreLearning, err)
	}
	on, err := Load(mk(t, filepath.Join(tmp, "on"), "slug: acme\ncore:\n  learning:\n    at: \"03:30\"\n    timezone: Europe/Lisbon\n    stagger_minutes: 0\n    agents: [atlas]\n"))
	if err != nil || on.CoreLearning.At != "03:30" || on.CoreLearning.Timezone != "Europe/Lisbon" || on.CoreLearning.StaggerMinutes != 0 || strings.Join(on.CoreLearning.Agents, ",") != "atlas" {
		t.Fatalf("%+v %v", on.CoreLearning, err)
	}
	// The review's first pass is on by default; auto_accept is its old switch.
	if off.CoreLearning.Review != ReviewAuto || !off.CoreLearning.AutoAccept || off.CoreLearning.ReviewConnection != DefaultChatGPT || off.CoreLearning.AutoAcceptMinSeen != 1 {
		t.Errorf("review defaults: %+v", off.CoreLearning)
	}
	auto, err := Load(mk(t, filepath.Join(tmp, "auto"), "slug: acme\ncore:\n  learning:\n    auto_accept_min_seen: 2\n    auto_restart: true\n"))
	if err != nil || !auto.CoreLearning.AutoAccept || auto.CoreLearning.AutoAcceptMinSeen != 2 || !auto.CoreLearning.AutoRestart {
		t.Errorf("auto review %+v %v", auto.CoreLearning, err)
	}
	for _, y := range []string{"review: manual", "auto_accept: false"} {
		m, err := Load(mk(t, filepath.Join(tmp, "manual"+fmt.Sprint(len(y))), "slug: acme\ncore:\n  learning:\n    "+y+"\n"))
		if err != nil || m.CoreLearning.Review != ReviewManual || m.CoreLearning.AutoAccept {
			t.Errorf("%s: %+v %v", y, m.CoreLearning, err)
		}
	}
	dir := mk(t, filepath.Join(tmp, "prompt"), "slug: acme\ncore:\n  learning:\n    review_prompt: review/rules.md\n    review_model: gpt-test\n")
	if err := os.MkdirAll(filepath.Join(dir, "review"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "review/rules.md"), []byte("Lessons about pricing need a person.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, err := Load(dir); err != nil || p.CoreLearning.ReviewPrompt != "review/rules.md" || p.CoreLearning.ReviewModel != "gpt-test" {
		t.Errorf("review prompt: %+v %v", p.CoreLearning, err)
	}
	for i, bad := range []string{"at: \"3:00\"", "at: \"24:00\"", "timezone: Mars/Olympus", "stagger_minutes: -1", "auto_accept_min_seen: 0", "auto_accept_min_confirmations: 0", "auto_accept_min_confirmations: 1001",
		"review: sometimes", "review: auto\n    auto_accept: true", "review: manual\n    auto_restart: true", "review_connection: nope",
		"review_prompt: ../outside.md", "review_prompt: /etc/rules.md"} {
		if _, err := Load(mk(t, filepath.Join(tmp, fmt.Sprint("bad", i)), "slug: acme\ncore:\n  learning:\n    "+bad+"\n")); err == nil || !strings.Contains(err.Error(), "core.learning") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// The example (also the `new instance --template example` scaffold) leaves it off: opt-in.
	ex, err := Load("../../examples/minimal")
	if err != nil || ex.CoreLearning.At != "" {
		t.Errorf("the example must not schedule the cycle: %+v %v", ex.CoreLearning, err)
	}
}

func TestIndependentConfirmationSetting(t *testing.T) {
	tmp := t.TempDir()
	inst, err := Load(mk(t, tmp, "slug: acme\ncore:\n  learning:\n    auto_accept_min_seen: 7\n    auto_accept_min_confirmations: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if inst.CoreLearning.AutoAcceptMinSeen != 7 || inst.CoreLearning.AutoAcceptMinConfirmations != 2 {
		t.Fatalf("settings conflated %+v", inst.CoreLearning)
	}
	legacy, err := Load(mk(t, filepath.Join(tmp, "legacy"), "slug: acme\ncore:\n  learning:\n    auto_accept_min_seen: 7\n"))
	if err != nil {
		t.Fatal(err)
	}
	if legacy.CoreLearning.AutoAcceptMinConfirmations != 1 {
		t.Fatal("legacy sightings reinterpreted as confirmations")
	}
}

// core.llm_concurrency is how many model calls the core's gateway runs at once for the whole
// fleet (0: unset, the gateway's 3), 1 to 64.
func TestCoreLLMConcurrency(t *testing.T) {
	tmp := t.TempDir()
	if i, err := Load(mk(t, filepath.Join(tmp, "unset"), "slug: acme\n")); err != nil || i.CoreLLMConcurrency != 0 {
		t.Fatalf("unset: %v %v", i, err)
	}
	if i, err := Load(mk(t, filepath.Join(tmp, "set"), "slug: acme\ncore:\n  llm_concurrency: 6\n")); err != nil || i.CoreLLMConcurrency != 6 {
		t.Errorf("set: %v %v", i, err)
	}
	for n, bad := range []string{"0", "-1", "65"} {
		if _, err := Load(mk(t, filepath.Join(tmp, fmt.Sprint("bad", n)), "slug: acme\ncore:\n  llm_concurrency: "+bad+"\n")); err == nil || !strings.Contains(err.Error(), "core.llm_concurrency") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestOfficeUnitHead(t *testing.T) {
	inst, err := load(t, "office:\n  units:\n    sales: {hue: \"#2dd4bf\", head: ana}\n")
	if err != nil {
		t.Fatal(err)
	}
	if inst.OfficeUnits["sales"].Head != "ana" {
		t.Errorf("head %+v", inst.OfficeUnits["sales"])
	}
}

func TestOfficeFloors(t *testing.T) {
	inst, err := load(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if inst.OfficeFloors == nil || len(inst.OfficeFloors) != 0 {
		t.Errorf("no floors set: %#v, want empty (one floor)", inst.OfficeFloors)
	}
	inst, err = load(t, "office:\n  floors:\n    - [sales, support]\n    - [research]\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(inst.OfficeFloors) != 2 || inst.OfficeFloors[0][1] != "support" || inst.OfficeFloors[1][0] != "research" {
		t.Errorf("floors = %#v", inst.OfficeFloors)
	}
	for yaml, want := range map[string]string{
		"office:\n  floors:\n    - [sales]\n    - [research, sales]\n": `unit "sales" is on floors 1 and 2`,
		"office:\n  floors:\n    - [sales]\n    - []\n":                `floor 2 has no units`,
	} {
		if _, err := load(t, yaml); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", yaml, err, want)
		}
	}
}

// /api/instance keeps an empty decor list (no accessories, `[]`) apart from none set (the mood's, absent).
func TestOfficeDecorEmptyIsKept(t *testing.T) {
	inst, err := load(t, "office:\n  units:\n    bare:\n      mood: social\n      decor: []\n    plain:\n      mood: social\n")
	if err != nil {
		t.Fatal(err)
	}
	for unit, want := range map[string]bool{"bare": true, "plain": false} {
		raw, err := json.Marshal(inst.OfficeUnits[unit])
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(raw), `"decor":[]`); got != want || (!want && strings.Contains(string(raw), "decor")) {
			t.Errorf("%s = %s, want decor [] %v", unit, raw, want)
		}
	}
}

func TestOfficeRoomStyle(t *testing.T) {
	inst, err := load(t, "office:\n  units:\n    sales:\n      mood: social\n      decor: [sofa, plants]\n      frames: [office/sales/team.jpg, art.PNG]\n")
	if err != nil {
		t.Fatal(err)
	}
	u := inst.OfficeUnits["sales"]
	if u.Mood != "social" || u.Decor == nil || len(*u.Decor) != 2 || len(u.Frames) != 2 {
		t.Errorf("sales = %+v", u)
	}
	if got, want := inst.FramePath("sales", 0), filepath.Join(inst.Root, "office", "sales", "team.jpg"); got != want {
		t.Errorf("frame 0 = %q, want %q", got, want)
	}
	if inst.FramePath("sales", 2) != "" || inst.FramePath("nobody", 0) != "" {
		t.Error("a picture that is not declared has a path")
	}
	for _, f := range []string{"../outside.jpg", "/etc/hosts.jpg", "notes.txt", "a/../../b.png"} {
		if _, err := load(t, "office:\n  units:\n    sales:\n      frames: [\""+f+"\"]\n"); err == nil || !strings.Contains(err.Error(), "inside the instance") {
			t.Errorf("%q: err = %v", f, err)
		}
	}
	if _, err := load(t, "office:\n  units:\n    sales:\n      frames: [a.png, b.png, c.png, d.png, e.png, f.png, g.png]\n"); err == nil || !strings.Contains(err.Error(), "at most 6") {
		t.Errorf("seven pictures: err = %v", err)
	}
}
