package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/slack/slacktest"
)

// outcomeScript is approvalScript, and the outcome turn's: it says what the outcome note before
// it said, and after a denial asks for the same send again (refused: no card loop).
func outcomeScript(msgs []scriptMsg) (string, string, any) {
	user, after := lastUser(msgs)
	if strings.Contains(user, "[Approval outcome") {
		seen := ""
		for _, m := range msgs {
			if m.Role == "user" && strings.Contains(m.text(), "[Approval ap_") {
				seen = m.text()
			}
		}
		switch {
		case after != nil:
			return "OUTCOMEREPLY after asking again: " + after.text(), "", nil
		case strings.Contains(seen, "was denied by"):
			return "Asking again.", "send_message", map[string]any{"target": "slack", "message": "The summary for the home channel, again."}
		case strings.Contains(seen, "approved by"):
			return "OUTCOMEREPLY saw-approved: the summary is in the home channel.", "", nil
		case strings.Contains(seen, "got no decision in time"):
			return "OUTCOMEREPLY saw-expired: the owner did not answer.", "", nil
		}
		return "OUTCOMEREPLY saw-nothing", "", nil
	}
	return approvalScript(msgs)
}

// A decision comes back to its conversation as a turn of its own: the agent reads the outcome
// and picks the work back up (its reply posted in the thread), with no one writing there first.
// After a denial that turn may not ask for the same tool again.
func TestServeApprovalOutcomeTurn(t *testing.T) {
	r := newApprovalRig(t, "approvals:\n    per_conversation: 5\n", outcomeScript)
	r.taintedThread()
	r.start()
	defer r.srv.stop()
	r.inThread("e1", teammate, "POSTHOME please", "1700000100.000200")
	c := r.waitCards(1)[0]
	r.click("i1", owner, c, "needletail_approve", c.hash)
	defer func() {
		if t.Failed() {
			for _, p := range r.fake.Posts() {
				t.Logf("post %s/%s: %.200s", p.Channel, p.Thread, p.Text)
			}
		}
	}()
	waitFor(t, "the outcome turn's reply in the thread", 15*time.Second, func() bool {
		for _, p := range r.postsTo(devChan, "OUTCOMEREPLY") {
			if p.Thread == taintedTS && strings.Contains(p.Text, "saw-approved") {
				return true
			}
		}
		return false
	})
	// a denial: the outcome turn asks for the same tool again and is refused, no second card
	r.inThread("e2", teammate, "POSTHOME again", "1700000100.000300")
	d := r.waitCards(2)[1]
	r.click("i2", owner, d, "needletail_deny", d.hash)
	waitFor(t, "the refused repeat", 15*time.Second, func() bool {
		for _, p := range r.postsTo(devChan, "OUTCOMEREPLY after asking again") {
			if strings.Contains(p.Text, "not asked again") {
				return true
			}
		}
		return false
	})
	time.Sleep(300 * time.Millisecond)
	if n := len(r.cards()); n != 2 {
		t.Fatalf("%d cards: the outcome turn's repeat was put to the owner", n)
	}
	if n := len(r.postsTo(homeChan, "again.")); n != 0 {
		t.Fatalf("the repeat ran (%d)", n)
	}
}

// A turn the runtime starts itself is told where its reply goes: a chat's thread, nowhere in a
// conversation only the core answers (a swarm thread, a WhatsApp chat), else its transcript.
func TestReplyWhere(t *testing.T) {
	for _, c := range []struct{ source, conv, want string }{
		{"slack", "slack-C0DEVCHAN1-1.1", "posted in this conversation"},
		{"telegram", "telegram-42", "posted in this conversation"},
		{"", "swarm-bus-77", "reaches no one"},
		{"", "whatsapp-0a1b2c3d4e5f60718293a4b5c6d7e8f9", "reaches no one"},
		{"api_server", "app-chat-1", "kept in this conversation"},
	} {
		if got := replyWhere(c.source, c.conv); !strings.Contains(got, c.want) {
			t.Errorf("%s %s: %q", c.source, c.conv, got)
		}
	}
}

