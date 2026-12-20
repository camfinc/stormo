package luau

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/mcp"
	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

func execCtx(t *testing.T, rt *Runtime, ctx context.Context, caps []string, src string) *Result {
	t.Helper()
	res, _, err := rt.Exec(ctx, Exec{Name: "t", Session: "s1", Source: []byte(src), Header: &Header{Format: 1, Caps: caps}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func failsCtx(t *testing.T, rt *Runtime, ctx context.Context, caps []string, src, code string) {
	t.Helper()
	res := execCtx(t, rt, ctx, caps, src)
	if res.Err == nil || !strings.Contains(res.Err.Msg, code+":") {
		t.Fatalf("%s: got %v (value %s), want %s", src, res.Err, res.Value, code)
	}
}

func screenedCtx(t *testing.T) context.Context {
	t.Helper()
	ctx := messaging.WithQuarantine(context.Background(), func(string) error { return nil })
	if err := messaging.MarkScreened(ctx, "read a page"); err != nil {
		t.Fatal(err)
	}
	return ctx
}

func marked() context.Context {
	return messaging.WithUntrusted(context.Background(), "unverified author")
}

// allBytes is every byte value, many times: what text handling would break.
func allBytes(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return string(b)
}

func noStage(t *testing.T, dir string) {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), stagePrefix) {
			t.Errorf("a half-written file is left: %s", e.Name())
		}
	}
}

// Bytes go from a file into a script and back unchanged.
func TestFSBytes(t *testing.T) {
	rt, _ := newRuntime(t)
	raw := allBytes(70001)
	write(t, filepath.Join(rt.Home, "a.bin"), raw)
	res, _ := exec(t, rt, homeRW, `
		local b = base64_decode(read_file("a.bin", {encoding = "base64"}))
		write_file("b.bin", base64_encode(b), {encoding = "base64"})
		local odd = {} for i = 0, 5 do odd[i + 1] = base64_decode(base64_encode(string.sub(b, 1, i))) == string.sub(b, 1, i) end
		return {#b, string.byte(b, 2), odd, pcall(base64_decode, "a"), pcall(base64_decode, "a=aa"), (pcall(base64_decode, "a*==")), base64_encode("ab")}`)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if !strings.HasPrefix(string(res.Value), `[70001,7,[true,true,true,true,true,true],false`) || !strings.HasSuffix(string(res.Value), `false,"YWI="]`) {
		t.Errorf("value %s", res.Value)
	}
	if b, _ := os.ReadFile(filepath.Join(rt.Home, "b.bin")); string(b) != raw {
		t.Errorf("the bytes changed (%d)", len(b))
	}
	fails(t, rt, homeRW, `return read_file("a.bin")`, "not_text")
	fails(t, rt, homeRW, `return read_file("a.bin", {encoding = "hex"})`, "bad_args")
	fails(t, rt, homeRW, `return read_file("a.bin", {offset = -1})`, "bad_args")
	fails(t, rt, homeRW, `write_file("c.bin", "not base64!", {encoding = "base64"})`, "bad_args")
}

