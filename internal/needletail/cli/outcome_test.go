package cli

import (
	"strings"
	"testing"
	"time"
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
