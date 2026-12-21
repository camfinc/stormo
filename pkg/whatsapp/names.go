package whatsapp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"regexp"
	"strings"

	"github.com/camfinc/stormo/pkg/contacts"
	"go.mau.fi/whatsmeow/types"
)

// Names is how people and groups are shown to an agent, and how what it writes is read back
// (docs/whatsapp.md, "Contact keys"). The connector keeps, routes and checks numbers; Names is only
// asked as something is given to the agent or taken from it. The zero Names shows numbers.
type Names struct {
	// Book is the owner's list; On is whether there is one (an instance without it shows numbers).
	Book *contacts.Book
	On   bool
	// Agent and Secret make the guest names: a person has another one for each agent and chat.
	Agent  string
	Secret []byte
}

// directScope is the scope of a guest name outside a group: the agent's own chat with that person.
const directScope = "direct"

var guestAlphabet = base32.NewEncoding("abcdefghjkmnpqrstuvwxyz023456789").WithPadding(base32.NoPadding)

// guest is the name of someone the list does not have, in one chat (a group's id, or directScope): a
// keyed hash of who they are, so it says nothing of their number and means no one elsewhere.
func (n Names) guest(scope, who string) string {
	h := hmac.New(sha256.New, n.Secret)
	for _, s := range []string{n.Agent, scope, who} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return contacts.GuestPrefix + guestAlphabet.EncodeToString(h.Sum(nil)[:10])
}

// Person is how the person of number (digits, with or without +) is shown in scope.
func (n Names) Person(scope, number string) string {
	number = "+" + strings.TrimPrefix(number, "+")
	if !n.On {
		return number
	}
	if k := n.Book.Key(number); k != "" {
		return k
	}
	return n.guest(scope, number)
}

// lid is how someone WhatsApp only gives a LID for is shown in scope.
func (n Names) lid(scope, user string) string { return n.guest(scope, "lid:"+user) }

// Chat is how a chat is shown (chat as Inbound.Chat has it: a group's id or +number). A group the
// list does not have keeps its id, which names no one.
func (n Names) Chat(chat string) string {
	if !n.On {
		return chat
	}
	if strings.HasSuffix(chat, "@"+types.GroupServer) {
		return orElse(n.Book.Key(chat), chat)
	}
	return n.Person(directScope, chat)
}

// Address is what an agent wrote for a chat as an address: a key's, or a guest's of users (the
// people its channel allows); anything else as written. Whether it may write there is AllowedChat's.
func (n Names) Address(written string, users []string) string {
	written = strings.TrimSpace(written)
	if !n.On {
		return written
	}
	if a := n.Book.Address(written); a != "" {
		return a
	}
	if strings.HasPrefix(written, contacts.GuestPrefix) {
		for _, u := range users {
			if n.guest(directScope, "+"+strings.TrimPrefix(u, "+")) == written {
				return u
			}
		}
	}
	return written
}

// Allowed is AllowedChat for a chat as the agent wrote it: a key, a guest's name, a number or a
// group's id. A refusal names it as written, and is the same for a key there is not and one the
// agent may not write to.
func (n Names) Allowed(p Policy, written string) (types.JID, error) {
	addr := n.Address(written, p.Users)
	jid, err := AllowedChat(p, addr)
	if err != nil && n.On {
		return types.EmptyJID, notAllowed(strings.TrimSpace(written))
	}
	return jid, err
}

var (
	// tagToken is a tag as WhatsApp (and this package's log) writes one in a text: @ and the person's
	// number or LID. The log cuts long texts, so a cut one counts too.
	tagToken = regexp.MustCompile(`@\+?\d{6,20}`)
	// namedDocument is the line of a document without a caption (its file's name).
	namedDocument = regexp.MustCompile(`^\[document\] (?:\S+|[^\n]*\.[A-Za-z0-9]{1,12})$`)
	// dateRun opens a file name's date (20261221…), which is digits as a phone number is.
	dateRun = regexp.MustCompile(`^20\d\d(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])`)
	// copyRun ends a second download's name: "report (1).pdf".
	copyRun = regexp.MustCompile(`\s*\(\d{1,2}$`)
	// extRun is a file's extension, one that is or opens with digits too (.7z, .001).
	extRun   = regexp.MustCompile(`\.(?:[A-Za-z0-9]*[A-Za-z][A-Za-z0-9]*|\d{3})$`)
	digitRun = regexp.MustCompile(`\d+`)
	// numberRun is digits that may be a phone number, written with its separators or not.
	numberRun = regexp.MustCompile(`\+?\d[\d\s().-]{5,}\d`)
	// addressRun is a phone number, JID or LID in WhatsApp's own errors (a signal address has no
	// server: 2440…_1:12).
	addressRun = regexp.MustCompile(`\+?\d{7,}(?:[._:]\d+)*(?:@[a-z.]+)?`)
	jidInText  = regexp.MustCompile(`\d{5,}(?:[._:]\d+)*@(?:s\.whatsapp\.net|c\.us|lid|hosted(?:\.lid)?)`)
)

