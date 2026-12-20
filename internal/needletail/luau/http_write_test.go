package luau

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/wire"
)

// A key with write_paths reads its whole host and changes only what is under them, however the path
// is spelled.
func TestHTTPWritePaths(t *testing.T) {
	rt, _ := newRuntime(t)
	var mu sync.Mutex
	var seen []string
	_, base := tlsServer(t, rt, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/api/items/hop" {
			http.Redirect(w, r, "/api/orders/1", http.StatusTemporaryRedirect)
			return
		}
		fmt.Fprint(w, "ok")
	})
	rt.Grants = append(rt.Grants, "http:127.0.0.1")
	rt.HTTPSecrets = []wire.HTTPSecret{{Host: "127.0.0.1", Env: "API_TOKEN", Header: "Authorization", WritePaths: []string{"/api/items"}}}
	caps := []string{"http:127.0.0.1"}
	for _, ok := range [][2]string{{"GET", "/api/orders"}, {"HEAD", "/x"}, {"POST", "/api/items"}, {"PATCH", "/api/items/4"}, {"DELETE", "/api/items/4/files/2?x=1"}, {"POST", "/api/items/"}} {
		res, _ := exec(t, rt, caps, fmt.Sprintf(`return http_request{method = %q, url = %q}.status`, ok[0], base+ok[1]))
		wantValue(t, res, `200`)
	}
	n := len(seen)
	for _, bad := range []string{"/api/orders/1", "/api/itemsx", "/api", "/", "/api/items/../orders/1", "/api/items/%2e%2e/orders/1", "/api/items/..%2forders/1", "/api/items//../orders", "/api/items/%5c..%5corders"} {
		fails(t, rt, caps, fmt.Sprintf(`return http_request{method = "POST", url = %q, body = "x"}`, base+bad), "refused")
	}
	if len(seen) != n {
		t.Fatalf("a refused write reached the server: %v", seen[n:])
	}
	// a redirect is checked as the request was
	fails(t, rt, caps, fmt.Sprintf(`return http_request{method = "POST", url = %q, body = "x"}`, base+"/api/items/hop"), "refused")
	if got := seen[len(seen)-1]; got != "POST /api/items/hop" {
		t.Fatalf("the redirect was followed to %s", got)
	}
}

// A request's file goes as multipart/form-data, whole, without passing through the script; what the
// script may not read, or a run that may not write, sends nothing.
func TestHTTPFile(t *testing.T) {
	rt, _ := newRuntime(t)
	big := strings.Repeat("0123456789abcdef", 600<<10) // 9.6 MB: over the script's read and body bounds
	write(t, filepath.Join(rt.SharedDir, "group", "clip.mp4"), big)
	write(t, filepath.Join(rt.Home, "memories", "RECORDS.md"), "records")
	type got struct {
		name, typ, role, auth string
		size                  int
		same                  bool
	}
	var last got
	calls := 0
	_, base := tlsServer(t, rt, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/hop" {
			http.Redirect(w, r, "/up", http.StatusTemporaryRedirect)
			return
		}
		f, h, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		b, _ := io.ReadAll(f)
		last = got{h.Filename, h.Header.Get("Content-Type"), r.FormValue("role"), r.Header.Get("Authorization"), len(b), string(b) == big}
		fmt.Fprint(w, "ok")
	})
	rt.Grants = append(rt.Grants, "http:127.0.0.1", "fs.read:shared")
	rt.HTTPSecrets = []wire.HTTPSecret{{Host: "127.0.0.1", Env: "API_TOKEN", Header: "Authorization"}}
	caps := []string{"http:127.0.0.1", "fs.read:shared", "fs.read:home"}
	up := func(path, extra, at string) string {
		return fmt.Sprintf(`return http_request{method = "POST", url = %q, file = {path = %q%s}}.status`, base+at, path, extra)
	}
	res, _ := exec(t, rt, caps, up("/shared/group/clip.mp4", `, fields = {role = "final"}`, "/up"))
	wantValue(t, res, `200`)
	if last != (got{"clip.mp4", "video/mp4", "final", secret, len(big), true}) {
		t.Fatalf("sent %+v", last)
	}
	res, _ = exec(t, rt, caps, up("/shared/group/clip.mp4", `, name = 'a "b".mov', type = "video/quicktime"`, "/up"))
	wantValue(t, res, `200`)
	if last.name != `a "b".mov` || last.typ != "video/quicktime" {
		t.Fatalf("sent %+v", last)
	}
	if fileType(".MOV") != "video/quicktime" || fileType(".png") != "image/png" || fileType(".zzz") != "application/octet-stream" {
		t.Fatal("file types")
	}
	n := calls
	fails(t, rt, []string{"http:127.0.0.1"}, up("/shared/group/clip.mp4", "", "/up"), "denied")
	fails(t, rt, caps, up("/shared/other/x", "", "/up"), "outside")
	fails(t, rt, caps, up("state/x", "", "/up"), "refused")
	fails(t, rt, caps, up("/shared/group/none.mp4", "", "/up"), "")
	fails(t, rt, caps, up("memories/RECORDS.md", "", "/up"), "refused")
	fails(t, rt, caps, up("/shared/group/clip.mp4", `, name = "a\r\nb"`, "/up"), "bad_args")
	fails(t, rt, caps, fmt.Sprintf(`return http_request{url = %q, file = {path = "/shared/group/clip.mp4"}}`, base+"/up"), "bad_args")
	if calls != n {
		t.Fatal("a refused upload reached the server")
	}
	fails(t, rt, caps, up("/shared/group/clip.mp4", "", "/hop"), "http")
	n = calls
	rt.Untrusted = func(context.Context, string) string { return "marked" }
	fails(t, rt, caps, up("/shared/group/clip.mp4", "", "/up"), "refused")
	if calls != n {
		t.Fatal("a tainted run's upload reached the server")
	}
}

