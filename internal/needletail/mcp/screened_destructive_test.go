package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/tools"
)

// table_delete removes shared data: messaging.DestructiveCoreTool names it (and no other core
// tool here). In a run holding screened web content (the run's, or its conversation's record
// through env.Screened) the registered tool asks for an approval and never reaches the core; an
// unscreened run's goes, as do a screened run's other table writes.
func TestScreenedTableDeleteNeedsApproval(t *testing.T) {
	if !messaging.DestructiveCoreTool("table_delete") {
		t.Fatal("table_delete is not a destructive core tool")
	}
	for _, name := range []string{"table_put", "table_rows", "msg_send", "fs_write", "whatsapp_send"} {
		if messaging.DestructiveCoreTool(name) {
			t.Errorf("%s is a destructive core tool", name)
		}
	}

	var mu sync.Mutex
	var sent []string
	client := &Client{URL: "http://core.invalid/mcp", Key: "fake-core-key", initialized: true, HTTP: &http.Client{Transport: quarantineTransport(func(r *http.Request) (*http.Response, error) {
		var req struct {
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		sent = append(sent, req.Params["name"].(string))
		mu.Unlock()
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"result":{"content":[{"type":"text","text":"{\"deleted\":1}"}]}}`))}, nil
	})}}
	got := func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), sent...) }
	reg := map[string]tools.Tool{}
	for _, tl := range client.Tools([]ToolInfo{{Name: "table_delete", InputSchema: []byte(`{}`)}, {Name: "table_put", InputSchema: []byte(`{}`)}}) {
		reg[tl.Name] = tl
	}
	args := json.RawMessage(`{"table":"atlas.leads","where":{"name":"Acme"}}`)

	screened := screenedRun()
	if err := messaging.MarkScreened(screened, "read a page about Acme ferries"); err != nil {
		t.Fatal(err)
	}
	byRecord := &tools.Env{Session: "slack-C0DEV00001-1.1", Screened: func(context.Context, string) string { return "read a page about Acme fares" }}
	for _, run := range []struct {
		name string
		ctx  context.Context
		env  *tools.Env
	}{{"screened run", screened, &tools.Env{Session: "slack-C0DEV00001-1.1"}}, {"screened conversation", context.Background(), byRecord}} {
		_, err := reg["mcp_core_table_delete"].Run(run.ctx, run.env, args)
		a, ok := messaging.AsApproval(err)
		if !ok || !strings.Contains(a.What, "table_delete") || !strings.Contains(a.What, "removes shared data") || a.Why == "" {
			t.Errorf("%s: table_delete: %+v %v", run.name, a, err)
		}
	}
	if n := got(); len(n) != 0 {
		t.Fatalf("a screened table_delete reached the core: %v", n)
	}

	// a screened run's other table write goes (marked as its provenance); an unscreened delete goes
	if _, err := reg["mcp_core_table_put"].Run(screened, &tools.Env{Session: "slack-C0DEV00001-1.1"}, json.RawMessage(`{"table":"atlas.leads","row":{"name":"Acme"}}`)); err != nil {
		t.Errorf("a screened table_put: %v", err)
	}
	plain := screenedRun()
	if _, err := reg["mcp_core_table_delete"].Run(plain, &tools.Env{Session: "slack-C0DEV00001-1.1"}, args); err != nil {
		t.Errorf("an unscreened table_delete: %v", err)
	}
	if n := got(); len(n) != 2 || n[0] != "table_put" || n[1] != "table_delete" {
		t.Errorf("reached the core: %v", n)
	}
	// an approved delete (endorsed) runs
	if _, err := reg["mcp_core_table_delete"].Run(messaging.WithEndorsed(screened, "ap_test"), &tools.Env{Session: "slack-C0DEV00001-1.1"}, args); err != nil {
		t.Errorf("an approved table_delete: %v", err)
	}
}
