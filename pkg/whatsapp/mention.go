package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// maxTaggedRunes is the longest message SendTagging posts: one part, so every tag is in the message
// that carries the mentions.
const maxTaggedRunes = 3500

// ErrNotTagged: a number to tag is not a member of the group (or the chat is not a group); nothing
// was sent.
var ErrNotTagged = errors.New("whatsapp: cannot tag")

// tag is one person tagged in a group message: Number as the agent wrote it (+ and digits), and the
// JID the group addresses them by (their phone number or their LID).
type tag struct {
	Number string
	JID    types.JID
}

// mentionJID is the member of a group (ps) whose phone number is digits, or whose LID is lid (the
// account's own map of numbers to LIDs, for a member WhatsApp shows only by LID): their JID as the
// group addresses them, the form a mention must take there.
func mentionJID(ps []types.GroupParticipant, digits string, lid types.JID) (types.JID, bool) {
	for _, p := range ps {
		for _, j := range []types.JID{p.PhoneNumber, p.JID} {
			if j.Server == types.DefaultUserServer && j.User == digits {
				return p.JID.ToNonAD(), true
			}
		}
		if lid.User != "" {
			for _, j := range []types.JID{p.LID, p.JID} {
				if j.Server == types.HiddenUserServer && j.User == lid.User {
					return p.JID.ToNonAD(), true
				}
			}
		}
	}
	return types.EmptyJID, false
}

// tagged is text as sent, with each tag written @<their id in the group> where the text writes
// @+number or @number (after the text when it does not), and as shown in the chat's log (the numbers
// as the agent wrote them).
func tagged(text string, tags []tag) (sent, shown string) {
	sent, shown = text, text
	for _, t := range tags {
		digits := strings.TrimPrefix(t.Number, "+")
		re := regexp.MustCompile(`@\+?` + regexp.QuoteMeta(digits) + `\b`)
		if !re.MatchString(sent) {
			sent += " @" + t.JID.User
			shown += " @+" + digits
			continue
		}
		sent = re.ReplaceAllLiteralString(sent, "@"+t.JID.User)
		shown = re.ReplaceAllLiteralString(shown, "@+"+digits)
	}
	return sent, shown
}

// SendTagging posts text to a group chat like Send, tagging people: each of numbers (+ and digits)
// becomes a mention, written where the text has @+number (or after the text when it does not), so
// they are notified. Every number must be a member of the group: otherwise nothing is sent
// (ErrNotTagged). One message, up to maxTaggedRunes.
func (c *Connector) SendTagging(ctx context.Context, chat types.JID, text string, numbers []string) ([]types.MessageID, error) {
	if !c.connected() {
		return nil, ErrNotConnected
	}
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("whatsapp: empty message")
	}
	if chat.Server != types.GroupServer {
		return nil, fmt.Errorf("%w: tags are for a group chat", ErrNotTagged)
	}
	ps, err := c.participants(ctx, chat.ToNonAD())
	if err != nil {
		return nil, fmt.Errorf("whatsapp: the group's members: %w", err)
	}
	var tags []tag
	for _, n := range numbers {
		digits := strings.TrimPrefix(strings.TrimSpace(n), "+")
		if !phoneDigits.MatchString(digits) {
			return nil, fmt.Errorf("%w: %q is not a phone number (+country code and number)", ErrNotTagged, n)
		}
		lid := types.EmptyJID
		if c.lidFor != nil {
			lid = c.lidFor(ctx, types.NewJID(digits, types.DefaultUserServer))
		}
		j, ok := mentionJID(ps, digits, lid)
		if !ok {
			return nil, fmt.Errorf("%w: +%s is not a member of that group", ErrNotTagged, digits)
		}
		tags = append(tags, tag{Number: "+" + digits, JID: j})
	}
	sent, shown := tagged(text, tags)
	if len([]rune(sent)) > maxTaggedRunes {
		return nil, fmt.Errorf("whatsapp: a message with tags is one part, up to %d characters", maxTaggedRunes)
	}
	mentioned := make([]string, len(tags))
	for i, t := range tags {
		mentioned[i] = t.JID.String()
	}
	m := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(sent),
		ContextInfo: &waE2E.ContextInfo{MentionedJID: mentioned}}}
	c.lane.Lock()
	defer c.lane.Unlock()
	id, err := c.send(ctx, chat, m)
	if err != nil {
		return nil, err
	}
	_, _ = c.db.ExecContext(ctx, `INSERT OR REPLACE INTO stormo_sent(id,chat,excerpt,at) VALUES (?,?,?,?)`, id, chat.ToNonAD().String(), clean(shown, 200), time.Now().Unix())
	c.log(ctx, logKey(chat), Line{ID: string(id), At: time.Now(), Mine: true, Text: shown})
	return []types.MessageID{id}, nil
}

// phoneDigits is a phone number without its +: country code and number.
var phoneDigits = regexp.MustCompile(`^[1-9][0-9]{6,14}$`)
