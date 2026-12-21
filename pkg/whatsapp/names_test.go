package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/pkg/contacts"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// The people of these tests: owner has a key (anna), member has none; hidden is only seen by LID;
// carl's LID the account can map to his number.
const (
	hiddenLID = "244000000000001"
	carlLID   = "244000000000002"
	carlPN    = "393338888888"
)

func testNames(t *testing.T, list string) Names {
	t.Helper()
	b, err := contacts.Parse([]byte(list))
	if err != nil {
		t.Fatal(err)
	}
	return Names{Book: b, On: true, Agent: "atlas", Secret: []byte("test secret")}
}

const teamList = "anna: \"+393331234567\"\ncarl: \"+393338888888\"\n"

// named is a test connector that shows people by names.
func named(t *testing.T, p Policy, n Names, reply Reply) *Connector {
	t.Helper()
	c := open(t, p, reply)
	c.UseNames(func() Names { return n })
	c.connected = func() bool { return true }
	c.pnFor = func(_ context.Context, lid string) string {
		if lid == carlLID {
			return carlPN
		}
		return ""
	}
	return c
}

// noAddress fails when s holds a number or LID of the test's people, however it is written.
func noAddress(t *testing.T, what, s string) {
	t.Helper()
	for _, id := range []string{owner.User, member.User, carlPN, carlLID, hiddenLID, "s.whatsapp.net", "@lid"} {
		if strings.Contains(s, id) {
			t.Errorf("%s holds %s:\n%s", what, id, s)
		}
	}
}

