package luau

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
)

// screenedScript is a script's run that took in web content the entry screen passed (no mark).
func screenedScript(t *testing.T) context.Context {
	t.Helper()
	ctx := messaging.WithQuarantine(context.Background(), func(string) error { return nil })
	if err := messaging.MarkScreened(ctx, "read a page about Acme ferries"); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// A screened script's core_call table_delete is put to a person as the same call
// (Runtime.Approve, mcp_core_table_delete) and never reaches the core; with no way to ask (a dry
// run) it is refused. An unscreened script's delete goes to the core.
func TestScreenedLuauTableDeleteGoesToApproval(t *testing.T) {
	rt, core := newRuntime(t)
	rt.Grants = append(rt.Grants, "core:table_*")
	type asked struct {
		session, tool, args string
		need                *messaging.ApprovalNeeded
	}
	var got []asked
	rt.Approve = func(_ context.Context, session, tool string, args json.RawMessage, need *messaging.ApprovalNeeded) (any, error) {
		got = append(got, asked{session, tool, string(args), need})
		return map[string]any{"status": "pending_approval", "approval_id": "ap_test"}, nil
	}
	caps, err := NewCaps([]string{"core:table_*"}, rt.Grants)
	if err != nil {
		t.Fatal(err)
	}
	const del = `{"tool":"table_delete","args":{"table":"atlas.leads","where":{"name":"Acme"}}}`
	call := rt.NewCall("tidy", "slack-C0DEV-1.1", caps, false)
	raw := call.Call(screenedScript(t), "core.call", []byte(del))
	if !strings.Contains(string(raw), `"ok":true`) || !strings.Contains(string(raw), "ap_test") {
		t.Fatalf("screened table_delete: %s", raw)
	}
	if len(got) != 1 || got[0].tool != "mcp_core_table_delete" || got[0].session != "slack-C0DEV-1.1" ||
		got[0].args != `{"table":"atlas.leads","where":{"name":"Acme"}}` || got[0].need == nil || !strings.Contains(got[0].need.What, "removes shared data") || got[0].need.Why == "" {
		t.Fatalf("asked %+v", got)
	}
	if len(core.got()) != 0 {
		t.Fatalf("the delete reached the core before approval: %v", core.got())
	}
	dry := rt.NewCall("tidy", "slack-C0DEV-1.1", caps, true)
	if raw := dry.Call(screenedScript(t), "core.call", []byte(del)); strings.Contains(string(raw), `"ok":true`) || len(got) != 1 || len(core.got()) != 0 {
		t.Errorf("a dry run: %s (asked %d, core %v)", raw, len(got), core.got())
	}
	plain := rt.NewCall("tidy", "slack-C0DEV-1.1", caps, false)
	if raw := plain.Call(messaging.WithQuarantine(context.Background(), nil), "core.call", []byte(del)); !strings.Contains(string(raw), `"ok":true`) {
		t.Errorf("an unscreened table_delete: %s", raw)
	}
	if c := core.got(); len(c) != 1 || !strings.HasPrefix(c[0], "table_delete ") || len(got) != 1 {
		t.Errorf("core %v, asked %d", c, len(got))
	}
}

// kv_delete in a screened script removes only what screened (or marked) runs wrote: a key a
// trusted run wrote is refused and kept; a key a screened run wrote is deleted. An unscreened run
// deletes either.
func TestScreenedKVDeleteOnlyScreenedKeys(t *testing.T) {
	rt, _ := newRuntime(t)
	rt.Grants = append(rt.Grants, kvRW...)
	caps, _ := NewCaps(kvRW, rt.Grants)
	trusted := rt.NewCall("writer", "writer", caps, false)
	if raw := trusted.Call(messaging.WithQuarantine(context.Background(), nil), "kv.set", []byte(`{"key":"acme:owner","value":"signs every quote"}`)); !strings.Contains(string(raw), `"ok":true`) {
		t.Fatal(string(raw))
	}
	screened := rt.NewCall("reader", "reader", caps, false)
	if raw := screened.Call(screenedScript(t), "kv.set", []byte(`{"key":"acme:fares","value":"from 4 Jan"}`)); !strings.Contains(string(raw), `"ok":true`) {
		t.Fatal(string(raw))
	}

	raw := screened.Call(screenedScript(t), "kv.delete", []byte(`{"key":"acme:owner"}`))
	if strings.Contains(string(raw), `"ok":true`) || !strings.Contains(string(raw), "refused") {
		t.Errorf("a screened kv_delete of a trusted key: %s", raw)
	}
	var out map[string]any
	_ = json.Unmarshal(trusted.Call(context.Background(), "kv.get", []byte(`{"key":"acme:owner"}`)), &out)
	if out["v"] != "signs every quote" {
		t.Errorf("the trusted key after a refused delete: %v", out)
	}

	out = nil
	_ = json.Unmarshal(screened.Call(screenedScript(t), "kv.delete", []byte(`{"key":"acme:fares"}`)), &out)
	if out["ok"] != true || out["v"] != true {
		t.Errorf("a screened kv_delete of a screened key: %v", out)
	}

	out = nil
	_ = json.Unmarshal(trusted.Call(messaging.WithQuarantine(context.Background(), nil), "kv.delete", []byte(`{"key":"acme:owner"}`)), &out)
	if out["ok"] != true || out["v"] != true {
		t.Errorf("an unscreened kv_delete: %v", out)
	}
}
