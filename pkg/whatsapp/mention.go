package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/camfinc/stormo/pkg/contacts"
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

// tag is one person tagged in a group message: Number (+ and digits; "" when WhatsApp gives only
// their LID), As the agent wrote them (a contact key or a guest's name, else ""), and the JID the
// group addresses them by (their phone number or their LID).
type tag struct {
	Number string
	As     string
	JID    types.JID
}

// ref is the tag as the chat's log keeps it, without the @: their number, else their LID.
func (t tag) ref() string { return orElse(t.Number, t.JID.User) }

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
// @+number, @number or @<the name the agent wrote them by> (after the text when it does not), and as
// kept in the chat's log (the numbers). One pass over the text as written, the longest name that
// fits first, so what a tag became is never read as another.
func tagged(text string, tags []tag) (sent, shown string) {
	type form struct {
		as  string
		tag int
	}
	var forms []form
	for i, t := range tags {
		if d := strings.TrimPrefix(t.Number, "+"); d != "" {
			forms = append(forms, form{"+" + d, i}, form{d, i})
		}
		if t.As != "" {
			forms = append(forms, form{t.As, i})
		}
	}
	var out, log strings.Builder
	written := make([]bool, len(tags))
	for i := 0; i < len(text); {
		best := form{tag: -1}
		if text[i] == '@' {
			for _, f := range forms {
				if len(f.as) > len(best.as) && tagAt(text, i, f.as) {
					best = f
				}
			}
		}
		if best.tag < 0 {
			out.WriteByte(text[i])
			log.WriteByte(text[i])
			i++
			continue
		}
		t := tags[best.tag]
		out.WriteString("@" + t.JID.User)
		log.WriteString("@" + t.ref())
		written[best.tag] = true
		i += 1 + len(best.as)
	}
	for i, t := range tags {
		if !written[i] {
			out.WriteString(" @" + t.JID.User)
			log.WriteString(" @" + t.ref())
		}
	}
	return out.String(), log.String()
}

// tagAt: the @ at text[i] tags name. A name counts only whole: not inside an address, nor the start
// of a longer word or key. A number counts wherever its @ is, up to its last digit.
func tagAt(text string, i int, name string) bool {
	rest, ok := strings.CutPrefix(text[i+1:], name)
	if !ok {
		return false
	}
	if name[0] == '+' || isDigit(name[0]) {
		return rest == "" || !wordByte(rest[0]) || rest[0] >= 0x80
	}
	return (i == 0 || !wordByte(text[i-1])) && endsWord(rest)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// wordByte: c is part of a word (any byte of a letter outside ASCII is).
func wordByte(c byte) bool {
	return c >= 0x80 || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// endsWord: a name ends where rest begins: at no letter or digit, nor at a dash or dot one follows.
func endsWord(rest string) bool {
	if rest == "" {
		return true
	}
	if rest[0] == '-' || rest[0] == '.' {
		return len(rest) == 1 || !wordByte(rest[1])
	}
	return !wordByte(rest[0])
}

// SendTagging posts text to a group chat like Send, tagging people: each of who (a contact key, a
// guest's name in that group, or + and digits) becomes a mention, written where the text has it after
// an @ (or after the text when it does not), so they are notified. Everyone must be a member of the
// group: otherwise nothing is sent (ErrNotTagged). One message, up to maxTaggedRunes.
func (c *Connector) SendTagging(ctx context.Context, chat types.JID, text string, who []string) ([]types.MessageID, error) {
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
	names := c.namesOf(ctx)
	// one answer for whoever cannot be tagged: a key there is not, or someone who is not there
	refused := func(w string) error {
		return fmt.Errorf("%w: %q is not a member of that group (a contact key, or + country code and number)", ErrNotTagged, w)
	}
	var tags []tag
	for _, w := range who {
		w = strings.TrimPrefix(strings.TrimSpace(w), "@")
		if names.On && strings.HasPrefix(w, contacts.GuestPrefix) {
			t, ok := c.guestTag(ctx, names, chat.ToNonAD().String(), ps, w)
			if !ok {
				return nil, refused(w)
			}
			tags = append(tags, t)
			continue
		}
		as := ""
		digits := strings.TrimPrefix(w, "+")
		if a := names.Address(w, nil); a != w {
			as, digits = w, strings.TrimPrefix(a, "+")
		}
		if !phoneDigits.MatchString(digits) {
			return nil, refused(w)
		}
		lid := types.EmptyJID
		if c.lidFor != nil {
			lid = c.lidFor(ctx, types.NewJID(digits, types.DefaultUserServer))
		}
		j, ok := mentionJID(ps, digits, lid)
		if !ok {
			return nil, refused(w)
		}
		tags = append(tags, tag{Number: "+" + digits, As: as, JID: j})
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

// guestTag is the member of a group (ps) the agent was shown there as the guest name w.
func (c *Connector) guestTag(ctx context.Context, n Names, scope string, ps []types.GroupParticipant, w string) (tag, bool) {
	for _, p := range ps {
		number, lid := "", ""
		for _, j := range []types.JID{p.PhoneNumber, p.JID, p.LID} {
			switch {
			case j.Server == types.DefaultUserServer && number == "":
				number = j.User
			case j.Server == types.HiddenUserServer && lid == "":
				lid = j.User
			}
		}
		if number == "" && lid != "" {
			number = c.pnFor(ctx, lid)
		}
		switch {
		case number != "" && n.guest(scope, "+"+number) == w:
			return tag{Number: "+" + number, As: w, JID: p.JID.ToNonAD()}, true
		case lid != "" && n.lid(scope, lid) == w:
			return tag{As: w, JID: p.JID.ToNonAD()}, true
		}
	}
	return tag{}, false
}
