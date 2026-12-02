package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/luau"
)

// The manual's pages are generated (the machine as the probe found it, the runtime's settings,
// the Luau registry) and pinned here.
func TestManualGolden(t *testing.T) {
	for _, p := range fullGuide().Manual {
		golden := filepath.Join("testdata", "manual-"+p.Name+".golden")
		if *updateGolden {
			if err := os.WriteFile(golden, []byte(p.Body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if p.Body != string(want) {
			t.Errorf("manual/%s changed (go test -run TestManualGolden -update to accept):\n%s", p.Name, p.Body)
		}
	}
}

// manual/luau.md has what the guide no longer carries: the format, every event and function,
// the agent's own grants (all of them) and the two timeouts told apart.
func TestManualLuauPage(t *testing.T) {
	g := fullGuide()
	for i := 0; i < 300; i++ {
		g.Grants = append(g.Grants, "http:api-"+strings.Repeat("x", i%7)+".example.com")
	}
	got := luauPage(g)
	for _, b := range luau.Bindings() {
		name := b.Global
		if name == "" {
			name = "nt." + b.Name
		}
		if !strings.Contains(got, "`"+name) && !strings.Contains(got, "nt."+b.Name) {
			t.Errorf("manual/luau.md lacks %s", name)
		}
	}
	for _, e := range luau.EventNames {
		if !strings.Contains(got, "`"+e+"`") {
			t.Errorf("manual/luau.md lacks %s", e)
		}
	}
	for _, want := range []string{"--[[needletail", "skills/<skill>/tools/<name>.luau", "skills/<skill>/handlers/<name>.luau",
		"30 s (tools, handlers; luau_timeout)", "900 s (on_schedule, .luau job scripts; script_timeout)", g.Grants[len(g.Grants)-1],
		"`http_request{method, url, headers, body, timeout_ms}`"} {
		if !strings.Contains(got, want) {
			t.Errorf("manual/luau.md lacks %q", want)
		}
	}
	if strings.Contains(got, "## Luau tool functions") || !strings.Contains(got, "## Functions\n") {
		t.Error("the reference's heading is not the page's")
	}
	// without Luau there is no Luau page
	g.Luau = false
	for _, p := range manualPages(g) {
		if p.Name == manualLuau {
			t.Error("a Luau page without Luau")
		}
	}
}

// manual/environment.md says what the machine has, what it lacks and what to use instead, and
// what a marked conversation's commands may do, as this runtime runs them.
func TestManualEnvironmentPage(t *testing.T) {
	got := environmentPage(fullGuide())
	for _, want := range []string{"- Alpine Linux v3.22.\n", "BusyBox's: GNU-only options fail", "`grep --include`",
		"Nothing can be installed (no system packages, no pip).", "rg (use grep -rn)", "sqlite3 (use python3's sqlite3 module)",
		"zip (use python3 -m zipfile -c)", "node, npm", "Python 3.12.12, standard library only: no requests, PIL",
		"$TMPDIR (`/opt/data/.tmp`, in your home)", "`/shared/group` (everyone) and `/shared/sales` (your unit)",
		"In an unmarked conversation your commands cannot reach `work/` at all, not even a file written there with write_file",
		"every connection fails at once with \"Permission denied\" (Python: `[Errno 13] Permission denied`)",
		"write only in `work/<conversation>/`, where they start", "killed after 180 s (`timeout` sets up to 1 h)",
		"the first 20 KB and the last 30 KB", "It runs at most 2 h."} {
		if !strings.Contains(got, want) {
			t.Errorf("manual/environment.md lacks %q", want)
		}
	}
	// installed programs are not listed as missing, nor a missing one's alternative when that is missing too
	if strings.Contains(got, "curl (use") || strings.Contains(got, "pip3 (use") {
		t.Errorf("manual/environment.md:\n%s", got)
	}

	// the variants: Python with extra modules (bounded), Python unknown, no Python; no jail; no split
	g := fullGuide()
	g.Machine.PythonExtra = []string{"requests", "yaml"}
	if got := environmentPage(g); !strings.Contains(got, "with these modules beyond the standard library: requests, yaml.") {
		t.Errorf("extra modules:\n%s", got)
	}
	g.Machine.PythonExtra = make([]string, maxPythonExtra+5)
	for i := range g.Machine.PythonExtra {
		g.Machine.PythonExtra[i] = "m"
	}
	if got := environmentPage(g); !strings.Contains(got, " and 5 more.") {
		t.Error("many extra modules are not bounded")
	}
	g.Machine.PythonKnown = false
	if got := environmentPage(g); !strings.Contains(got, "was not found out: try the import first") {
		t.Error("unknown modules")
	}
	g.Machine.Python = ""
	if got := environmentPage(g); !strings.Contains(got, "python3 is there; its version and modules were not found out") {
		t.Errorf("python3 that did not answer:\n%s", got)
	}
	g.Machine.Missing = append(g.Machine.Missing, "python3")
	g.Machine.Have = slices.DeleteFunc(g.Machine.Have, func(n string) bool { return n == "python3" })
	if got := environmentPage(g); !strings.Contains(got, "There is no python3.") || strings.Contains(got, "(use python3") {
		t.Errorf("no python3:\n%s", got)
	}
	g = fullGuide()
	g.Jailed, g.Split, g.TmpDir = false, false, ""
	g.Machine.ReadOnlyRoot = false
	got = environmentPage(g)
	for _, absent := range []string{"offline", "cannot reach `work/`", "chmod", "own user", "Nothing can be installed"} {
		if strings.Contains(got, absent) {
			t.Errorf("without the jail or the split the page says %q", absent)
		}
	}
	if !strings.Contains(got, "Your commands wait for the owner's approval: no jail here can confine them.") {
		t.Errorf("without the jail:\n%s", got)
	}
}

// writeManual writes the pages (0640 in a 0750 directory), removes a page this boot does not
// write, leaves anything else in manual/ alone, and moves aside a file or a symlink that holds the
// name, never writing through it.
func TestWriteManual(t *testing.T) {
	home := t.TempDir()
	var logs []string
	logf := func(s string) { logs = append(logs, s) }
	g := fullGuide()
	written, err := writeManual(home, manualPages(g), logf)
	if err != nil || len(written) != 2 {
		t.Fatalf("written %v: %v", written, err)
	}
	if info, err := os.Stat(filepath.Join(home, "manual")); err != nil || !info.IsDir() || info.Mode().Perm() != 0o750 {
		t.Fatalf("manual/: %v %v", info, err)
	}
	for _, p := range written {
		body, err := os.ReadFile(filepath.Join(home, "manual", p.Name))
		info, _ := os.Stat(filepath.Join(home, "manual", p.Name))
		if err != nil || string(body) != p.Body || info.Mode().Perm() != 0o640 {
			t.Errorf("manual/%s: %v", p.Name, err)
		}
	}
	// Luau off: its page goes, the agent's own file stays
	if err := os.WriteFile(filepath.Join(home, "manual", "notes.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.Luau = false
	if written, err = writeManual(home, manualPages(g), logf); err != nil || len(written) != 1 {
		t.Fatalf("written %v: %v", written, err)
	}
	if _, err := os.Stat(filepath.Join(home, "manual", manualLuau)); !os.IsNotExist(err) {
		t.Errorf("luau.md stayed: %v", err)
	}
	if body, _ := os.ReadFile(filepath.Join(home, "manual", "notes.md")); string(body) != "mine" {
		t.Error("a file the runtime did not write was touched")
	}
	// a symlink holding the name (a command's, without the uid split) is moved aside, its target untouched
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, manualEnvironment), []byte("theirs"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(home, "manual")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(home, "manual")); err != nil {
		t.Fatal(err)
	}
	if _, err := writeManual(home, manualPages(g), logf); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(filepath.Join(elsewhere, manualEnvironment)); string(body) != "theirs" {
		t.Error("the manual was written through a symlink")
	}
	if info, err := os.Lstat(filepath.Join(home, "manual")); err != nil || !info.IsDir() {
		t.Errorf("manual/ after a symlink: %v %v", info, err)
	}
	moved, _ := filepath.Glob(filepath.Join(home, "manual.moved-*"))
	if len(moved) != 1 || len(logs) != 1 || !strings.Contains(logs[0], "manual was not a directory; moved aside") {
		t.Errorf("moved %v logs %v", moved, logs)
	}
}

// The probe reads os-release and the mounts, finds programs on PATH (never one in the home),
// tells BusyBox's tools by their link, and asks python3 for its version and extra modules.
func TestLookMachine(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	exe := func(dir, name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exe(dir, "busybox", "")
	for _, n := range []string{"grep", "sed"} {
		if err := os.Symlink(filepath.Join(dir, "busybox"), filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	exe(dir, "python3", "printf '3.12.12\\nrequests yaml\\n'\n")
	exe(dir, "jq", "")
	exe(home, "rg", "") // a program in the home is the agent's, not the machine's
	t.Setenv("PATH", dir+string(os.PathListSeparator)+home)
	osRelease := filepath.Join(t.TempDir(), "os-release")
	if err := os.WriteFile(osRelease, []byte("NAME=\"Alpine Linux\"\nPRETTY_NAME=\"Alpine Linux v3.22\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mounts := filepath.Join(t.TempDir(), "mounts")
	if err := os.WriteFile(mounts, []byte("overlay / overlay ro,relatime,lowerdir=/a 0 0\nproc /proc proc rw 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := lookMachine(home, osRelease, mounts)
	if m.System != "Alpine Linux v3.22" || !m.BusyBox || !m.ReadOnlyRoot || m.Python != "3.12.12" || !m.PythonKnown ||
		strings.Join(m.PythonExtra, " ") != "requests yaml" {
		t.Errorf("machine %+v", m)
	}
	if !m.has("grep") || !m.has("jq") || m.has("rg") || m.has("curl") || len(m.Have)+len(m.Missing) != len(manualPrograms) {
		t.Errorf("have %v missing %v", m.Have, m.Missing)
	}
	// a python3 with nothing beyond the standard library prints an empty second line: known, none
	exe(dir, "python3", "printf '3.12.16\\n\\n'\n")
	if m := lookMachine(home, osRelease, mounts); m.Python != "3.12.16" || !m.PythonKnown || len(m.PythonExtra) != 0 {
		t.Errorf("standard library only: %+v", m)
	}
	// a writable root, an unknown system, no BusyBox
	if err := os.WriteFile(mounts, []byte("/dev/sda1 / ext4 rw,relatime 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "grep")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "sed")); err != nil {
		t.Fatal(err)
	}
	if m := lookMachine(home, filepath.Join(dir, "none"), mounts); m.System != "" || m.BusyBox || m.ReadOnlyRoot {
		t.Errorf("machine %+v", m)
	}
}
