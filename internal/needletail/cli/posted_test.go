package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/slack/slacktest"
	"github.com/camfinc/stormo/internal/needletail/wire"
	"github.com/camfinc/stormo/pkg/engine"
)

// recording is a scripted model that keeps each request whole, and can hold one back.
type recording struct {
	scripted
	bodies chan string
	hold   func(body string)
}

func (m *recording) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(b)))
	if r.URL.Path == "/v1/chat/completions" {
		m.bodies <- string(b)
		if m.hold != nil {
			m.hold(string(b))
		}
	}
	m.scripted.ServeHTTP(w, r)
}

// A file sent to a person's DM from another conversation (a swarm thread's) is in that DM's own
// history, with its path and where it came from: the person's next message is read knowing it, not
// as an answer to the last thing said there months ago. One posted while the DM's turn runs goes in
// after it, never between its rows.
func TestServePostedElsewhere(t *testing.T) {
	const dm = "D0DMCHAN01"
	fake := slacktest.New(t)
	model := &recording{bodies: make(chan string, 64)}
	inDM, goOn := make(chan struct{}), make(chan struct{})
	model.hold = func(body string) {
		if strings.Contains(body, "HOLDTHIS") && !strings.Contains(body, "second cut") {
			select {
			case <-inDM:
			default:
				close(inDM)
				<-goOn
			}
		}
	}
	srv := httptest.NewServer(model)
	defer srv.Close()
	h := home(t, srv.URL+"/v1", srv.URL+"/v1")
	cfgPath := filepath.Join(h, "needletail.yaml")
	cfg, _ := os.ReadFile(cfgPath)
	if err := os.WriteFile(cfgPath, append(cfg, []byte("channels: [slack]\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(h, "renders", "concert.mp4")
	if err := os.MkdirAll(filepath.Dir(video), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(video, []byte("a video"), 0o644); err != nil {
		t.Fatal(err)
	}
	setenv(t, h)
	for k, v := range map[string]string{"SLACK_BOT_TOKEN": slacktest.BotToken, "SLACK_APP_TOKEN": slacktest.AppToken,
		"SLACK_ALLOWED_USERS": "U0ALLOWED1", "SLACK_HOME_CHANNEL": dm, SlackAPIEnv: fake.API()} {
		t.Setenv(k, v)
	}
	s := startServe(t)
	defer s.stop()
	fake.WaitConnected(10 * time.Second)
	conv := s.conversations()
	session := "slack-" + dm + "-dm"

	// something old is the DM's last word
	model.script(textStep("The old cover is ready."))
	fake.Send("e1", slacktest.Event{Channel: dm, ChannelType: "im", User: "U0ALLOWED1", Text: "make me a cover", TS: "1700000200.000100"})
	fake.WaitPosts(1, 15*time.Second)

	model.script(
		toolStep("v1", "send_message", map[string]any{"target": "slack", "message": "The concert video is ready.", "files": []string{video}}),
		textStep("Sent."),
	)
	if _, _, err := conv.Send(context.Background(), "chat-other", "send the video home"); err != nil {
		t.Fatal(err)
	}
	has := func(text string) func(*engine.Transcript) bool {
		return func(tr *engine.Transcript) bool { return strings.Contains(lastAssistant(tr), text) }
	}
	tr := waitTranscript(t, conv, session, 30*time.Second, has("The concert video is ready."))
	if row := lastAssistant(tr); !strings.Contains(row, video) || !strings.Contains(row, "conversation chat-other") {
		t.Fatalf("the DM does not know what was posted in it: %q", row)
	}

	// the person answers it: the turn reads it before their words
	for len(model.bodies) > 0 {
		<-model.bodies
	}
	model.script(textStep("On it."))
	fake.Send("e2", slacktest.Event{Channel: dm, ChannelType: "im", User: "U0ALLOWED1", Text: "HOLDTHIS why don't you send it yourself?", TS: "1700000300.000100"})
	body := <-model.bodies
	if at, ask := strings.Index(body, "concert.mp4"), strings.Index(body, "HOLDTHIS"); at < 0 || at > ask {
		t.Errorf("the turn does not read the post before the question (%d, %d): %s", at, ask, body)
	}

	// while that turn runs, another post: it lands and the row waits for the turn
	<-inDM
	model.script(
		toolStep("v2", "send_message", map[string]any{"target": "slack", "message": "And the second cut."}),
		textStep("Sent."), textStep("On it."),
	)
	if _, _, err := conv.Send(context.Background(), "chat-other", "the second cut too"); err != nil {
		t.Fatal(err)
	}
	if tr, _ := conv.Transcript(context.Background(), session, 0); strings.Contains(lastAssistant(tr), "second cut") {
		t.Errorf("a row went in while the DM's turn ran: %+v", tr.Messages)
	}
	close(goOn)
	tr = waitTranscript(t, conv, session, 30*time.Second, has("And the second cut."))
	if !strings.Contains(lastAssistant(tr), "And the second cut.") {
		t.Fatalf("the post made during a turn is not kept: %+v", tr.Messages)
	}
	if n := len(tr.Messages); n < 2 || tr.Messages[n-2].Content != "On it." {
		t.Errorf("rows out of order: %+v", tr.Messages)
	}

	// a message to its own conversation leaves no second copy
	model.script(
		toolStep("v3", "send_message", map[string]any{"target": "here", "message": "Here it is."}),
		textStep("Done."),
	)
	fake.Send("e3", slacktest.Event{Channel: dm, ChannelType: "im", User: "U0ALLOWED1", Text: "send it here", TS: "1700000400.000100"})
	waitTranscript(t, conv, session, 30*time.Second, has("Done."))
	time.Sleep(3 * postedRetry)
	raw, _ := os.ReadFile(filepath.Join(h, "sessions", session+".jsonl"))
	posted := 0
	for _, l := range strings.Split(string(raw), "\n") {
		var m wire.Message
		if json.Unmarshal([]byte(l), &m) == nil && m.Kind == wire.KindPosted {
			posted++
		}
	}
	if posted != 2 {
		t.Errorf("%d posted rows, want 2:\n%s", posted, raw)
	}
}

// What a post's row carries: a marked run's words never (the DM would take them in unmarked, or be
// marked by them); a screened run's keep that provenance; one a person approved goes in clean.
func TestPostedRowProvenance(t *testing.T) {
	rt := screenedOnlyRT(t)
	p := newPostedRows(rt, nil)
	for _, id := range []string{"chat-marked", "chat-screened", "chat-clean"} {
		if _, err := rt.store.Create(wire.Session{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rt.store.MarkUntrusted("chat-marked"); err != nil {
		t.Fatal(err)
	}
	if err := rt.store.MarkScreened("chat-screened", ""); err != nil {
		t.Fatal(err)
	}
	m := messaging.Posted{Session: "slack-D0DMCHAN01-dm", Direct: true, Text: "THEWORDS", Files: []string{"/shared/x/THEFILE.mp4"}}
	plain, endorsed := context.Background(), messaging.WithEndorsed(context.Background(), "ap_1")
	for _, c := range []struct {
		name, from      string
		ctx             context.Context
		words, screened bool
	}{
		{"clean", "chat-clean", plain, true, false},
		{"screened", "chat-screened", plain, true, true},
		{"marked", "chat-marked", plain, false, false},
		{"marked run", "chat-clean", messaging.WithUntrusted(plain, "read a page"), false, false},
		{"marked, approved", "chat-marked", endorsed, true, false},
		{"screened, approved", "chat-screened", endorsed, true, false},
		{"a script", "", plain, true, false},
	} {
		r := p.row(c.ctx, m, c.from)
		if r.Role != "assistant" || r.Kind != wire.KindPosted || r.Untrusted {
			t.Errorf("%s: %+v", c.name, r)
		}
		if strings.Contains(r.Content, "THEWORDS") != c.words || strings.Contains(r.Content, "THEFILE") != c.words || r.Screened != c.screened {
			t.Errorf("%s: words %v screened %v: %+v", c.name, c.words, c.screened, r)
		}
		if c.from != "" && !strings.Contains(r.Content, c.from) {
			t.Errorf("%s: does not say where from: %q", c.name, r.Content)
		}
	}
}

// Writing a screened run's row takes screened web content into the chat, as a follow-up's does, and
// never marks it; a marked run's row does neither.
func TestPostedRowOnTheChat(t *testing.T) {
	rt := screenedOnlyRT(t)
	p := newPostedRows(rt, nil)
	for _, c := range []struct {
		from, chat string
		screened   bool
	}{{"plain", "slack-D0PLAIN001-dm", false}, {"screened", "slack-D0SCREEN01-dm", true}, {"marked", "slack-D0MARKED01-dm", false}} {
		row := p.row(context.Background(), messaging.Posted{Session: c.chat, Direct: true, Text: "Ready."}, c.from)
		if err := p.write(c.chat, []wire.Message{row}); err != nil {
			t.Fatal(err)
		}
		if got := rt.store.Screened(c.chat) != ""; got != c.screened || rt.store.Untrusted(c.chat) {
			t.Errorf("from %s: screened %v (want %v), marked %v", c.from, got, c.screened, rt.store.Untrusted(c.chat))
		}
	}
}

func TestSaidAloud(t *testing.T) {
	for _, c := range []struct {
		say, text string
		with      bool
		want      string
	}{
		{"", "Ready.", false, "[as a voice note] Ready."},
		{"It's ready!", "Ready.", false, "[as a voice note] It's ready!"},
		{"It's ready!", "Ready.", true, "[as a voice note] It's ready!\nReady."},
		{"", "Ready.", true, "[as a voice note] Ready."},
	} {
		if got := messaging.SaidAloud(c.say, c.text, c.with); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}
