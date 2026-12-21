package core

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/camfinc/stormo/pkg/contacts"
	"github.com/camfinc/stormo/pkg/engine"
	"github.com/camfinc/stormo/pkg/whatsapp"
	"go.mau.fi/whatsmeow/types"
	"go.yaml.in/yaml/v3"
)

// A WhatsApp turn's voice note and photos go to the agent as its chat files, each with its mark.
func TestWhatsAppTurnFiles(t *testing.T) {
	if files := turnFiles(whatsapp.Turn{Text: "hi"}); len(files) != 0 {
		t.Fatalf("files from text alone: %+v", files)
	}
	files := turnFiles(whatsapp.Turn{Audio: &whatsapp.Audio{Data: []byte("OggS"), MIME: "audio/ogg"},
		Images: []whatsapp.Image{{Name: "photo.jpeg", Data: []byte("jpeg"), MIME: "image/jpeg"}, {Name: "quoted-photo.jpeg", Data: []byte("theirs"), MIME: "image/jpeg", Marked: true}}})
	var got []string
	for _, f := range files {
		got = append(got, fmt.Sprintf("%s %s %s %v", f.Name, f.MIME, f.Data, f.Marked))
	}
	if strings.Join(got, "|") != "voice-note.ogg audio/ogg OggS false|photo.jpeg image/jpeg jpeg false|quoted-photo.jpeg image/jpeg theirs true" {
		t.Fatalf("files %v", got)
	}
}

