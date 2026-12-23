package cli

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/luau"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata goldens")

// testMachine is a machine as the image's probe finds it (Alpine, BusyBox, no pip), fixed so the
// goldens do not depend on the machine the tests run on.
func testMachine() machine {
	m := machine{System: "Alpine Linux v3.22", BusyBox: true, Python: "3.12.12", PythonKnown: true, ReadOnlyRoot: true}
	for _, p := range manualPrograms {
		switch p.name {
		case "bash", "python3", "git", "curl", "wget", "jq", "grep", "sed", "awk", "find", "unzip", "tar", "gzip", "diff", "base64", "sha256sum":
			m.Have = append(m.Have, p.name)
		default:
			m.Missing = append(m.Missing, p.name)
		}
	}
	return m
}

// fullGuide is an agent with everything on: the uid split and the jail, Luau, Slack, recall and
// the manual's pages.
func fullGuide() guide {
	g := guide{Home: "/opt/data", Shared: []string{"/shared/group", "/shared/sales"}, Split: true, Jailed: true, TmpDir: "/opt/data/.tmp", Luau: true,
		Grants: []string{"fs.read:home", "fs.write:home", "core:msg_*", "http:api.example.com", "message:slack"}, LuauTimeout: 30, ScriptTimeout: 900,
		Slack: true, Broadcast: false, Recall: true, CommandTimeout: 180, Machine: testMachine(), TaintedCommands: true, ScreenedWeb: true, ScreenedMinutes: 5,
		Agent: "atlas", Unit: "sales", Core: true, Clock: "America/Panama", StateRoot: "acme-state"}
	g.Manual = manualPages(g)
	return g
}

// The guide section is generated (the home's layout, the machine, the manual's pages, the
// messaging rules) and pinned here; it stays within MaxGuide, since it is in every turn. How to
// write Luau is in the manual, not in the guide.
func TestGuideGolden(t *testing.T) {
	full := fullGuide()
	got := full.render()
	golden := filepath.Join("testdata", "guide.golden")
	if *updateGolden {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the guide changed (go test -run TestGuideGolden -update to accept):\n%s", got)
	}
	if len(got) > MaxGuide {
		t.Errorf("the guide is %d bytes, over %d", len(got), MaxGuide)
	}
	// the manual's pages are named, each with what it covers; the functions are not in the guide
	for _, p := range full.Manual {
		if !strings.Contains(got, "`manual/"+p.Name+"`: "+p.About) {
			t.Errorf("the guide does not name manual/%s", p.Name)
		}
	}
	for _, absent := range []string{"http_request", "json_decode", "--[[needletail", "fs.read:home", "luau_timeout"} {
		if strings.Contains(got, absent) {
			t.Errorf("the guide carries %q, which is the manual's", absent)
		}
	}
	for _, e := range luau.EventNames {
		if !strings.Contains(got, e) {
			t.Errorf("the guide does not say a handler answers %s", e)
		}
	}
	// what an agent gets wrong by reflex is in every turn: the system and its tools, installing,
	// the programs that are not there
	for _, want := range []string{"The terminal runs on Alpine Linux v3.22 with BusyBox's core tools (GNU-only options fail).",
		"System packages cannot be installed, and no pip was found.", "Not found: rg, pip3, node, sqlite3, ffmpeg, file.",
		"python3: no module beyond the standard library was found (no requests, PIL, numpy).",
		"reading, messages to other agents, table rows, acks, locks and notes go ahead; ",
		"Only `skills/`, `scripts/`, `acme-state/`, your memory, jobs and conversations are kept across restarts",
		"emptied at every start", "Others may be changing one: take a lock first (`manual/swarm.md`).",
		"`manual/environment.md` lists what is there and what to use instead."} {
		if !strings.Contains(got, want) {
			t.Errorf("the guide lacks %q", want)
		}
	}
	// with Telegram beside Slack (or alone) the messaging rules name its targets and still fit
	full.Telegram = true
	if both := full.render(); len(both) > MaxGuide || !strings.Contains(both, "`telegram:<chat id>`") || !strings.HasSuffix(both, got[strings.Index(got, "Files sent to you"):]) {
		t.Errorf("with Telegram: %d bytes:\n%s", len(both), both)
	}
	if only := (guide{Home: "/opt/data", Telegram: true}).render(); !strings.Contains(only, "`telegram` (the home chat)") || strings.Contains(only, "broadcast") {
		t.Errorf("Telegram only:\n%s", only)
	}
	// what this runtime does not run is not described
	min := guide{Home: "/opt/data"}.render()
	for _, absent := range []string{"Luau", "send_message", "own user", "confined", "TMPDIR", "manual/", "offline", "Not found:", "go ahead"} {
		if strings.Contains(min, absent) {
			t.Errorf("a guide without Luau, Slack, the uid split or a manual mentions %q:\n%s", absent, min)
		}
	}
	t.Logf("guide: %d bytes in full, %d without Luau and Slack", len(got), len(min))
	// memory: the two tiers and their tools, always; recall only when it runs
	for _, want := range []string{"## Memory\n", "memory_manage save", "memory_search", "RECORDS.md", "<memory-context>"} {
		if !strings.Contains(got, want) {
			t.Errorf("the guide lacks %q", want)
		}
	}
	if !strings.Contains(min, "your commands are refused") {
		t.Errorf("a guide whose marked runs cannot run commands:\n%s", min)
	}
	if !strings.Contains(min, "memory_search") || strings.Contains(min, "<memory-context>") {
		t.Errorf("a guide without recall:\n%s", min)
	}
	for _, want := range []string{"confined to your home and the shared directories", "/tmp and other units' directories", "$TMPDIR (`/opt/data/.tmp`, in your home, emptied at every start)"} {
		if !strings.Contains(got, want) {
			t.Errorf("the jailed guide lacks %q", want)
		}
	}
	// a tainted conversation's writes go to its work directory and the rest waits for approval;
	// the guide says so, with or without Luau and Slack; jailed, that its commands run offline,
	// and split, that an unmarked conversation's file tools never write in work/ and its commands
	// reach it only when it is screened
	for _, g := range []string{got, min} {
		if !strings.Contains(g, "## Untrusted input") || !strings.Contains(g, "work/<conversation>/") || !strings.Contains(g, "pending approval") {
			t.Errorf("the guide does not say what a tainted conversation may do:\n%s", g)
		}
	}
	for _, want := range []string{"web pages you read mark a conversation", "your commands run offline (a connection fails with \"Permission denied\")",
		"An unmarked one's file tools never write in `work/`, and its commands reach it only when it is screened (they start there then); keep drafts in $TMPDIR or your home.",
		"other actions need the owner's approval or are refused"} {
		if !strings.Contains(got, want) {
			t.Errorf("the guide lacks %q", want)
		}
	}
	// without the entry screen nothing is screened: a trusted conversation's commands never reach work/
	plain := fullGuide()
	plain.ScreenedWeb = false
	if g := plain.render(); !strings.Contains(g, "An unmarked one's file tools never write in `work/`, nor can its commands reach it; keep drafts in $TMPDIR or your home.") || strings.Contains(g, "when it is screened") {
		t.Errorf("the guide without the entry screen:\n%s", g)
	}
	// approvals.screened: plain: a page the screen passes changes nothing, and nothing is ever screened
	plain.PlainWeb = true
	if g := plain.render(); !strings.Contains(g, "but a page the owner's screen passes does not: keep working") || strings.Contains(g, "when it is screened") || len(g) > MaxGuide {
		t.Errorf("the guide with approvals.screened: plain:\n%s", g)
	}
	// reusable tools and job scripts belong in skills as Luau (tested with luau_test); the terminal
	// is for one-off inspection; the manual has how
	if !strings.Contains(got, "Write reusable tools and job scripts as Luau tools in skills") || !strings.Contains(got, "terminal for one-off inspection") ||
		!strings.Contains(got, "Read `manual/luau.md` before you write or change one") {
		t.Error("the guide does not steer reusable work to Luau tools and the manual")
	}
	// approvals.marked: internal says what a marked run still sends without a person
	internal := fullGuide()
	internal.MarkedInternal = true
	if g := internal.render(); !strings.Contains(g, "messages to your home channel or a person allowed to talk to you, scheduled reports to their own targets and your capability jobs still go out; other actions") || len(g) > MaxGuide {
		t.Errorf("marked: internal:\n%s", g)
	}
	if strings.Contains(got, "still go out") {
		t.Error("strict says what internal allows")
	}
	// without the manual's Luau page, luau_reference stands in
	noPage := fullGuide()
	noPage.Manual = nil
	if g := noPage.render(); !strings.Contains(g, "luau_reference has the format, the events and every function.") || strings.Contains(g, "manual/") {
		t.Errorf("a guide without the manual:\n%s", g)
	}
}