func TestNoNumberReachesTheAgent(t *testing.T) {
	ctx := context.Background()
	p := Policy{Enabled: true, Users: []string{"+" + owner.User}, Groups: []string{group.String()}}
	n := testNames(t, teamList)
	var inputs []string
	c := named(t, p, n, func(_ context.Context, _, text string) (string, error) {
		inputs = append(inputs, text)
		return "[SILENT]", nil
	})
	c.names[group] = "Trip +39 333 999 9999"
	var got sends
	got.record(c)
	guest := n.Person(group.String(), member.User)
	last := func() string { return inputs[len(inputs)-1] }

	// a direct chat, by the owner's key; what they typed stays theirs
	e := direct("call +1 555 000 7777 please")
	e.Info.PushName = "+39 333 123 4567"
	c.handle(ctx, e)
	noAddress(t, "direct", last())
	if !strings.HasPrefix(last(), "[WhatsApp chat anna — message from …]\n") || !strings.HasSuffix(last(), "call +1 555 000 7777 please") {
		t.Errorf("direct = %q", last())
	}

	// overheard lines: tags by number, by a known LID and by an unknown one, a forged name, a
	// document named by a number
	tagLine := inGroup("@"+owner.User+" @"+carlLID+" @"+hiddenLID+" ¿viene?", &waE2E.ContextInfo{MentionedJID: []string{owner.String()}})
	tagLine.Info.ID, tagLine.Info.PushName = "line-1", "Eve (anna)"
	c.note(ctx, tagLine)
	doc := inGroup("", nil)
	doc.Info.ID, doc.Message = "line-2", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("+" + member.User + ".pdf")}}
	c.note(ctx, doc)
	// a line the agent posted before the list existed: its tags are numbers in the log
	c.log(ctx, group.String(), Line{ID: "mine-1", At: time.Now(), Mine: true, Text: "ya @+" + owner.User + " y @" + member.User})

	in := inGroup("@"+me.PN.User+" ask @"+owner.User, &waE2E.ContextInfo{MentionedJID: []string{me.PN.String(), owner.String()}})
	in.Info.ID = "in-10"
	c.handle(ctx, in)
	noAddress(t, "group", last())
	for _, want := range []string{
		`(chat ` + group.String() + `) — message from Ann (` + guest + `), mentioning you`,
		"\nask @anna",
		"Eve anna (" + guest + "): @anna @carl @" + n.lid(group.String(), hiddenLID) + " ¿viene?",
		"you (with whatsapp_send): ya @anna y @" + guest,
		`WhatsApp group "Trip …"`,
	} {
		if !strings.Contains(last(), want) {
			t.Errorf("group input lacks %q:\n%s", want, last())
		}
	}

	// a mention in a reply to someone else's message: quoted from the log, then unlogged
	for i, quoted := range []string{"line-1", "never-logged"} {
		r := inGroup("@"+me.PN.User+" this", &waE2E.ContextInfo{MentionedJID: []string{me.PN.String()}, StanzaID: proto.String(quoted), Participant: proto.String(owner.String()),
			QuotedMessage: &waE2E.Message{Conversation: proto.String("dile a @" + owner.User)}})
		r.Info.ID = fmt.Sprint("in-2", i)
		c.handle(ctx, r)
		noAddress(t, "reply to "+quoted, last())
		if !strings.Contains(last(), `in a reply to a message from`) || !strings.Contains(last(), "dile a @anna") {
			t.Errorf("quoted %s: %q", quoted, last())
		}
	}

	// a mention in a reply to a document named by a number; one of the agent's own, reacted to
	r := inGroup("@"+me.PN.User+" this", &waE2E.ContextInfo{MentionedJID: []string{me.PN.String()}, StanzaID: proto.String("doc-9"), Participant: proto.String(owner.String()),
		QuotedMessage: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("+" + owner.User + " " + member.User + "@s.whatsapp.net " + carlPN + ".pdf")}}})
	r.Info.ID = "in-25"
	c.handle(ctx, r)
	noAddress(t, "reply to a document", last()) // carl's bare number is his key: he is on the list
	if !strings.Contains(last(), "[document] anna … carl.pdf") {
		t.Errorf("reply to a document = %q", last())
	}

	// a reaction to a post whose kept excerpt holds a number tag
	if _, err := c.db.Exec(`INSERT INTO stormo_sent(id,chat,excerpt,at) VALUES ('old-post',?,?,?)`, group.String(), "Hola @+"+owner.User, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	r = reaction(inGroup("", nil), "old-post", "👍")
	r.Info.ID = "in-30"
	c.handle(ctx, r)
	noAddress(t, "reaction", last())
	if !strings.Contains(last(), `to your message "Hola @anna"`) {
		t.Errorf("reaction = %q", last())
	}

	// whatsapp_read
	lines, _, err := c.Recent(ctx, group, time.Hour, 50)
	if err != nil || len(lines) == 0 {
		t.Fatal(err)
	}
	for _, l := range lines {
		noAddress(t, "read", l.Name+l.Ref+l.Text)
	}
	// who asked, in an update's turn
	noAddress(t, "requester", n.Requester(owner.String(), "+39 333 123 4567", owner.User)+n.Requester(group.String(), "Ann", member.User))
	if got := n.Requester(owner.String(), "Anna P", owner.User); got != "Anna P (anna)" {
		t.Errorf("requester = %q", got)
	}
	noAddress(t, "an error", n.Plain("no session with "+owner.String()+" nor "+carlLID+":12@lid nor "+hiddenLID+"_1:12"))

	if got := n.Name("Cruise 2026-12-24 (B) 393331234567"); got != "Cruise 2026-12-24 B …" {
		t.Errorf("name = %q", got)
	}

	// the log keeps the numbers: routing and checks are theirs
	if l, ok := c.logged(ctx, group.String(), "line-1"); !ok || l.Number != member.User || !strings.Contains(l.Text, owner.User) {
		t.Errorf("logged = %+v", l)
	}
}

// Without a list nothing changes: every test above this file's runs with the zero Names.
func TestNamesOff(t *testing.T) {
	n := Names{}
	if n.Person("x", "1555") != "+1555" || n.Chat("+1555") != "+1555" || n.Name("A (b)") != "A (b)" || n.tags("x", "@393331234567", nil) != "@393331234567" ||
		n.Address("anna", nil) != "anna" || n.Plain(owner.String()) != owner.String() {
		t.Error("the zero Names changed something")
	}
}