// A text range never cuts a character, and ranges join to the whole file.
func TestFSRange(t *testing.T) {
	rt, _ := newRuntime(t)
	text := strings.Repeat("añ€😀", 3000)
	write(t, filepath.Join(rt.Home, "t.txt"), text)
	res, _ := exec(t, rt, homeRW, `
		local at, parts, n = 0, {}, 0
		while true do
			local s = read_file("t.txt", {offset = at, limit = 101})
			if s == "" then break end
			at += #s n += 1 parts[n] = s
		end
		return {table.concat(parts) == read_file("t.txt"), n > 200, read_file("t.txt", {offset = 1000000})}`)
	wantValue(t, res, `[true,true,""]`)
	f, err := os.Create(filepath.Join(rt.Home, "big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxText + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	fails(t, rt, homeRW, `return read_file("big")`, "too_large")
}

func TestFSCopyMoveHash(t *testing.T) {
	rt, _ := newRuntime(t)
	big := allBytes(12 << 20) // over what a script reads at once
	write(t, filepath.Join(rt.Home, "in", "a.bin"), big)
	sum := sha256.Sum256([]byte(big))
	res, _ := exec(t, rt, homeRW, `
		copy_file("in/a.bin", "out/deep/c.bin")
		make_dir("out/new/dir")
		local h = hash_file("out/deep/c.bin")
		return {h.sha256, h.size, stat_file("out/new/dir").type, stat_file("in/a.bin").size}`)
	wantValue(t, res, fmt.Sprintf(`[%q,%d,"dir",%d]`, hex.EncodeToString(sum[:]), len(big), len(big)))
	fails(t, rt, homeRW, `remove_file("out")`, "not_file")

	write(t, filepath.Join(rt.Home, "memories", "RECORDS.md"), "private")
	write(t, filepath.Join(rt.Home, "skills", "x", "SKILL.md"), "skill")
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret"), "outside")
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(rt.Home, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rt.Home, "dlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(rt.Home, "memories", "RECORDS.md"), filepath.Join(rt.Home, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{
		{`copy_file("in/a.bin", "skills/x/SKILL.md")`, "protected"}, {`copy_file("in/a.bin", "json.cpython-312-x86_64-linux-gnu.so")`, "protected"}, {`copy_file("in/a.bin", "json/__init__.abi3.so")`, "protected"},
		{`copy_file("in/a.bin", ".bashrc")`, "protected"}, {`copy_file("in/a.bin", "work/s1/x")`, "refused"}, {`make_dir(".config/x")`, "protected"},
		{`copy_file("in/a.bin", "json.so")`, "protected"}, {`copy_file("link", "y")`, "symlink"}, {`copy_file("in/a.bin", "link")`, "symlink"},
		{`copy_file("in/a.bin", "dlink/y")`, "symlink"}, {`hash_file("dlink/secret")`, "symlink"}, {`copy_file("memories/RECORDS.md", "y")`, "refused"},
		{`copy_file("alias", "y")`, "refused"}, {`hash_file("alias")`, "refused"}, {`copy_file("in/a.bin", "../y")`, "outside"},
		{`copy_file("in/a.bin", "out")`, "not_file"}, {`copy_file("in", "y")`, "not_file"}, {`copy_file(".needletail-tmp/up", "y")`, "refused"},
		{`copy_file("sessions/a.jsonl", "y")`, "refused"}, {`copy_file("nope", "y")`, "not_found"},
		{`copy_file("in/a.bin", "/shared/group/y")`, "denied"},
	} {
		fails(t, rt, homeRW, c[0], c[1])
	}
	// the caps bound both sides
	fails(t, rt, []string{"fs.write:home"}, `copy_file("in/a.bin", "y")`, "denied")
	fails(t, rt, []string{"fs.read:home", "fs.write:home/out/**"}, `copy_file("in/a.bin", "y")`, "denied")
	if b, _ := os.ReadFile(filepath.Join(outside, "secret")); string(b) != "outside" {
		t.Error("written through a link")
	}
	// a write gives the name a new file, so another name of the old one (here the archive's) keeps it;
	// an append through such a name is refused
	if res, _ := exec(t, rt, homeRW, `write_file("alias", "replaced")`); res.Err != nil {
		t.Fatal(res.Err)
	}
	if err := os.Link(filepath.Join(rt.Home, "memories", "RECORDS.md"), filepath.Join(rt.Home, "alias2")); err != nil {
		t.Fatal(err)
	}
	fails(t, rt, homeRW, `append_file("alias2", "more")`, "refused")
	if b, _ := os.ReadFile(filepath.Join(rt.Home, "memories", "RECORDS.md")); string(b) != "private" {
		t.Errorf("the archive changed: %q", b)
	}
	write(t, filepath.Join(rt.Home, ".needletail-tmp", "up"), "someone's upload")
	fails(t, rt, homeRW, `return read_file(".needletail-tmp/up")`, "refused")
	fails(t, rt, homeRW, `return list_files(".needletail-tmp")`, "refused")
	noStage(t, rt.Home)
}

// A secret the text read would mask is never handed out in base64 or cut across ranges.
func TestFSBytesKeepSecrets(t *testing.T) {
	rt, _ := newRuntime(t)
	write(t, filepath.Join(rt.Home, "env.txt"), strings.Repeat("a", 6000)+secret+strings.Repeat("b", 6000))
	res, _ := exec(t, rt, homeRW, `return read_file("env.txt")`)
	if res.Err != nil || strings.Contains(string(res.Value), secret) {
		t.Fatalf("the text read: %v %s", res.Err, res.Value)
	}
	fails(t, rt, homeRW, `return read_file("env.txt", {encoding = "base64"})`, "refused")
	fails(t, rt, homeRW, fmt.Sprintf(`return read_file("env.txt", {offset = 6000 + %d, limit = 100})`, len(secret)/2), "refused")
	fails(t, rt, homeRW, `return read_file("env.txt", {offset = 5990, limit = 12})`, "refused")
	res, _ = exec(t, rt, homeRW, `return read_file("env.txt", {offset = 0, limit = 10})`)
	wantValue(t, res, `"aaaaaaaaaa"`)
	// the bytes looked at again are what is there now, a grown or shrunk file too
	caps0, _ := NewCaps(homeRW, rt.Grants)
	f, err := os.Open(filepath.Join(rt.Home, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, r := range [][2]int64{{50000, 100}, {0, 1 << 20}, {3000, 1}} {
		if _, err := rt.NewCall("t", "s1", caps0, false).holdsSecret(f, r[0], make([]byte, r[1]), true); err != nil {
			t.Errorf("%v: %v", r, err)
		}
	}
	// the bytes handed out are the ones looked at
	if held, _ := rt.NewCall("t", "s1", caps0, false).holdsSecret(f, 50000, []byte("x"+secret+"x"), true); !held {
		t.Error("a secret in the returned bytes was not seen")
	}
	fails(t, rt, homeRW, `write_file("reports/luau-0123456789abcdef/x.md", "x")`, "refused")
	write(t, filepath.Join(rt.Home, "e.txt"), "😀x")
	fails(t, rt, homeRW, `return read_file("e.txt", {limit = 1})`, "bad_args")
	caps, _ := NewCaps(homeRW, rt.Grants)
	big, _ := json.Marshal(map[string]string{"path": "big", "content": strings.Repeat("x", maxChunk+1)})
	if out := rt.NewCall("t", "s1", caps, false).Call(context.Background(), "fs.write", big); !strings.Contains(string(out), "too_large") {
		t.Errorf("a write over one call's bound: %.200s", out)
	}
}

// The shared space takes a large or binary file only under a name nothing has, and the core hears of it.
func TestSharedPublish(t *testing.T) {
	rt, core := newRuntime(t)
	rt.Grants = append(rt.Grants, "fs.read:shared", "fs.write:shared")
	caps := []string{"fs.read:home", "fs.write:home", "fs.read:shared", "fs.write:shared"}
	core.reply = func(name string, _ map[string]any) (*mcp.Result, error) {
		return &mcp.Result{Text: `{"exists":false,"locks":[],"warnings":[]}`}, nil
	}
	clip := allBytes(3 << 20)
	write(t, filepath.Join(rt.Home, "clip.mp4"), clip)
	res, call := exec(t, rt, caps, `copy_file("clip.mp4", "/shared/group/in/clip.mp4") write_file("/shared/group/dot.bin", base64_encode("\0\255"), {encoding = "base64"})
		write_file("/shared/group/nul.bin", base64_encode("a\0b"), {encoding = "base64"})`)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if b, _ := os.ReadFile(filepath.Join(rt.SharedDir, "group", "in", "clip.mp4")); string(b) != clip {
		t.Error("the shared copy differs")
	}
	if got := strings.Join(core.got(), "\n"); !strings.Contains(got, `fs_note {"action":"created","path":"/shared/group/in/clip.mp4"}`) {
		t.Errorf("the core was told %s", got)
	}
	if strings.Contains(strings.Join(core.got(), "\n"), "fs_write") {
		t.Errorf("bytes went through fs_write: %s", core.got())
	}
	fails(t, rt, caps, `write_file("/shared/group/dot.bin", base64_encode("x"), {encoding = "base64"})`, "exists")
	if len(call.Touched()) != 3 {
		t.Errorf("touched %v", call.Touched())
	}
	write(t, filepath.Join(rt.SharedDir, "group", "theirs.mp4"), "theirs")
	fails(t, rt, caps, `copy_file("clip.mp4", "/shared/group/theirs.mp4")`, "exists")
	fails(t, rt, caps, `copy_file("clip.mp4", "/shared/other/x.mp4")`, "outside")
	// a name taken while the bytes were written is not replaced either
	p := place{root: filepath.Join(rt.SharedDir, "group"), rel: "race.bin", shared: true, agent: "/shared/group/race.bin"}
	if err := p.staged(true, func(w io.Writer) error {
		write(t, filepath.Join(rt.SharedDir, "group", "race.bin"), "first")
		_, err := w.Write([]byte("second"))
		return err
	}); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("a race replaced the file: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(rt.SharedDir, "group", "race.bin")); string(b) != "first" {
		t.Errorf("race.bin is %q", b)
	}
	core.reply = func(name string, _ map[string]any) (*mcp.Result, error) {
		return &mcp.Result{Text: `{"exists":false,"locks":[{"owner":"atlas","kind":"hard","expires":"later"}]}`}, nil
	}
	fails(t, rt, caps, `copy_file("clip.mp4", "/shared/group/locked.mp4")`, "locked")
	// its own lock is no other writer's
	rt.Agent = "me"
	core.reply = func(string, map[string]any) (*mcp.Result, error) {
		return &mcp.Result{Text: `{"exists":false,"locks":[{"owner":"me","kind":"hard","expires":"later"}]}`}, nil
	}
	if res, _ := exec(t, rt, caps, `copy_file("clip.mp4", "/shared/group/mine.mp4")`); res.Err != nil {
		t.Errorf("its own lock refused it: %v", res.Err)
	}
	for _, reply := range []string{`{"exists":false}`, `not json`, `{"locks":[]}`} {
		core.reply = func(string, map[string]any) (*mcp.Result, error) { return &mcp.Result{Text: reply}, nil }
		fails(t, rt, caps, `copy_file("clip.mp4", "/shared/group/odd.mp4")`, "core")
	}
	if _, err := os.Stat(filepath.Join(rt.SharedDir, "group", "locked.mp4")); !os.IsNotExist(err) {
		t.Error("written under another agent's lock")
	}
	noStage(t, filepath.Join(rt.SharedDir, "group"))
	// a marked run's files do not reach the shared space by this road
	n := len(core.got())
	failsCtx(t, rt, marked(), caps, `copy_file("work/s1/x", "/shared/group/m.mp4")`, "")
	failsCtx(t, rt, marked(), caps, `local d = scratch_dir() write_file(d .. "/x", "x") copy_file(d .. "/x", "/shared/group/m.mp4")`, "refused")
	if len(core.got()) != n {
		t.Error("the core was asked for a marked run's copy")
	}
}

// scratch_dir works in every run, with no grant, and opens nothing beside the run's own directory.
func TestScratch(t *testing.T) {
	rt, _ := newRuntime(t)
	rt.Conversation = func(string) string { return "conv-a" }
	src := `local d = scratch_dir() write_file(d .. "/sub/x.txt", "x") append_file(d .. "/sub/x.txt", "y")
		copy_file(d .. "/sub/x.txt", d .. "/w") return {d, read_file(d .. "/w"), #list_files(d)}`
	for _, tc := range []struct {
		name, parent string
		ctx          context.Context
	}{
		{"plain", ".tmp/", context.Background()}, {"marked", "work/conv-a/", marked()},
		{"screened", "work/conv-a/", screenedCtx(t)},
	} {
		res := execCtx(t, rt, tc.ctx, nil, src)
		if res.Err != nil || !strings.HasPrefix(string(res.Value), `["`+tc.parent+scratchPrefix) || !strings.HasSuffix(string(res.Value), `,"xy",2]`) {
			t.Errorf("%s: %v %s", tc.name, res.Err, res.Value)
		}
		for _, bad := range []string{`write_file(scratch_dir() .. "/../x", "x")`, `write_file(scratch_dir() .. "x", "x")`, `return read_file(scratch_dir() .. "/../../a")`,
			`write_file(".tmp/x", "x")`, `write_file("a.txt", "x")`, `write_file(scratch_dir() .. "/.git/config", "x")`, `write_file(scratch_dir() .. "/r/.git/hooks/post-checkout", "x")`} {
			if res := execCtx(t, rt, tc.ctx, nil, bad); res.Err == nil {
				t.Errorf("%s: %s went through", tc.name, bad)
			}
		}
	}
	// a marked run writes in its own conversation's directory alone, with its tool's cap
	failsCtx(t, rt, marked(), nil, `write_file("work/conv-a/a.txt", "x")`, "denied")
	if res := execCtx(t, rt, marked(), homeRW, `write_file("work/conv-a/a.txt", "x") return read_file("work/conv-a/a.txt")`); res.Err != nil {
		t.Error(res.Err)
	}
	for _, p := range []string{"work/conv-b/a.txt", "a.txt", "reports/a.txt", "skills/x/SKILL.md", "scripts/a.sh", ".tmp/a", "work/a.txt", "work/conv-a/../../a.txt",
		"Work/conv-a/a.txt", "WORK/conv-a/a.txt", "work/Conv-A/a.txt", "work/conv-a"} {
		failsCtx(t, rt, marked(), homeRW, fmt.Sprintf(`write_file(%q, "x")`, p), "refused")
		failsCtx(t, rt, marked(), homeRW, fmt.Sprintf(`local d = scratch_dir() write_file(d .. "/x", "x") copy_file(d .. "/x", %q)`, p), "refused")
	}
	// a conversation that read screened web content before, as the jail knows it, gets its scratch in work/ too
	rt.Screened = func(context.Context, string) string { return "screened earlier" }
	if res := execCtx(t, rt, context.Background(), nil, `return scratch_dir()`); !strings.HasPrefix(string(res.Value), `"work/conv-a/luau-`) {
		t.Errorf("a screened conversation's scratch: %s", res.Value)
	}
	rt.Screened = nil
	// a directory put in a scratch directory's place is not it
	swap := rt.NewCall("t", "s1", Caps{}, false)
	var made struct{ V string }
	_ = json.Unmarshal(swap.Call(context.Background(), "fs.scratch", []byte(`{}`)), &made)
	real := filepath.Join(rt.Home, filepath.FromSlash(made.V))
	if err := os.Rename(real, real+".gone"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(real, 0o777); err != nil {
		t.Fatal(err)
	}
	if out := swap.Call(context.Background(), "fs.write", []byte(`{"path":"`+made.V+`/a","content":"x"}`)); strings.Contains(string(out), `"ok":true`) {
		t.Errorf("a swapped-in directory was taken for the scratch: %s", out)
	}
	// a link a command leaves in the scratch directory leads nowhere
	res := execCtx(t, rt, marked(), homeRW, `return scratch_dir()`)
	dir := filepath.Join(rt.Home, strings.Trim(string(res.Value), `"`))
	if err := os.Symlink(rt.Home, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	failsCtx(t, rt, marked(), homeRW, fmt.Sprintf(`write_file(%s .. "/out/a.txt", "x")`, res.Value), "symlink")
	// over a day old: gone with the next, and only the runtime's own luau-<16 hex>
	other := filepath.Join(rt.Home, "work", "conv-a", "luau-0123456789abcdef")
	write(t, filepath.Join(other, "keep.md"), "a file tool's")
	if err := os.Chtimes(other, time.Now().Add(-48*time.Hour), time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(rt.Home, "work", "conv-a", "luau-reports")
	write(t, filepath.Join(mine, "keep.md"), "agent's")
	if err := os.Chtimes(mine, time.Now().Add(-48*time.Hour), time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	execCtx(t, rt, marked(), nil, `scratch_dir()`)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("an old scratch directory stays")
	}
	if _, err := os.Stat(filepath.Join(other, "keep.md")); err != nil {
		t.Error("the sweep removed a directory scratch_dir did not make")
	}
	if _, err := os.Stat(filepath.Join(mine, "keep.md")); err != nil {
		t.Error("the sweep removed an agent's own directory")
	}
	if _, err := os.Stat(rt.Home); err != nil {
		t.Fatal("the link was followed")
	}
}

func TestHTTPSave(t *testing.T) {
	rt, _ := newRuntime(t)
	clip := allBytes(9 << 20) // over what a script takes as a body
	calls := 0
	_, base := tlsServer(t, rt, func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/hop":
			w.Header().Add("Set-Cookie", "a=1; Expires=Wed, 21 Oct 2026 07:28:00 GMT")
			w.Header().Add("Set-Cookie", "b=2")
			http.Redirect(w, r, "/clip.mp4", http.StatusFound)
		case "/clip.mp4":
			if r.Header.Get("Authorization") != "" {
				t.Error("a credential went out with a saved request")
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Add("Set-Cookie", "a=1; Expires=Wed, 21 Oct 2026 07:28:00 GMT")
			w.Header().Add("Set-Cookie", "b=2")
			fmt.Fprint(w, clip)
		case "/cut":
			w.Header().Set("Content-Length", "1000")
			fmt.Fprint(w, "short")
		case "/huge":
			w.Header().Set("Content-Length", fmt.Sprint(int64(maxSave)+1))
			w.WriteHeader(200)
		default:
			http.Error(w, "no such clip", 404)
		}
	})
	rt.Grants = append(rt.Grants, "http:127.0.0.1")
	caps := []string{"http:127.0.0.1", "fs.read:home", "fs.write:home"}
	sum := sha256.Sum256([]byte(clip))
	for name, ctx := range map[string]context.Context{"plain": context.Background(), "marked": marked(),
		"screened": screenedCtx(t)} {
		res := execCtx(t, rt, ctx, []string{"http:127.0.0.1"}, fmt.Sprintf(`local r = http_request{url = %q, save = scratch_dir() .. "/c.mp4"}
			return {r.status, r.size, r.sha256, r.type, r.url, #r.set_cookies, r.body == nil, stat_file == nil, hash_file(r.path).size}`, base+"/hop"))
		if res.Err != nil {
			t.Fatalf("%s: %v", name, res.Err)
		}
		wantValue(t, res, fmt.Sprintf(`[200,%d,%q,"video/mp4",%q,2,true,false,%d]`, len(clip), hex.EncodeToString(sum[:]), base+"/clip.mp4", len(clip)))
	}
	// what is not whole, or not a 2xx, leaves nothing and replaces nothing
	write(t, filepath.Join(rt.Home, "keep.mp4"), "old")
	res, _ := exec(t, rt, caps, fmt.Sprintf(`local r = http_request{url = %q, save = "keep.mp4"} return {r.status, r.path == nil, r.body}`, base+"/none"))
	wantValue(t, res, `[404,true,"no such clip\n"]`)
	fails(t, rt, caps, fmt.Sprintf(`http_request{url = %q, save = "keep.mp4"}`, base+"/cut"), "http")
	fails(t, rt, caps, fmt.Sprintf(`http_request{url = %q, save = "keep.mp4"}`, base+"/huge"), "too_large")
	if b, _ := os.ReadFile(filepath.Join(rt.Home, "keep.mp4")); string(b) != "old" {
		t.Errorf("keep.mp4 is %d bytes", len(b))
	}
	noStage(t, rt.Home)
	n := calls
	for _, c := range [][2]string{
		{`http_request{method = "POST", url = U, save = "x"}`, "bad_args"}, {`http_request{url = U, body = "x", save = "x"}`, "bad_args"},
		{`http_request{url = U, save = "skills/x"}`, "protected"}, {`http_request{url = U, save = ".bashrc"}`, "protected"},
		{`http_request{url = U, save = "../x"}`, "outside"}, {`http_request{url = U, save = "/shared/group/x"}`, "denied"},
	} {
		fails(t, rt, caps, fmt.Sprintf("local U = %q %s", base+"/clip.mp4", c[0]), c[1])
	}
	// a host with a credential of the agent's is not saved from, whatever the run
	rt.HTTPSecrets = []wire.HTTPSecret{{Host: "127.0.0.1", Env: "API_TOKEN", Header: "Authorization"}}
	for _, ctx := range []context.Context{context.Background(), marked()} {
		failsCtx(t, rt, ctx, caps, fmt.Sprintf(`http_request{url = %q, save = scratch_dir() .. "/x"}`, base+"/clip.mp4"), "refused")
	}
	if calls != n {
		t.Error("a refused request went out")
	}
	_ = base64.StdEncoding
}