// boot writes the manual and puts the guide in the system prompt, after the skills and before
// the current time, naming the pages it wrote; luau_reference is registered for the reference.
func TestGuideInSystemPrompt(t *testing.T) {
	h := home(t, "http://127.0.0.1:1/v1", "http://127.0.0.1:1/v1")
	setenv(t, h)
	rt, err := boot(h, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	p := rt.agent.SystemPrompt()
	i, j, k := strings.Index(p, "## Your home\n"), strings.Index(p, "## Luau tools and handlers\n"), strings.Index(p, "## Now\n")
	if i < 0 || j < i || k < j || strings.Contains(p, "## Messages\n") {
		t.Errorf("system prompt:\n%s", p)
	}
	for _, name := range []string{manualEnvironment, manualSwarm, manualLuau} {
		if !strings.Contains(p, "`manual/"+name+"`") {
			t.Errorf("the system prompt does not name manual/%s", name)
		}
		info, err := os.Stat(filepath.Join(h, "manual", name))
		if err != nil || info.Mode().Perm() != 0o640 {
			t.Errorf("manual/%s: %v %v", name, info, err)
		}
	}
	if _, ok := rt.agent.Tools.Get("luau_reference"); !ok {
		t.Error("no luau_reference tool")
	}
}

// The guide's variable parts are budgeted: very long paths are clipped and the missing programs
// it names bounded, so the guide never outgrows MaxGuide.
func TestGuideBudgetsItsVariableParts(t *testing.T) {
	g := fullGuide()
	g.Telegram, g.Voice, g.VoiceSeconds = true, true, 60
	g.Machine.Missing = append(g.Machine.Missing, g.Machine.Have...)
	g.Machine.Have = []string{"sh"}
	g.Home = "/" + strings.Repeat("h", 9000)
	g.Shared = []string{"/" + strings.Repeat("g", 9000), "/" + strings.Repeat("u", 9000)}
	g.TmpDir = g.Home + "/.tmp"
	got := g.render()
	if len(got) > MaxGuide {
		t.Fatalf("the guide is %d bytes with long paths, over %d", len(got), MaxGuide)
	}
	line := got[strings.Index(got, "Not found: "):]
	line = line[:strings.Index(line, ".")]
	if n := strings.Count(line, ",") + 1; n != maxGuideMissing {
		t.Errorf("the guide names %d missing programs: %s", n, line)
	}
}