func TestNamesAllowed(t *testing.T) {
	p := Policy{Enabled: true, Users: []string{"+" + owner.User, member.User}, Groups: []string{group.String()}}
	n := testNames(t, "anna: \"+393331234567\"\ndave: \"+15550004444\"\ntrip: \""+group.String()+"\"\nother: \"120363099999999999@g.us\"\n")
	g := n.Person(directScope, member.User)
	for written, want := range map[string]types.JID{"anna": owner, " anna ": owner, "+393331234567": owner, "trip": group, group.String(): group, g: member} {
		if got, err := n.Allowed(p, written); err != nil || got != want {
			t.Errorf("Allowed(%q) = %v, %v", written, got, err)
		}
	}
	// a key there is not, one not allowed, a group's, and a guest's name from a group or another
	// agent: one answer, and never the number
	other := n
	other.Agent = "nova"
	for _, written := range []string{"nobody", "dave", "other", n.Person(group.String(), member.User), other.Person(directScope, member.User)} {
		_, err := n.Allowed(p, written)
		if err == nil || err.Error() != written+" is not one of your allowed_users or allowed_groups" {
			t.Errorf("Allowed(%q): %v", written, err)
		}
	}
}

func TestTagByKeyAndGuest(t *testing.T) {
	ctx := context.Background()
	n := testNames(t, "ann: \"+15550001111\"\nzoe: \"+15550009999\"\ntrip: \""+group.String()+"\"\n")
	c := named(t, Policy{Enabled: true, Groups: []string{group.String()}}, n, func(context.Context, string, string) (string, error) { return "", nil })
	c.participants = func(context.Context, types.JID) ([]types.GroupParticipant, error) {
		return []types.GroupParticipant{{JID: annLID, PhoneNumber: annPN, LID: annLID}, {JID: bobLID, LID: bobLID, PhoneNumber: bobPN},
			{JID: types.NewJID(hiddenLID, types.HiddenUserServer), LID: types.NewJID(hiddenLID, types.HiddenUserServer)}}, nil
	}
	var sent []*waE2E.Message
	c.send = func(_ context.Context, _ types.JID, m *waE2E.Message) (types.MessageID, error) {
		sent = append(sent, m)
		return types.MessageID(fmt.Sprint("out-", len(sent))), nil
	}
	scope := group.String()
	bob, hidden := n.Person(scope, bobPN.User), n.lid(scope, hiddenLID)
	text := "@ann, @" + bob + " y @" + hidden + ": x@ann.com, @ann-2 y @anna no. @ann."
	if _, err := c.SendTagging(ctx, group, text, []string{"ann", "@" + bob, hidden}); err != nil {
		t.Fatal(err)
	}
	x := sent[0].GetExtendedTextMessage()
	if want := "@200000000000001, @200000000000002 y @" + hiddenLID + ": x@ann.com, @ann-2 y @anna no. @200000000000001."; x.GetText() != want {
		t.Errorf("sent %q\nwant %q", x.GetText(), want)
	}
	if m := x.GetContextInfo().GetMentionedJID(); !slices.Equal(m, []string{annLID.String(), bobLID.String(), hiddenLID + "@lid"}) {
		t.Errorf("mentioned = %v", m)
	}
	// read back, the agent sees them as it wrote them
	lines, _, err := c.Recent(ctx, group, time.Hour, 10)
	if err != nil || len(lines) != 1 || lines[0].Text != text {
		t.Errorf("read back %+v %v", lines, err)
	}
	// not a member, a group's key, another group's guest: nothing goes, and no number is named
	refusal := fmt.Sprintf("%v: %q is not a member of that group (a contact key, or + country code and number)", ErrNotTagged, "WHO")
	for _, who := range []string{"zoe", "trip", "nobody", n.Person("120363099999999999@g.us", bobPN.User), n.Person(directScope, bobPN.User)} {
		_, err := c.SendTagging(ctx, group, "hola", []string{who})
		if !errors.Is(err, ErrNotTagged) || len(sent) != 1 || strings.Contains(err.Error(), "1555000") || err.Error() != strings.ReplaceAll(refusal, "WHO", who) {
			t.Errorf("%s: %v (sent %d)", who, err, len(sent))
		}
	}
	// numbers still work
	if _, err := c.SendTagging(ctx, group, "@+15550001111 hola", []string{"+15550001111"}); err != nil || sent[1].GetExtendedTextMessage().GetText() != "@200000000000001 hola" {
		t.Errorf("by number: %v", err)
	}
}