// tags is text with each tag in it written as the person is shown in scope. pn is a LID's number
// ("" when the account does not know it).
func (n Names) tags(scope, text string, pn func(lid string) string) string {
	if !n.On {
		return text
	}
	return tagToken.ReplaceAllStringFunc(text, func(m string) string {
		id := m[1:]
		if number := strings.TrimPrefix(id, "+"); number != id {
			return "@" + n.Person(scope, number)
		}
		// a bare id is a number or a LID: the account's own map tells, then the list, else a number's
		// length does (a LID has 14 digits or more)
		if pn != nil {
			if number := pn(id); number != "" {
				return "@" + n.Person(scope, number)
			}
		}
		if len(id) >= 14 && n.Book.Key(id) == "" {
			return "@" + n.lid(scope, id)
		}
		return "@" + n.Person(scope, id)
	})
}

// Name is a person's or a group's own name as it may be shown: what they chose to be called is
// theirs, so a number in it is left out, and nothing in it can pass for the key that follows it.
func (n Names) Name(name string) string {
	if !n.On {
		return name
	}
	name = numberRun.ReplaceAllStringFunc(jidInText.ReplaceAllString(name, "…"), func(m string) string {
		if m[0] == '+' || digitsIn(m) >= 9 || digitsIn(m) == len(m) || n.Book.Key(digits(m)) != "" {
			return "…"
		}
		return m // a date, not a phone number
	})
	return strings.Join(strings.Fields(strings.NewReplacer("(", " ", ")", " ", "[", " ", "]", " ").Replace(name)), " ")
}

func digitsIn(s string) int { return len(digits(s)) }

// digits is s's digits alone.
func digits(s string) string {
	return strings.Map(func(c rune) rune {
		if c < '0' || c > '9' {
			return -1
		}
		return c
	}, s)
}

// file is a file's name as it may be shown: someone of the list goes by their key, and a number is
// left out when it is written as one (+, or 10 to 12 digits in groups), is an address, or has the 11
// or 12 digits of a number with its country code; other digits are dates and ids.
func (n Names) file(name string) string {
	if !n.On {
		return name
	}
	name = jidInText.ReplaceAllString(name, "…")
	ext := extRun.FindString(name)
	return numberRun.ReplaceAllStringFunc(strings.TrimSuffix(name, ext), func(m string) string {
		tail := copyRun.FindString(m) // the run ends at its last digit, before the ")"
		number := digits(strings.TrimSuffix(m, tail))
		if k := n.Book.Key(number); k != "" {
			return k + tail
		}
		if m[0] == '+' || strings.ContainsAny(strings.TrimSuffix(m, tail), " -.()\t") && len(number) >= 10 && len(number) <= 12 && !dateRun.MatchString(number) {
			return "…" + tail
		}
		return digitRun.ReplaceAllStringFunc(m, func(d string) string {
			if k := n.Book.Key(d); k != "" {
				return k
			}
			if len(d) >= 11 && len(d) <= 12 && !dateRun.MatchString(d) {
				return "…"
			}
			return d
		})
	}) + ext
}

// text is a message's text as it may be shown (tags): one the connector wrote for a document without
// a caption is the file's name.
func (n Names) text(scope, text string, pn func(lid string) string) string {
	if namedDocument.MatchString(text) {
		text = n.file(text)
	}
	return n.tags(scope, text, pn)
}

// Who is a person as a line shows them: their name, then who they are.
func (n Names) Who(scope, name, number string) string {
	name = orElse(n.Name(name), "someone")
	if number == "" {
		return name
	}
	return name + " (" + n.Person(scope, number) + ")"
}

// Requester is who asked, for a turn that answers them later: chat is the origin's (its JID).
func (n Names) Requester(chat, name, number string) string {
	scope := directScope
	if strings.HasSuffix(chat, "@"+types.GroupServer) {
		scope = chat
	}
	return n.Who(scope, name, number)
}

// Plain is a message of WhatsApp's own (an error) without the addresses it may hold.
func (n Names) Plain(s string) string {
	if !n.On {
		return s
	}
	return addressRun.ReplaceAllString(jidInText.ReplaceAllString(s, "(their address)"), "(their address)")
}

type namesKey struct{}

// WithNames has everything the connector does under ctx show people as n does: one list for a whole
// turn or call, however the file changes meanwhile.
func WithNames(ctx context.Context, n Names) context.Context {
	return context.WithValue(ctx, namesKey{}, n)
}

// namesOf is ctx's names, else the current ones.
func (c *Connector) namesOf(ctx context.Context) Names {
	if n, ok := ctx.Value(namesKey{}).(Names); ok {
		return n
	}
	return c.shown()
}
