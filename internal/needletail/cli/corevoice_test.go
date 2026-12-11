package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/secrets"
	"github.com/camfinc/stormo/internal/needletail/voice"
	"github.com/camfinc/stormo/pkg/elevenlabs"
)

// whatsapp_send with voice: true is spoken by the runtime (redacted, as Ogg Opus) and handed to the
// core in _meta; a scheduled run, a send that would wait for a person, one with an image, and an
// agent with no voice are refused so it sends text; a written send, or another tool, needs nothing.
func TestWhatsAppSendVoiceIsSpokenHere(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked = append(asked, r.URL.Query().Get("output_format")+" "+string(body))
		_, _ = w.Write([]byte("OggS fake opus"))
	}))
	t.Cleanup(srv.Close)
	rt := &runtime{
		speaker: &voice.Speaker{Client: &elevenlabs.Client{BaseURL: srv.URL, Key: "k"}, Voice: "AcmeVoice1"},
		red:     secrets.NewRedactor(nil, []string{"ACME_API_TOKEN=sekrit-value-123"}),
		logger:  log.New(io.Discard, "", 0),
	}
	ctx := context.Background()
	call := func(ctx context.Context, name, args string, gated bool) (map[string]string, error) {
		return rt.prepareCoreCall(ctx, name, json.RawMessage(args), gated)
	}

	// a person's WhatsApp DM asks for a voice note in a group
	ctx = messaging.WithSession(ctx, "whatsapp-d589e2d4")
	meta, err := call(ctx, "whatsapp_send", `{"chat":"120363000000000001@g.us","text":"Hola equipo, la clave es sekrit-value-123","voice":true}`, false)
	if err != nil || meta["voice"] != base64.StdEncoding.EncodeToString([]byte("OggS fake opus")) || meta["voice_with_text"] != "" {
		t.Fatalf("voice: %v %v", meta, err)
	}
	if len(asked) != 1 || !strings.HasPrefix(asked[0], elevenlabs.FormatOpus+" ") || strings.Contains(asked[0], "sekrit") || !strings.Contains(asked[0], "Hola equipo") {
		t.Fatalf("spoken: %q", asked)
	}
	// say is what is spoken; with_text sends the text after the note
	if meta, err = call(ctx, "whatsapp_send", `{"chat":"+1","text":"Detalles: PNR ABC123","voice":true,"say":"Te mandé los detalles","with_text":true}`, false); err != nil || meta["voice_with_text"] != "1" {
		t.Fatalf("with text: %v %v", meta, err)
	}
	if !strings.Contains(asked[1], "Te mandé los detalles") || strings.Contains(asked[1], "ABC123") {
		t.Fatalf("say: %q", asked[1])
	}

	for _, c := range []struct {
		ctx   context.Context
		args  string
		gated bool
		want  string
	}{
		{messaging.WithScheduled(ctx), `{"chat":"+1","text":"reporte","voice":true}`, false, "no person asked"},
		{messaging.WithApprovalOutcome(ctx), `{"chat":"+1","text":"hecho","voice":true}`, false, "no person asked"},
		{messaging.WithSession(ctx, "swarm-bus-541"), `{"chat":"120363000000000001@g.us","text":"SLA: un chat","voice":true}`, false, "no person asked"},
		{ctx, `{"chat":"+1","text":"hola","voice":true}`, true, "not offered for approval"},
		{ctx, `{"chat":"+1","text":"hola","voice":true,"image":"/shared/group/a.png"}`, false, "not both"},
		{ctx, `{"chat":"+1","text":"hola","voice":true,"file":"/shared/group/cut.mp4"}`, false, "not both"},
	} {
		if _, err := call(c.ctx, "whatsapp_send", c.args, c.gated); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", c.args, c.want, err)
		}
	}
	for _, args := range []string{`{"chat":"+1","text":"hola"}`, `not json`} {
		if meta, err := call(ctx, "whatsapp_send", args, true); meta != nil || err != nil {
			t.Errorf("%s: %v %v", args, meta, err)
		}
	}
	if meta, err := call(ctx, "msg_send", `{"to":"nova","voice":true}`, false); meta != nil || err != nil {
		t.Errorf("another tool: %v %v", meta, err)
	}
	if len(asked) != 2 {
		t.Errorf("spoke %d times: %q", len(asked), asked)
	}

	rt.speaker = nil
	if _, err := call(ctx, "whatsapp_send", `{"chat":"+1","text":"hola","voice":true}`, false); err == nil || !strings.Contains(err.Error(), "no voice") {
		t.Errorf("no voice: %v", err)
	}
}

// whatsapp_send voice_id: the note is spoken in that voice and _meta says so, for the core to
// check; a voice it may not use is refused before anything is spoken, never made in the agent's own.
func TestWhatsAppSendVoiceID(t *testing.T) {
	var spoke []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/voices/LibVoice1":
			_, _ = w.Write([]byte(`{"voice_id":"LibVoice1","name":"Cleo","category":"professional","sharing":{"status":"copied"}}`))
		case r.URL.Path == "/v1/voices/Clone1":
			_, _ = w.Write([]byte(`{"voice_id":"Clone1","name":"Someone","category":"cloned"}`))
		case strings.HasPrefix(r.URL.Path, "/v1/text-to-speech/"):
			spoke = append(spoke, strings.TrimPrefix(r.URL.Path, "/v1/text-to-speech/"))
			_, _ = w.Write([]byte("OggS fake opus"))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	rt := &runtime{
		speaker: &voice.Speaker{Client: &elevenlabs.Client{BaseURL: srv.URL, Key: "k"}, Voice: "AcmeVoice1"},
		red:     secrets.NewRedactor(nil, nil),
		logger:  log.New(io.Discard, "", 0),
	}
	ctx := messaging.WithSession(context.Background(), "slack-D0000000001-dm")
	meta, err := rt.prepareCoreCall(ctx, "whatsapp_send", json.RawMessage(`{"chat":"120363000000000001@g.us","text":"Hola equipo","voice":true,"voice_id":"LibVoice1"}`), false)
	if err != nil || meta["voice_id"] != "LibVoice1" || meta["voice"] == "" {
		t.Fatalf("voice_id: %v %v", meta, err)
	}
	if meta, err = rt.prepareCoreCall(ctx, "whatsapp_send", json.RawMessage(`{"chat":"+1","text":"hola","voice":true}`), false); err != nil || meta["voice_id"] != "" {
		t.Fatalf("own voice: %v %v", meta, err)
	}
	if _, err := rt.prepareCoreCall(ctx, "whatsapp_send", json.RawMessage(`{"chat":"+1","text":"hola","voice":true,"voice_id":"Clone1"}`), false); err == nil || !strings.Contains(err.Error(), "account's own voice clones") {
		t.Errorf("clone: %v", err)
	}
	if _, err := rt.prepareCoreCall(ctx, "whatsapp_send", json.RawMessage(`{"chat":"+1","text":"hola","voice":true,"voice_id":"Missing1"}`), false); err == nil {
		t.Error("an unknown voice was accepted")
	}
	if strings.Join(spoke, ",") != "LibVoice1,AcmeVoice1" {
		t.Errorf("spoken in %q", spoke)
	}
}