// A LID the account knows is that person, whoever's number has the same digits; a name's bare number
// is left out; and one turn or call reads one list, however the file changes meanwhile.
func TestNamesEdges(t *testing.T) {
	ctx := context.Background()
	n := testNames(t, "anna: \"+244000000000002\"\ncarl: \"+393338888888\"\n")
	c := named(t, Policy{}, n, nil)
	if got := n.tags("g", "@"+carlLID, c.pn(ctx)); got != "@carl" {
		t.Errorf("a mapped LID = %q", got)
	}
	if got := n.Name("29812345"); got != "…" {
		t.Errorf("a bare number as a name = %q", got)
	}
	for in, want := range map[string]string{
		"393338888888.pdf": "carl.pdf", "39 333 888 8888.pdf": "carl.pdf", "15550002222.pdf": "….pdf", "+1 555 000 2222.pdf": "….pdf",
		"244000000000001@lid.jpg": "….jpg", "plan 20261221.pdf": "plan 20261221.pdf",
		"39 333 888 8888 (1).pdf": "carl (1).pdf", "1 415 555 0123.pdf": "….pdf", "+1 415 555 0123 (2).pdf": "… (2).pdf",
		"39 333 888 8888.7z": "carl.7z", "39 333 888 8888.001": "carl.001", "2026-12-21 1430.pdf": "2026-12-21 1430.pdf", "invoice 0042-2026 (1).pdf": "invoice 0042-2026 (1).pdf", "IMG_202612211430.jpg": "IMG_202612211430.jpg", "1790000000000.png": "1790000000000.png",
	} {
		if got := n.file(in); got != want {
			t.Errorf("file(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"[document] +393338888888.pkpass": "[document] carl.pkpass", "[document] +15550002222": "[document] …", "[document] Backup +393338888888.001": "[document] Backup carl.001"} {
		if got := n.text("g", in, nil); got != want {
			t.Errorf("text(%q) = %q", in, got)
		}
	}
	if got := n.text("g", "[document] call +393338888888 today", nil); got != "[document] call +393338888888 today" {
		t.Errorf("a caption = %q", got)
	}
	later := testNames(t, "carl: \"+15550001111\"\n")
	during := WithNames(ctx, n)
	c.UseNames(func() Names { return later })
	if c.namesOf(during).Book.Key("+393338888888") != "carl" || c.namesOf(ctx).Book.Key("+393338888888") != "" {
		t.Error("the list changed under a turn")
	}
}

// Showing a line may ask the connector's one database connection for a LID's number: the log's rows
// are closed by then, also when the read stopped before its last one.
func TestReadWithLIDTagsDoesNotWaitForItself(t *testing.T) {
	c := named(t, Policy{Enabled: true, Groups: []string{group.String()}, Trusted: []string{group.String()}}, testNames(t, teamList), nil)
	c.pnFor = func(ctx context.Context, _ string) string {
		var one int
		if err := c.db.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil {
			t.Errorf("the database was busy: %v", err)
		}
		return ""
	}
	for i := range 12 {
		c.log(context.Background(), group.String(), Line{ID: fmt.Sprint("l", i), At: time.Now(), Number: member.User, Text: "@" + hiddenLID + strings.Repeat(" x", 3000)})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if lines, _, err := c.Recent(ctx, group, time.Hour, 1); err != nil || len(lines) != 1 {
		t.Errorf("read: %d %v", len(lines), err)
	}
	if text, _ := c.chatContext(ctx, group.String(), "other", true); !strings.Contains(text, contacts.GuestPrefix) {
		t.Errorf("context = %q", text)
	}
}

// What one tag became is never read as another's number.
func TestTaggedOnce(t *testing.T) {
	ann := tag{Number: "+15550001111", As: "ann", JID: types.NewJID("244000000000002", types.HiddenUserServer)}
	bob := tag{Number: "+244000000000002", As: "bob", JID: types.NewJID("244000000000003", types.HiddenUserServer)}
	sent, shown := tagged("@ann please confirm", []tag{ann, bob})
	if sent != "@244000000000002 please confirm @244000000000003" || shown != "@+15550001111 please confirm @+244000000000002" {
		t.Errorf("sent %q, shown %q", sent, shown)
	}
}
