package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/pkg/core"
)

// Prepare runs before a model's core call: its entries go in the call's _meta (never an
// argument), its error refuses the call, and it is told when the call would go to a person, before
// any card is made.
func TestPrepareAddsMetaBeforeTheGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.local.yaml")
	if err := os.WriteFile(path, []byte("local:\n  agents:\n    atlas:\n      SWARM_CORE_KEY: "+agentKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []core.CallMeta
	m := core.NewMCP(core.NewAgentKeys(path), []core.MCPTool{{Name: "whatsapp_send", Description: "Post.", InputSchema: map[string]any{"type": "object"},
		Run: func(c core.ToolCall) (any, error) { got = append(got, c.Meta); return map[string]any{"parts": 1}, nil }}})
	srv := httptest.NewServer(http.HandlerFunc(m.Handle))
	t.Cleanup(srv.Close)

	c := New(srv.URL, agentKey, logTo(t))
	var gatedSeen []bool
	c.Prepare = func(_ context.Context, name string, args json.RawMessage, gated bool) (map[string]string, error) {
		gatedSeen = append(gatedSeen, gated)
		if strings.Contains(string(args), `"voice":true`) {
			if gated {
				return nil, errors.New("a voice message is not offered for approval: send it as text")
			}
			return map[string]string{"voice": "T2dnUw==", "voice_with_text": "1"}, nil
		}
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	send := c.Tools([]ToolInfo{{Name: "whatsapp_send", InputSchema: []byte(`{}`)}})[0]

	if _, err := send.Run(ctx, &tools.Env{}, json.RawMessage(`{"chat":"+1","text":"hola","voice":true}`)); err != nil ||
		len(got) != 1 || got[0].Voice != "T2dnUw==" || got[0].VoiceWithText != "1" {
		t.Fatalf("voice send: %v %+v", err, got)
	}
	// a marked run under approvals.marked strict: Prepare refuses before the call is carded
	marked := &tools.Env{Untrusted: func(context.Context, string) string { return "read a web page (web_extract)" }}
	_, err := send.Run(ctx, marked, json.RawMessage(`{"chat":"+1","text":"hola","voice":true}`))
	if _, asks := messaging.AsApproval(err); err == nil || asks || !strings.Contains(err.Error(), "not offered for approval") {
		t.Fatalf("gated voice: %v", err)
	}
	// a written send from the same run goes to a person, as before
	_, err = send.Run(ctx, marked, json.RawMessage(`{"chat":"+1","text":"hola"}`))
	if _, asks := messaging.AsApproval(err); !asks {
		t.Fatalf("gated text: %v", err)
	}
	if len(got) != 1 || len(gatedSeen) != 3 || gatedSeen[0] || !gatedSeen[1] || !gatedSeen[2] {
		t.Fatalf("calls %+v, gated %v", got, gatedSeen)
	}
}