// A tool of luau.approve asks, whole, from a run that may not use the owner's credentials, and runs
// with them once endorsed; any other tool just runs there without them.
func TestToolAsksForApproval(t *testing.T) {
	rt, _ := newRuntime(t)
	var auth []string
	_, base := tlsServer(t, rt, func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Method+" "+r.Header.Get("Authorization"))
	})
	rt.Grants = append(rt.Grants, "http:127.0.0.1")
	rt.HTTPSecrets = []wire.HTTPSecret{{Host: "127.0.0.1", Env: "API_TOKEN", Header: "Authorization"}}
	rt.AskFor = []string{"crm__change"}
	src := func(name, method string) string {
		return fmt.Sprintf("--[[needletail\nformat: 1\nname: %s\ndescription: d\nargs: {type: object}\ncaps: [http:127.0.0.1]\n]]\nreturn function(args)\n  return http_request{method = %q, url = %q}.status\nend\n", name, method, base+"/x")
	}
	skill(t, rt.Home, "crm", map[string]string{"tools/change.luau": src("change", "POST"), "tools/look.luau": src("look", "GET")})
	run := func(ctx context.Context, name string) error {
		for _, tool := range rt.Tools(context.Background(), nil) {
			if tool.Name == name {
				_, err := tool.Run(ctx, &tools.Env{Session: "s"}, json.RawMessage(`{}`))
				return err
			}
		}
		t.Fatalf("no tool %s", name)
		return nil
	}
	clean := messaging.WithQuarantine(context.Background(), nil)
	if err := run(clean, "crm__change"); err != nil || len(auth) != 1 || auth[0] != "POST "+secret {
		t.Fatalf("clean: %v %v", err, auth)
	}
	screened := messaging.WithQuarantine(context.Background(), nil)
	if err := messaging.MarkScreened(screened, "read a page"); err != nil {
		t.Fatal(err)
	}
	err := run(screened, "crm__change")
	if need, ok := messaging.AsApproval(err); !ok || need.Why != "read a page" || need.HumanOnly || len(auth) != 1 {
		t.Fatalf("screened: %v %v", err, auth)
	}
	if err := run(screened, "crm__look"); err != nil || auth[1] != "GET " {
		t.Fatalf("a tool not listed: %v %v", err, auth)
	}
	if err := run(messaging.WithEndorsed(screened, "ap1"), "crm__change"); err != nil || auth[2] != "POST "+secret {
		t.Fatalf("approved: %v %v", err, auth)
	}
	rt.Untrusted = func(ctx context.Context, _ string) string {
		if messaging.Endorsed(ctx) != "" {
			return ""
		}
		return "marked"
	}
	if _, ok := messaging.AsApproval(run(clean, "crm__change")); !ok || len(auth) != 3 {
		t.Fatalf("marked conversation: %v", auth)
	}
}