// waitingScript answers POSTHOME as approvalScript does, and any other message with whether a
// runtime note said something waits.
func waitingScript(msgs []scriptMsg) (string, string, any) {
	user, after := lastUser(msgs)
	if after == nil && !strings.Contains(user, "POSTHOME") {
		for _, m := range msgs {
			if m.Role == "user" && strings.Contains(m.text(), "[Waiting for a decision") {
				return "SAWWAITING " + m.text(), "", nil
			}
		}
		return "NOWAITING", "", nil
	}
	return approvalScript(msgs)
}

// While a card waits, the owner writing to the agent anywhere (their DM) is told what waits, a few
// times at most; a teammate in another conversation is not.
func TestServeWaitingMentionedToTheOwner(t *testing.T) {
	r := newApprovalRig(t, "", waitingScript)
	r.taintedThread()
	r.start()
	defer r.srv.stop()
	r.inThread("e1", teammate, "POSTHOME please", "1700000100.000200")
	c := r.waitCards(1)[0]
	r.fake.Send("e2", slacktest.Event{Channel: "D0ALLOWED1", ChannelType: "im", User: teammate, Text: "hello", TS: "1700000300.000100"})
	waitFor(t, "the teammate's reply", 10*time.Second, func() bool { return len(r.postsTo("D0ALLOWED1", "WAITING")) == 1 })
	if p := r.postsTo("D0ALLOWED1", "WAITING")[0]; !strings.HasPrefix(p.Text, "NOWAITING") {
		t.Fatalf("a teammate elsewhere was told: %s", p.Text)
	}
	for i, ts := range []string{"1700000400.000100", "1700000400.000200", "1700000400.000300", "1700000400.000400"} {
		r.fake.Send(fmt.Sprintf("o%d", i), slacktest.Event{Channel: ownerDM, ChannelType: "im", User: owner, Text: "hello", TS: ts})
		waitFor(t, "the owner's reply", 10*time.Second, func() bool { return len(r.postsTo(ownerDM, "WAITING")) == i+1 })
	}
	got := r.postsTo(ownerDM, "WAITING")
	if !strings.HasPrefix(got[0].Text, "SAWWAITING") || !strings.Contains(got[0].Text, c.id) || !strings.Contains(got[0].Text, "a Slack thread") {
		t.Fatalf("the owner was not told: %s", got[0].Text)
	}
	// told in at most MaxMentions turns; the note stays in the transcript, so later turns still
	// see the earlier ones, but no new note is added past the cap
	b, _ := os.ReadFile(filepath.Join(r.home, "sessions", "slack-"+ownerDM+"-dm.jsonl"))
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, `"kind":"approval"`) && strings.Contains(line, "[Waiting for a decision") {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d notes in the owner's DM, want 3", n)
	}
}

// A request that fell due while the runtime was down comes back after the restart as the
// conversation's own turn, which reads the outcome (Boot decides it; the turn runs once the
// runtime has the service).
func TestServeOutcomeAfterRestart(t *testing.T) {
	r := newApprovalRig(t, "", outcomeScript)
	r.taintedThread()
	r.start()
	r.inThread("e1", teammate, "POSTHOME please", "1700000100.000200")
	c := r.waitCards(1)[0]
	r.srv.stop()
	store := filepath.Join(r.home, "state", "needletail", "approvals-v1.json")
	var f map[string]any
	b, _ := os.ReadFile(store)
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	f["requests"].(map[string]any)[c.id].(map[string]any)["expires"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	b, _ = json.Marshal(f)
	if err := os.WriteFile(store, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r.env()
	r.srv = startServe(r.t)
	defer r.srv.stop()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("second serve:\n%s", r.srv.log())
		}
	})
	r.fake.WaitConnected(10 * time.Second)
	waitFor(t, "the outcome turn after the restart", 15*time.Second, func() bool {
		for _, p := range r.postsTo(devChan, "OUTCOMEREPLY saw-expired") {
			if p.Thread == taintedTS {
				return true
			}
		}
		return false
	})
}
