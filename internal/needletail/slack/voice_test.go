package slack

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/slack/slacktest"
	"github.com/camfinc/stormo/internal/needletail/voice"
	"github.com/camfinc/stormo/pkg/elevenlabs"
)

// fakeSpeech is ElevenLabs speaking MP3 (or failing when broken).
func fakeSpeech(t *testing.T, broken bool) *voice.Speaker {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken || r.URL.Query().Get("output_format") != elevenlabs.FormatMP3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("ID3 fake mp3"))
	}))
	t.Cleanup(srv.Close)
	return &voice.Speaker{Client: &elevenlabs.Client{BaseURL: srv.URL, Key: "k"}, Voice: "AcmeVoice1"}
}

// A turn whose agent asked for a voice reply posts an MP3 in its conversation, the text as its
// comment when asked; a voice that cannot be made posts the text instead.
func TestSlackVoiceReply(t *testing.T) {
	replies := &voice.Replies{}
	r := newRig(t, func(o *Options) { o.Speaker, o.Voice = fakeSpeech(t, false), replies })
	replies.Ask(DMSessionID(dm), voice.Request{WithText: true})
	r.fake.Send("e1", slacktest.Event{Channel: dm, ChannelType: "im", User: alice, Text: "dímelo en audio", TS: "1700000900.000100"})
	deadline := time.Now().Add(5 * time.Second)
	for len(r.fake.Shares()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	sh := r.fake.Shares()
	if len(sh) != 1 || sh[0].Channel != dm || sh[0].Comment != "re: dímelo en audio" || string(sh[0].Files["voice-note.mp3"]) != "ID3 fake mp3" {
		t.Fatalf("shares %+v", sh)
	}
	if p := r.fake.Posts(); len(p) != 0 {
		t.Errorf("the text went twice: %+v", p)
	}
}

func TestSlackVoiceReplyFallsBack(t *testing.T) {
	replies := &voice.Replies{}
	r := newRig(t, func(o *Options) { o.Speaker, o.Voice = fakeSpeech(t, true), replies })
	replies.Ask(DMSessionID(dm), voice.Request{})
	r.fake.Send("e1", slacktest.Event{Channel: dm, ChannelType: "im", User: alice, Text: "hola", TS: "1700000901.000100"})
	p := r.fake.WaitPosts(1, 5*time.Second)
	if p[0].Text != "re: hola" || len(r.fake.Shares()) != 0 {
		t.Errorf("fallback: %+v, shares %d", p, len(r.fake.Shares()))
	}
	r.mu.Lock()
	logs := strings.Join(r.logs, "\n")
	r.mu.Unlock()
	if !strings.Contains(logs, "the voice note was not sent") {
		t.Errorf("not logged: %s", logs)
	}
}

// A voice reply asked in another voice (voice_id) is spoken in that one, for that note only.
func TestSlackVoiceReplyInAnotherVoice(t *testing.T) {
	var spoke []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/voices/LibVoice1":
			_, _ = w.Write([]byte(`{"voice_id":"LibVoice1","name":"Cleo","category":"professional","sharing":{"status":"copied"}}`))
		case strings.HasPrefix(r.URL.Path, "/v1/text-to-speech/"):
			mu.Lock()
			spoke = append(spoke, strings.TrimPrefix(r.URL.Path, "/v1/text-to-speech/"))
			mu.Unlock()
			_, _ = w.Write([]byte("ID3 fake mp3"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	replies := &voice.Replies{}
	sp := &voice.Speaker{Client: &elevenlabs.Client{BaseURL: srv.URL, Key: "k"}, Voice: "AcmeVoice1"}
	r := newRig(t, func(o *Options) { o.Speaker, o.Voice = sp, replies })
	replies.Ask(DMSessionID(dm), voice.Request{Voice: "LibVoice1"})
	r.fake.Send("e1", slacktest.Event{Channel: dm, ChannelType: "im", User: alice, Text: "dilo con esa voz", TS: "1700000902.000100"})
	deadline := time.Now().Add(5 * time.Second)
	for len(r.fake.Shares()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(r.fake.Shares()) != 1 || strings.Join(spoke, ",") != "LibVoice1" {
		t.Fatalf("shares %d, spoken in %q", len(r.fake.Shares()), spoke)
	}
}

// What a voice note sent on its own leaves in the chat's history is what was spoken: a link the
// speaker drops was never said; the message is there only when it went too.
func TestSlackPostedVoice(t *testing.T) {
	var got messaging.Posted
	r := newRig(t, func(o *Options) {
		o.Speaker, o.Posted = fakeSpeech(t, false), func(_ context.Context, p messaging.Posted) { got = p }
	})
	g := r.g
	send := func(v messaging.Voice) string {
		t.Helper()
		if _, err := g.Send(context.Background(), messaging.Request{Target: "slack:" + alice, Text: "The written one.", Voice: &v}); err != nil {
			t.Fatal(err)
		}
		return got.Text
	}
	say := "Your trip is ready. https://example.com/trip"
	if s := send(messaging.Voice{Say: say}); !strings.Contains(s, "Your trip is ready.") || strings.Contains(s, "example.com") || strings.Contains(s, "The written one.") {
		t.Errorf("spoken only: %q", s)
	}
	if s := send(messaging.Voice{Say: say, WithText: true}); strings.Contains(s, "example.com") || !strings.Contains(s, "The written one.") {
		t.Errorf("with the text: %q", s)
	}
	if s := send(messaging.Voice{}); !strings.Contains(s, "The written one.") {
		t.Errorf("no say: %q", s)
	}
}
