package whatsapp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

var (
	annPN  = types.NewJID("15550001111", types.DefaultUserServer)
	annLID = types.NewJID("200000000000001", types.HiddenUserServer)
	bobPN  = types.NewJID("15550002222", types.DefaultUserServer)
	bobLID = types.NewJID("200000000000002", types.HiddenUserServer)
)

func TestMentionJID(t *testing.T) {
	// a group addressed by phone number: the mention is the number
	pn := []types.GroupParticipant{{JID: annPN, LID: annLID}, {JID: bobPN}}
	if j, ok := mentionJID(pn, "15550001111", types.EmptyJID); !ok || j != annPN {
		t.Errorf("by number: %v %v", j, ok)
	}
	// a LID group that still shows the number: the mention is the LID
	lid := []types.GroupParticipant{{JID: annLID, PhoneNumber: annPN, LID: annLID}, {JID: bobLID, LID: bobLID}}
	if j, ok := mentionJID(lid, "15550001111", types.EmptyJID); !ok || j != annLID {
		t.Errorf("LID group, number shown: %v %v", j, ok)
	}
	// a LID group hiding the number: found through the account's own number-to-LID map
	if j, ok := mentionJID(lid, "15550002222", bobLID); !ok || j != bobLID {
		t.Errorf("LID group, number hidden: %v %v", j, ok)
	}
	if _, ok := mentionJID(lid, "15550002222", types.EmptyJID); ok {
		t.Error("a hidden number matched without its LID")
	}
	if _, ok := mentionJID(pn, "1555000111", types.EmptyJID); ok {
		t.Error("a prefix of a member's number matched")
	}
}

func TestTagged(t *testing.T) {
	tags := []tag{{Number: "+15550001111", JID: annLID}, {Number: "+15550002222", JID: bobPN}}
	sent, shown := tagged("Hola @+15550001111 y @15550002222, ¿qué pasó?", tags)
	if sent != "Hola @200000000000001 y @15550002222, ¿qué pasó?" {
		t.Errorf("sent = %q", sent)
	}
	if shown != "Hola @+15550001111 y @+15550002222, ¿qué pasó?" {
		t.Errorf("shown = %q", shown)
	}
	// a tag the text does not write goes at its end
	sent, shown = tagged("Revisen esto", tags[:1])
	if sent != "Revisen esto @200000000000001" || shown != "Revisen esto @+15550001111" {
		t.Errorf("appended: %q / %q", sent, shown)
	}
	// a longer number that starts with a tag's digits is left alone
	if sent, _ = tagged("@+155500011119 no", tags[:1]); sent != "@+155500011119 no @200000000000001" {
		t.Errorf("prefix rewritten: %q", sent)
	}
}

func TestSendTagging(t *testing.T) {
	c := open(t, Policy{Enabled: true, Groups: []string{group.String()}}, func(context.Context, string, string) (string, error) { return "", nil })
	c.connected = func() bool { return true }
	c.participants = func(_ context.Context, chat types.JID) ([]types.GroupParticipant, error) {
		if chat != group {
			t.Errorf("members of %v", chat)
		}
		return []types.GroupParticipant{{JID: annLID, PhoneNumber: annPN, LID: annLID}, {JID: bobLID, LID: bobLID}}, nil
	}
	c.lidFor = func(_ context.Context, pn types.JID) types.JID {
		if pn == bobPN {
			return bobLID
		}
		return types.EmptyJID
	}
	var sent []*waE2E.Message
	c.send = func(_ context.Context, _ types.JID, m *waE2E.Message) (types.MessageID, error) {
		sent = append(sent, m)
		return "out-1", nil
	}
	ctx := context.Background()

	ids, err := c.SendTagging(ctx, group, "🚩 @+15550001111 @+15550002222 ¿cuándo publican?", []string{"+15550001111", "15550002222"})
	if err != nil || len(ids) != 1 || len(sent) != 1 {
		t.Fatalf("ids=%v err=%v sent=%d", ids, err, len(sent))
	}
	x := sent[0].GetExtendedTextMessage()
	if x.GetText() != "🚩 @200000000000001 @200000000000002 ¿cuándo publican?" {
		t.Errorf("text = %q", x.GetText())
	}
	if m := x.GetContextInfo().GetMentionedJID(); !slices.Equal(m, []string{annLID.String(), bobLID.String()}) {
		t.Errorf("mentioned = %v", m)
	}
	// the chat's log keeps the numbers as written, for the agent's next read of the chat
	lines, _, err := c.Recent(ctx, group, time.Hour, 10)
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0].Text, "@+15550001111 @+15550002222") {
		t.Errorf("log = %+v %v", lines, err)
	}

	// someone outside the group: nothing goes
	if _, err := c.SendTagging(ctx, group, "hola", []string{"+15559999999"}); !errors.Is(err, ErrNotTagged) || len(sent) != 1 {
		t.Errorf("outsider: %v, sent %d", err, len(sent))
	}
	// a direct chat has no one to tag
	if _, err := c.SendTagging(ctx, annPN, "hola", []string{"+15550001111"}); !errors.Is(err, ErrNotTagged) {
		t.Errorf("direct chat: %v", err)
	}
	if _, err := c.SendTagging(ctx, group, "hola", []string{"ann"}); !errors.Is(err, ErrNotTagged) {
		t.Errorf("not a number: %v", err)
	}
	if _, err := c.SendTagging(ctx, group, strings.Repeat("x", maxTaggedRunes+1), []string{"+15550001111"}); err == nil {
		t.Error("an over-long tagged message was sent")
	}
}
