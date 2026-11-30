package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/manifest"
)

// An agent proposes a table, a person accepts it, the core writes agent.yaml and creates it;
// agents and people then reach it as its access says, over MCP and /api/tables.
func TestTablesThroughTheCore(t *testing.T) {
	root, tb := tablesFixture(t, leadsTable)
	tb.Close()
	// a comment and a key the core does not know stay where they are
	p := filepath.Join(root, "agents/atlas/agent.yaml")
	body, _ := os.ReadFile(p)
	write(t, p, "# atlas: the sales agent\n"+string(body))
	inst, err := instance.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	const owner = "owner-token-0123456789"
	c, err := StartCore(CoreOptions{Inst: inst, Port: 0, NoFleet: true, DB: testDB(t), Keys: testKeys(t), OwnerToken: owner, NoMirror: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", c.Addr.Port)
	call := func(key, tool string, args any, meta map[string]string) (bool, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": args, "_meta": meta}})
		req, _ := http.NewRequest(http.MethodPost, base+"/mcp", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+key)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		_ = json.NewDecoder(r.Body).Decode(&out)
		text := out.Result.Content[0].Text
		v := map[string]any{}
		if json.Unmarshal([]byte(text), &v) != nil {
			v["text"] = text
		}
		return !out.Result.IsError, v
	}
	do := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		req, _ := http.NewRequest(method, base+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+owner)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out
	}
	marks := map[string]string{"row_marks": "1"}

	// the proposal
	ok, out := call(atlasKey, "table_define", map[string]any{"table": "visits", "reason": "so the team sees who came by",
		"definition": map[string]any{"columns": map[string]any{"at": "time", "who": map[string]any{"type": "text", "required": true}},
			"access": map[string]any{"group": "read", "people": "read"}}}, marks)
	if !ok || out["status"] != "open" || out["widens"] != true {
		t.Fatalf("define = %v", out)
	}
	id := int64(out["id"].(float64))
	if ok, out := call(novaKey, "table_define", map[string]any{"table": "x", "reason": "r", "definition": map[string]any{"columns": map[string]any{"a": "blob"}}}, nil); ok {
		t.Errorf("a bad definition is refused: %v", out)
	}
	if ok, _ := call(atlasKey, "table_rows", map[string]any{"table": "visits"}, marks); ok {
		t.Error("an open proposal is not a table yet")
	}
	code, list := do("GET", "/api/tables", nil)
	if code != 200 || len(list["proposals"].([]any)) != 1 {
		t.Fatalf("people's list = %d %v", code, list)
	}
	if code, _ := do("POST", fmt.Sprintf("/api/tables/proposals/%d", id), map[string]any{"decision": "maybe"}); code != 400 {
		t.Errorf("decision = %d", code)
	}
	code, dec := do("POST", fmt.Sprintf("/api/tables/proposals/%d", id), map[string]any{"decision": "accept", "note": "ok"})
	if code != 200 || dec["status"] != "accepted" {
		t.Fatalf("accept = %d %v", code, dec)
	}
	after, _ := os.ReadFile(p)
	if !strings.HasPrefix(string(after), "# atlas: the sales agent\n") || !strings.Contains(string(after), "  visits:\n") || !strings.Contains(string(after), "  leads:\n") {
		t.Errorf("agent.yaml after accept:\n%s", after)
	}
	a, err := manifest.Load(root, "atlas", "acme/stormo")
	if err != nil || len(a.Tables) != 3 {
		t.Fatalf("agent.yaml reloads with 3 tables: %v %+v", err, a)
	}
	if code, _ := do("POST", fmt.Sprintf("/api/tables/proposals/%d", id), map[string]any{"decision": "reject"}); code != 400 {
		t.Error("decided twice")
	}

	// rows through the tools
	if ok, out := call(atlasKey, "table_put", map[string]any{"table": "visits", "rows": []any{map[string]any{"at": "2026-05-01T10:00:00Z", "who": "Ann"}}}, marks); !ok || out["inserted"] != 1.0 {
		t.Fatalf("put = %v", out)
	}
	// a marked run's row carries the mark; an old runtime (no row_marks) does not get it
	if ok, _ := call(atlasKey, "table_put", map[string]any{"table": "visits", "rows": []any{map[string]any{"who": "web visitor"}}},
		map[string]string{"row_marks": "1", "untrusted": "read a web page"}); !ok {
		t.Fatal("marked put")
	}
	if ok, out := call(novaKey, "table_rows", map[string]any{"table": "atlas.visits"}, marks); !ok || len(out["rows"].([]any)) != 2 || out["untrusted"] != "read a web page" {
		t.Errorf("nova reads = %v", out)
	}
	if ok, out := call(novaKey, "table_rows", map[string]any{"table": "atlas.visits"}, nil); !ok || len(out["rows"].([]any)) != 1 || out["withheld"] != 1.0 {
		t.Errorf("an old runtime reads = %v", out)
	}
	if ok, _ := call(novaKey, "table_put", map[string]any{"table": "atlas.visits", "rows": []any{map[string]any{"who": "x"}}}, marks); ok {
		t.Error("group: read is not write")
	}
	if ok, out := call(novaKey, "table_list", map[string]any{}, marks); !ok || len(out["tables"].([]any)) != 2 {
		t.Errorf("nova lists = %v", out)
	}

	// people
	code, rs := do("GET", "/api/tables/rows?table=atlas.visits&order=-_id&limit=1", nil)
	if code != 200 || len(rs["rows"].([]any)) != 1 || rs["more"] != true || rs["rows"].([]any)[0].(map[string]any)["_untrusted"] != "read a web page" {
		t.Errorf("people's rows = %d %v", code, rs)
	}
	if code, _ := do("POST", "/api/tables/rows", map[string]any{"table": "atlas.visits", "rows": []any{map[string]any{"who": "x"}}}); code != 400 {
		t.Errorf("people: read writes = %d", code)
	}
	if code, _ := do("GET", "/api/tables/rows?table=atlas.private_notes", nil); code != 400 {
		t.Errorf("people reach a table shared with no one = %d", code)
	}
	if code, cnt := do("GET", "/api/tables/count?table=atlas.visits&by=who", nil); code != 200 || cnt["count"] != 2.0 {
		t.Errorf("count = %d %v", code, cnt)
	}
	if code, b := do("POST", "/api/tables/backups", nil); code != 200 || b["kind"] != "manual" {
		t.Errorf("backup = %d %v", code, b)
	}
	// a token-less request gets nothing
	req, _ := http.NewRequest("GET", base+"/api/tables", nil)
	if r, err := http.DefaultClient.Do(req); err == nil {
		r.Body.Close()
		if r.StatusCode == 200 && !inst.CoreLoopbackTrust {
			t.Error("no token")
		} else if r.StatusCode == 200 {
			t.Error("/api/tables is not an open view, even on loopback")
		}
	}

	// removal through a proposal retires the table
	ok, out = call(atlasKey, "table_define", map[string]any{"table": "visits", "remove": true, "reason": "done"}, marks)
	if !ok {
		t.Fatal(out)
	}
	if code, _ := do("POST", fmt.Sprintf("/api/tables/proposals/%d", int64(out["id"].(float64))), map[string]any{"decision": "accept"}); code != 200 {
		t.Fatal("accept removal")
	}
	if code, ret := do("GET", "/api/tables/retired", nil); code != 200 || len(ret["tables"].([]any)) != 1 {
		t.Errorf("retired = %v", ret)
	}
}