func TestWhatsAppAccessAndConfiguration(t *testing.T) {
	_, inst := fixture(t)
	const owner = "owner-token-0123456789"
	c, err := StartCore(CoreOptions{Inst: inst, Port: 0, NoFleet: true, DB: testDB(t), Keys: testKeys(t), OwnerToken: owner, NoMirror: true,
		Roster: func() []BusAgent { return []BusAgent{{ID: "atlas", Unit: "sales"}, {ID: "nova", Unit: "support"}} }})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	request := func(handle func(http.ResponseWriter, *http.Request, string), method, path, token string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		if handle == nil {
			c.Server.Handler.ServeHTTP(w, r)
		} else {
			handle(w, r, "atlas")
		}
		if w.Code != want {
			t.Fatalf("%s %s: got %d: %s", method, path, w.Code, w.Body.String())
		}
	}
	check := func(method, token string, want int) {
		t.Helper()
		request(c.handleWhatsApp, method, "/api/agents/atlas/whatsapp", token, want)
	}
	groups := func(method, token string, want int) {
		t.Helper()
		request(c.handleWhatsAppGroups, method, "/api/agents/atlas/whatsapp/groups", token, want)
	}
	_, out := rpc(t, c.MCP.Handle, atlasKey, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whatsapp_send","arguments":{"chat":"+393331234567","text":"hi"}}}`)
	if res, _ := out["result"].(map[string]any); res["isError"] != true || !strings.Contains(fmt.Sprint(res["content"]), "no WhatsApp channel") {
		t.Fatalf("send without a channel: %v", out)
	}
	check("GET", "", 403)
	check("POST", atlasKey, 403)
	check("GET", owner, 409)
	groups("GET", atlasKey, 403)
	groups("GET", owner, 409)

	path := filepath.Join(inst.Root, "agents", "atlas", "agent.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.ReplaceAll(string(raw), "kind: slack", "kind: whatsapp"))
	write(t, path, string(raw))
	check("GET", owner, 200)
	groups("POST", owner, 405)
	request(nil, "POST", "/api/agents/atlas/whatsapp/groups", owner, 405) // routed to the groups handler
	groups("GET", owner, 409)                                             // not linked

	raw = []byte(strings.ReplaceAll(string(raw), "kind: whatsapp", "kind: whatsapp\n    allowed_groups: [120363012345678901@g.us]\n    local: {allowed_groups: [120363000000000001@g.us]}"))
	write(t, path, string(raw))
	if p := c.whatsappPolicy("atlas"); len(p.Groups) != 1 || p.Groups[0] != "120363000000000001@g.us" || len(p.Trusted) != 0 {
		t.Fatalf("local groups not applied: %+v", p)
	}
	trusted := strings.ReplaceAll(string(raw), "local: {allowed_groups: [120363000000000001@g.us]}", "local: {allowed_groups: [120363000000000001@g.us], trusted_groups: [120363000000000001@g.us]}")
	write(t, path, trusted)
	if p := c.whatsappPolicy("atlas"); len(p.Trusted) != 1 || p.Trusted[0] != "120363000000000001@g.us" {
		t.Fatalf("trusted groups not applied: %+v", p)
	}
	write(t, path, string(raw))

	// whatsapp_send: as the agent, over the MCP handler (no initialize needed).
	send := func(args, want string) {
		t.Helper()
		_, out := rpc(t, c.MCP.Handle, atlasKey, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whatsapp_send","arguments":`+args+`}}`)
		res, _ := out["result"].(map[string]any)
		text := fmt.Sprint(res["content"])
		if res["isError"] != true || !strings.Contains(text, want) {
			t.Fatalf("%s: want an error with %q, got %v", args, want, out)
		}
	}
	send(`{"chat":"120363000000000001@g.us","text":"hi"}`, "not linked on this core")
	// whatsapp_read: the same chats, read from the linked account's log
	read := func(args, want string) {
		t.Helper()
		_, out := rpc(t, c.MCP.Handle, atlasKey, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whatsapp_read","arguments":`+args+`}}`)
		res, _ := out["result"].(map[string]any)
		if text := fmt.Sprint(res["content"]); res["isError"] != true || !strings.Contains(text, want) {
			t.Fatalf("read %s: want an error with %q, got %v", args, want, out)
		}
	}
	read(`{"chat":"120363000000000001@g.us"}`, "not linked on this core")
	read(`{"chat":"120363012345678901@g.us"}`, "not one of your allowed_groups")
	read(`{"chat":"120363000000000001@g.us","hours":200}`, "hours must be 1 to 168")
	read(`{"chat":"120363000000000001@g.us","limit":500}`, "limit must be 1 to 100")
	send(`{"chat":"120363012345678901@g.us","text":"hi"}`, "not one of your allowed_groups") // only local: applies
	send(`{"chat":"+393339999999","text":"hi"}`, "not one of your allowed_users")
	send(`{"chat":"120363000000000001@g.us","text":" "}`, "1 byte to 16 KB")
	send(`{"chat":"120363000000000001@g.us","text":"hi","as":"nova"}`, "bad arguments")
	send(`{"chat":"120363000000000001@g.us"}`, "or send an image")
	send(`{"chat":"120363000000000001@g.us","image":"/shared/support/x.png"}`, "is not mounted for you") // another unit's layer: refused before WhatsApp
	send(`{"chat":"120363000000000001@g.us","image":"/shared/group/missing.png"}`, "does not exist")
	write(t, filepath.Join(inst.Root, "workdir", "group", "pic.png"), "\x89PNG\r\n\x1a\n")
	send(`{"chat":"120363000000000001@g.us","image":"/shared/group/pic.png","text":"caption"}`, "not linked on this core")
	// file: a video or a document from the shared space, read (and refused) before WhatsApp
	send(`{"chat":"120363000000000001@g.us","file":"/shared/support/x.mp4"}`, "is not mounted for you")
	send(`{"chat":"120363000000000001@g.us","file":"/shared/group/missing.mp4"}`, "does not exist")
	send(`{"chat":"120363000000000001@g.us","file":"/shared/group/pic.png","image":"/shared/group/pic.png"}`, "not both")
	write(t, filepath.Join(inst.Root, "workdir", "group", "empty.pdf"), "")
	send(`{"chat":"120363000000000001@g.us","file":"/shared/group/empty.pdf"}`, "is empty")
	big := filepath.Join(inst.Root, "workdir", "group", "big.mp4")
	write(t, big, "")
	if err := os.Truncate(big, maxWhatsAppFile+1); err != nil { // sparse: nothing is written
		t.Fatal(err)
	}
	send(`{"chat":"120363000000000001@g.us","file":"/shared/group/big.mp4"}`, "over the")
	write(t, filepath.Join(inst.Root, "workdir", "group", "clip.mp4"), "\x00\x00\x00\x08ftyp")
	send(`{"chat":"120363000000000001@g.us","file":"/shared/group/clip.mp4"}`, "not linked on this core")
	// mentions: tags in a text message, checked before WhatsApp (the members, there)
	send(`{"chat":"120363000000000001@g.us","text":"@+15550001111 hola","mentions":["+15550001111"]}`, "not linked on this core")
	send(`{"chat":"120363000000000001@g.us","text":"hola","image":"/shared/group/pic.png","mentions":["+15550001111"]}`, "mentions go with a text message")
	send(`{"chat":"120363000000000001@g.us","text":"hola","mentions":"+15550001111"}`, "bad arguments")
	// voice: the note is the runtime's (_meta.voice, Ogg Opus), never the model's; without one the
	// send is refused, never posted as text
	voiceSend := func(args, meta, want string) {
		t.Helper()
		_, out := rpc(t, c.MCP.Handle, atlasKey, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whatsapp_send","arguments":`+args+`,"_meta":`+meta+`}}`)
		res, _ := out["result"].(map[string]any)
		if text := fmt.Sprint(res["content"]); res["isError"] != true || !strings.Contains(text, want) {
			t.Fatalf("%s %s: want an error with %q, got %v", args, meta, want, out)
		}
	}
	ogg := base64.StdEncoding.EncodeToString([]byte("OggS fake opus"))
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice":true}`, `{}`, "voice note was not made")
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice":true,"audio":"`+ogg+`"}`, `{}`, "bad arguments")
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice":true}`, `{"voice":"bm90IG9nZw=="}`, "not Ogg Opus")
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice":true,"image":"/shared/group/pic.png"}`, `{"voice":"`+ogg+`"}`, "not both")
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice":true,"file":"/shared/group/clip.mp4"}`, `{"voice":"`+ogg+`"}`, "not both")
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice":true,"with_text":true}`, `{"voice":"`+ogg+`","voice_with_text":"1"}`, "not linked on this core")
	voiceSend(`{"chat":"+393339999999","text":"hola","voice":true}`, `{"voice":"`+ogg+`"}`, "not one of your allowed_users")
	// voice_id: posted only when the runtime says it spoke that voice (an older one spoke its own)
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice":true,"voice_id":"LibVoice1"}`, `{"voice":"`+ogg+`"}`, "did not speak this note in voice LibVoice1")
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice":true,"voice_id":"LibVoice1"}`, `{"voice":"`+ogg+`","voice_id":"Other1"}`, "did not speak this note in voice LibVoice1")
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice_id":"LibVoice1"}`, `{}`, "goes with voice: true")
	voiceSend(`{"chat":"120363000000000001@g.us","text":"hola","voice":true,"voice_id":"LibVoice1"}`, `{"voice":"`+ogg+`","voice_id":"LibVoice1"}`, "not linked on this core")

	if p := c.whatsappPolicy("missing"); p.Enabled || p.All || len(p.Users) != 0 {
		t.Fatal("missing agent grants access")
	}
	check("DELETE", owner, 200)
	check("PUT", owner, 405)
}

type fakeCommands struct {
	calls  []string
	err    error
	marked bool
}

func (f *fakeCommands) Restart(_ context.Context, id, by string) error {
	f.calls = append(f.calls, "new "+id+" "+by)
	return f.err
}

func (f *fakeCommands) Trust(_ context.Context, id, by string) (bool, error) {
	f.calls = append(f.calls, "trust "+id+" "+by)
	return f.marked, f.err
}

// WhatsApp's /new is anyone's the channel lets in; /trust only its owner's (the first of its
// allowed_users); an engine without commands, busy or not-found conversations are answered plainly.
func TestWhatsAppCommands(t *testing.T) {
	ctx := context.Background()
	p := whatsapp.Policy{Enabled: true, Users: []string{"+393331234567", "+393339999999"}}
	owner, member := whatsapp.Inbound{Number: "393331234567"}, whatsapp.Inbound{Number: "393339999999"}
	f := &fakeCommands{}
	if got := whatsappCommand(ctx, f, p, whatsapp.Names{}, "whatsapp-0a", whatsapp.CommandNew, member); !strings.HasPrefix(got, "Fresh start") || f.calls[0] != "new whatsapp-0a whatsapp:+393339999999" {
		t.Fatalf("/new: %q %v", got, f.calls)
	}
	if got := whatsappCommand(ctx, f, p, whatsapp.Names{}, "whatsapp-0a", whatsapp.CommandTrust, member); got != "Only my owner can use /trust." || len(f.calls) != 1 {
		t.Fatalf("/trust by a member: %q %v", got, f.calls)
	}
	if got := whatsappCommand(ctx, f, p, whatsapp.Names{}, "whatsapp-0a", whatsapp.CommandTrust, owner); !strings.HasPrefix(got, "Nothing to endorse: this conversation is not marked") {
		t.Fatalf("/trust unmarked: %q", got)
	}
	f.marked = true
	if got := whatsappCommand(ctx, f, p, whatsapp.Names{}, "whatsapp-0a", whatsapp.CommandTrust, owner); !strings.HasPrefix(got, "Endorsed") || f.calls[len(f.calls)-1] != "trust whatsapp-0a whatsapp:+393331234567" {
		t.Fatalf("/trust: %q %v", got, f.calls)
	}
	f.err = engine.ErrBusy
	if got := whatsappCommand(ctx, f, p, whatsapp.Names{}, "whatsapp-0a", whatsapp.CommandNew, owner); !strings.Contains(got, "answering here right now") {
		t.Fatalf("busy: %q", got)
	}
	f.err = engine.ErrUnsupported
	if got := whatsappCommand(ctx, f, p, whatsapp.Names{}, "whatsapp-0a", whatsapp.CommandNew, owner); !strings.Contains(got, "not available for this agent yet") {
		t.Fatalf("an older runtime: %q", got)
	}
	if got := whatsappCommand(ctx, nil, p, whatsapp.Names{}, "whatsapp-0a", whatsapp.CommandNew, owner); !strings.Contains(got, "not available") {
		t.Fatalf("no commands: %q", got)
	}
	if got := whatsappCommand(ctx, f, whatsapp.Policy{Enabled: true, All: true}, whatsapp.Names{}, "whatsapp-0a", whatsapp.CommandTrust, owner); got != "Only my owner can use /trust." {
		t.Fatalf("anyone may message, no listed owner: %q", got)
	}
}

// With a contacts.yaml the tools take keys, and a refusal never names the number behind one.
func TestWhatsAppContactKeys(t *testing.T) {
	_, inst := fixture(t)
	c, err := StartCore(CoreOptions{Inst: inst, Port: 0, NoFleet: true, DB: testDB(t), Keys: testKeys(t), OwnerToken: "owner-token-0123456789", NoMirror: true,
		Roster: func() []BusAgent { return []BusAgent{{ID: "atlas", Unit: "sales"}} }})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	manifestPath := filepath.Join(inst.Root, "agents", "atlas", "agent.yaml")
	body, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := c.whatsappNames("atlas"); n.On {
		t.Fatal("contact keys on without a contacts.yaml")
	}
	if err := os.WriteFile(filepath.Join(inst.Root, contacts.File), []byte("anna: \"+393331234567\"\ndave: \"+15550004444\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	doc["channels"] = []any{map[string]any{"kind": "whatsapp", "allowed_users": []string{"+393331234567"}}}
	if body, err = yaml.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	call := func(tool, chat string) string {
		t.Helper()
		args := `{"chat":"` + chat + `","text":"hi"}`
		if tool == "whatsapp_read" {
			args = `{"chat":"` + chat + `"}`
		}
		_, out := rpc(t, c.MCP.Handle, atlasKey, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
		return fmt.Sprint(out["result"])
	}
	for _, tool := range []string{"whatsapp_send", "whatsapp_read"} {
		if got := call(tool, "anna"); !strings.Contains(got, "not linked") {
			t.Errorf("%s by key: %s", tool, got)
		}
		for _, who := range []string{"dave", "nobody"} {
			if got := call(tool, who); !strings.Contains(got, who+" is not one of your allowed_users or allowed_groups") || strings.Contains(got, "1555") {
				t.Errorf("%s to %s: %s", tool, who, got)
			}
		}
	}
	n := c.whatsappNames("atlas")
	if got := shownChat(n, types.NewJID("393331234567", types.DefaultUserServer), "x"); got != "anna" {
		t.Errorf("a send's chat = %q", got)
	}
	f := &fakeCommands{}
	whatsappCommand(context.Background(), f, whatsapp.Policy{Enabled: true}, n, "whatsapp-0a", whatsapp.CommandNew, whatsapp.Inbound{Number: "393331234567"})
	if len(f.calls) != 1 || f.calls[0] != "new whatsapp-0a whatsapp:anna" {
		t.Errorf("who asked: %v", f.calls)
	}
}
