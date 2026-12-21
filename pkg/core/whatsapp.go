package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/camfinc/stormo/pkg/engine"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/local"
	"github.com/camfinc/stormo/pkg/manifest"
	"github.com/camfinc/stormo/pkg/whatsapp"
	"go.mau.fi/whatsmeow/types"
)

var whatsappPath = regexp.MustCompile(`^/api/agents/([a-z][a-z0-9-]*)/whatsapp(/groups)?$`)

type whatsappConnections struct {
	sync.Mutex
	clients map[string]*whatsapp.Connector
}

func (c *Core) whatsappPolicy(id string) whatsapp.Policy { return WhatsAppPolicy(c.inst, id) }

// WhatsAppPolicy is whom agent id's WhatsApp channel lets in on this machine (its local: settings
// over the others), as its agent.yaml says now.
func WhatsAppPolicy(inst *instance.Instance, id string) whatsapp.Policy {
	a, err := manifest.Load(inst.Root, id, inst.Names.Secret)
	if err != nil {
		return whatsapp.Policy{}
	}
	for _, ch := range a.Channels {
		if ch.Kind == "whatsapp" {
			s := ch.SlackSettings
			if ch.Local != nil {
				if ch.Local.AllowedUsers != nil {
					s.AllowedUsers = ch.Local.AllowedUsers
				}
				if ch.Local.AllowAllUsers != nil {
					s.AllowAllUsers = ch.Local.AllowAllUsers
				}
				if ch.Local.AllowedGroups != nil {
					s.AllowedGroups = ch.Local.AllowedGroups
				}
				if ch.Local.TrustedGroups != nil {
					s.TrustedGroups = ch.Local.TrustedGroups
				}
			}
			return whatsapp.Policy{Enabled: true, Users: s.AllowedUsers, Groups: s.AllowedGroups, Trusted: s.TrustedGroups, All: s.AllowAllUsers != nil && *s.AllowAllUsers}
		}
	}
	return whatsapp.Policy{}
}

// whatsappNames is how id's agent is shown the people and groups of its WhatsApp: by the keys of the
// instance's contacts.yaml (docs/whatsapp.md, "Contact keys"); numbers when it has none.
func (c *Core) whatsappNames(id string) whatsapp.Names {
	if c.contacts == nil {
		return whatsapp.Names{}
	}
	book, on := c.contacts.Book()
	return whatsapp.Names{Book: book, On: on, Agent: id, Secret: c.contactSecret}
}

func (c *Core) openWhatsApp(id string) (*whatsapp.Connector, error) {
	if c.whatsapp.clients == nil {
		c.whatsapp.clients = map[string]*whatsapp.Connector{}
	}
	if conn := c.whatsapp.clients[id]; conn != nil {
		return conn, nil
	}
	conn, err := whatsapp.Open(filepath.Join(CoreDir(c.inst.Root), "whatsapp", id, "session.db"), func() whatsapp.Policy { return c.whatsappPolicy(id) }, func(ctx context.Context, session, text string) (string, error) {
		if !c.whatsappPolicy(id).Enabled {
			return "", fmt.Errorf("channel disabled")
		}
		conversations, err := local.Conversations(c.inst, id)
		if err != nil {
			return "", err
		}
		reply, _, err := conversations.Send(ctx, session, text)
		return reply, err
	})
	if err == nil {
		conn.UseNames(func() whatsapp.Names { return c.whatsappNames(id) })
		// Each accepted message is recorded first, so what the agent asks others while answering it
		// can come back to that person (the return paths, when the agent's channel turns run there).
		conn.UseOrigins(func(ctx context.Context, e whatsapp.OriginEvent) (string, error) {
			if c.Returns == nil {
				return "", nil
			}
			return c.Returns.RegisterOrigin(id, e)
		})
		// Through the runtime's Exchanger when it has one: a person's voice note goes to the agent
		// to transcribe, and its voice reply comes back as a voice note (Ogg Opus).
		if c.Relay != nil {
			// videos and documents stay with the core: the agent names them relay:<id>
			conn.UseKeep(c.Relay.Keeper(id))
		}
		conn.UseExchange(func(ctx context.Context, session string, t whatsapp.Turn) (whatsapp.Answer, error) {
			if !c.whatsappPolicy(id).Enabled {
				return whatsapp.Answer{}, fmt.Errorf("channel disabled")
			}
			t.Text += keptText(t.Kept)
			if c.Returns != nil {
				// a recorded message runs as a channel turn: once, attributed, its result kept
				if ans, err := c.Returns.InboundTurn(ctx, id, session, t); !errors.Is(err, ErrNoReturns) {
					return ans, err
				}
			}
			conversations, err := local.Conversations(c.inst, id)
			if err != nil {
				return whatsapp.Answer{}, err
			}
			ex, ok := conversations.(engine.Exchanger)
			if !ok {
				text := t.Text
				if len(turnFiles(t)) > 0 {
					text += "\n[What came with this message (a photo, a voice note) could not be given to you: this agent's runtime takes no files.]"
				}
				reply, _, err := conversations.Send(ctx, session, text)
				return whatsapp.Answer{Text: reply}, err
			}
			r, err := ex.Exchange(ctx, session, engine.Input{Text: t.Text, AudioFormat: "opus", Files: turnFiles(t)})
			if err != nil {
				return whatsapp.Answer{}, err
			}
			ans := whatsapp.Answer{Text: r.Text}
			if a := r.Audio; a != nil && strings.HasPrefix(a.MIME, "audio/ogg") {
				ans.Voice, ans.WithText = a.Data, a.WithText
			}
			return ans, nil
		})
		// /new and /trust go to the agent's runtime as commands, never as messages to answer
		conn.UseCommands(func(ctx context.Context, session, cmd string, in whatsapp.Inbound) string {
			conversations, err := local.Conversations(c.inst, id)
			if err != nil {
				log.Printf("whatsapp %s: /%s: %v", id, cmd, err)
				return "Could not reach me right now; try again in a moment."
			}
			cc, _ := conversations.(engine.ConversationCommands)
			return whatsappCommand(ctx, cc, c.whatsappPolicy(id), c.whatsappNames(id), session, cmd, in)
		})
		c.whatsapp.clients[id] = conn
	}
	return conn, err
}

// whatsappCommand answers a person's /new or /trust in a direct chat (docs/whatsapp.md,
// "Commands"): /new from anyone the channel lets in, /trust from its owner only (the first of its
// allowed_users, as Slack approvals default to the first allowed user).
func whatsappCommand(ctx context.Context, cc engine.ConversationCommands, p whatsapp.Policy, n whatsapp.Names, session, cmd string, in whatsapp.Inbound) string {
	if cc == nil {
		return "Chat commands are not available for this agent."
	}
	by := "whatsapp:" + n.Chat("+"+in.Number)
	switch cmd {
	case whatsapp.CommandNew:
		switch err := cc.Restart(ctx, session, by); {
		case err == nil:
			return "Fresh start: our earlier messages are archived and no longer in my context."
		case errors.Is(err, engine.ErrUnsupported):
			return "Chat commands are not available for this agent yet."
		case errors.Is(err, engine.ErrBusy):
			return "I am answering here right now; send /new again when I have."
		default:
			log.Printf("whatsapp: /new in %s: %v", session, err)
			return "Could not start a fresh conversation; try again in a moment."
		}
	case whatsapp.CommandTrust:
		if len(p.Users) == 0 || strings.TrimPrefix(p.Users[0], "+") != in.Number || in.Number == "" {
			return "Only my owner can use /trust."
		}
		marked, err := cc.Trust(ctx, session, by)
		switch {
		case errors.Is(err, engine.ErrNotFound):
			return "Nothing to endorse: we have not talked here yet."
		case errors.Is(err, engine.ErrBusy):
			return "I am answering here right now; send /trust again when I have."
		case err != nil:
			log.Printf("whatsapp: /trust in %s: %v", session, err)
			return "Could not endorse this conversation; try again in a moment."
		case !marked:
			return "Nothing to endorse: this conversation is not marked."
		}
		return "Endorsed: what made this conversation untrusted no longer holds me back. Anything new from outside marks it again."
	}
	return ""
}

// turnFiles is what a WhatsApp turn brings besides its text, as the agent's chat files: the voice
// note to transcribe and the photos to see.
func turnFiles(t whatsapp.Turn) []engine.File {
	var files []engine.File
	if a := t.Audio; a != nil {
		files = append(files, engine.File{Name: "voice-note.ogg", MIME: a.MIME, Data: a.Data, Marked: a.Marked})
	}
	for _, img := range t.Images {
		files = append(files, engine.File{Name: img.Name, MIME: img.MIME, Data: img.Data, Marked: img.Marked})
	}
	return files
}

func (c *Core) startWhatsApp() {
	c.whatsapp.Lock()
	defer c.whatsapp.Unlock()
	for _, id := range manifest.AgentIDs(c.inst.Root) {
		if !c.whatsappPolicy(id).Enabled {
			continue
		}
		if _, err := os.Stat(filepath.Join(CoreDir(c.inst.Root), "whatsapp", id, "session.db")); err != nil {
			continue
		}
		conn, err := c.openWhatsApp(id)
		if err == nil && conn.Paired() {
			_ = conn.Connect()
		}
	}
}
func (c *Core) closeWhatsApp() {
	c.whatsapp.Lock()
	defer c.whatsapp.Unlock()
	for _, conn := range c.whatsapp.clients {
		conn.Close()
	}
	c.whatsapp.clients = nil
}
func (c *Core) handleWhatsApp(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	// Pairing QR codes are credentials: restrict reads as well as mutations to operators.
	if !c.caller(r).Can(ScopeOperate) {
		writeJSONBody(w, 403, errBody("forbidden", "An operator credential is required"))
		return
	}
	if r.Method != "GET" && r.Method != "POST" && r.Method != "DELETE" {
		writeJSONBody(w, 405, errBody("method", "Use GET, POST or DELETE"))
		return
	}
	c.whatsapp.Lock()
	defer c.whatsapp.Unlock()
	conn := c.whatsapp.clients[id]
	if r.Method == "DELETE" {
		if conn == nil {
			if _, err := os.Stat(filepath.Join(CoreDir(c.inst.Root), "whatsapp", id, "session.db")); err == nil {
				var err error
				conn, err = c.openWhatsApp(id)
				if err != nil {
					writeJSONBody(w, 500, errBody("session_failed", "Could not open saved session to unlink"))
					return
				}
				if conn.Paired() {
					if err = conn.Connect(); err != nil {
						writeJSONBody(w, 502, errBody("connect_failed", "Reconnect before unlinking, or remove Stormo from Linked devices on the phone."))
						return
					}
				}
			}
		}
		if conn != nil {
			if err := conn.Logout(r.Context()); err != nil {
				writeJSONBody(w, 502, errBody("unlink_failed", "Could not unlink. Reconnect and try again, or remove Stormo from WhatsApp Linked devices."))
				return
			}
			conn.Close()
			delete(c.whatsapp.clients, id)
		}
		// Also remove an inactive session left by a previous core process.
		if err := os.RemoveAll(filepath.Join(CoreDir(c.inst.Root), "whatsapp", id)); err != nil {
			writeJSONBody(w, 500, errBody("remove_failed", "Could not remove the local session"))
			return
		}
		writeJSONBody(w, 200, whatsapp.Status{State: "unlinked"})
		return
	}
	if !c.whatsappPolicy(id).Enabled {
		writeJSONBody(w, 409, errBody("not_configured", "Add WhatsApp and save the agent before linking."))
		return
	}
	if r.Method == "POST" {
		var err error
		conn, err = c.openWhatsApp(id)
		if err != nil {
			writeJSONBody(w, 500, errBody("session_failed", "Could not open the WhatsApp session store"))
			return
		}
		if err = conn.Connect(); err != nil {
			writeJSONBody(w, 502, errBody("connect_failed", "Could not connect. Wait a moment and try again."))
			return
		}
	}
	if conn == nil {
		writeJSONBody(w, 200, whatsapp.Status{State: "unlinked"})
		return
	}
	writeJSONBody(w, 200, conn.Status())
}

// handleWhatsAppGroups lists the groups the agent's linked account is in, for the allowed groups
// picker. Operators only, like the pairing status: the names are the account's.
func (c *Core) handleWhatsAppGroups(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	if !c.caller(r).Can(ScopeOperate) {
		writeJSONBody(w, 403, errBody("forbidden", "An operator credential is required"))
		return
	}
	if r.Method != "GET" {
		writeJSONBody(w, 405, errBody("method", "Use GET"))
		return
	}
	if !c.whatsappPolicy(id).Enabled {
		writeJSONBody(w, 409, errBody("not_configured", "Add WhatsApp and save the agent before linking."))
		return
	}
	c.whatsapp.Lock()
	conn := c.whatsapp.clients[id]
	c.whatsapp.Unlock()
	if conn == nil {
		writeJSONBody(w, 409, errBody("not_connected", "Link the agent's WhatsApp account to list its groups."))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	groups, err := conn.Groups(ctx)
	if errors.Is(err, whatsapp.ErrNotConnected) {
		writeJSONBody(w, 409, errBody("not_connected", "Link the agent's WhatsApp account to list its groups."))
		return
	} else if err != nil {
		writeJSONBody(w, 502, errBody("groups_failed", "Could not list the account's groups. Try again."))
		return
	}
	writeJSONBody(w, 200, map[string]any{"groups": groups})
}

// WhatsAppTools are the whatsapp_* MCP tools: an agent posting, unprompted, on its own linked
// account to a chat its channel allows. core is the running core (the tools are built before it).
func WhatsAppTools(core func() *Core) []MCPTool {
	return []MCPTool{{
		Name: "whatsapp_send",
		Description: "Post a WhatsApp message, an image, a video or a file on your own linked account without being written to first: " +
			"a result that was not ready when you answered, an alert. Only for an agent with a WhatsApp channel, and only to a " +
			"chat the channel allows: a group of its allowed_groups or a person of its allowed_users. A WhatsApp message you " +
			"receive names its chat (`chat …`: a contact key such as `anna`, a group's id, or a +number): pass that to write back there. " +
			"Contact keys are for these tools: in what people read, call them by their name. " +
			"`image` is a PNG or JPEG in the shared space (/shared/group/… or your unit's), up to 16 MB, with `text` as its " +
			"caption. `file` is any other file there, up to 64 MB, with `text` as its caption: an MP4 every WhatsApp plays " +
			"(H.264) up to 16 MB goes as a video that plays in the chat, anything else (a larger or HEVC video, a PDF) as a " +
			"document under its name; the answer's `sent_as` says which. `voice: true` posts `text` as a voice note in your voice instead, when a person asked you for one " +
			"(not from a scheduled run or another agent's message); `voice_id` speaks that note in another voice the person asked for (an ElevenLabs voice id, this note only; never a personal voice clone). " +
			"`mentions` tags members of a group in a text message (each as you see them there: a contact key, a guest-… name, or a +number), so WhatsApp notifies them: write @ and that same key where each tag goes in `text` (a tag the text does not write goes at its end); WhatsApp shows their name there. " +
			"Someone who is not in the group sends nothing. Answers to people who write to you are sent on their own: use this only to start a message.",
		InputSchema: schema([]string{"chat"}, map[string]any{
			"chat":      str("the chat as messages name it: a contact key, a group id (…@g.us) of your allowed_groups, or a phone number (+…) of your allowed_users"),
			"text":      str("the message, up to 16 KB; with an image or a file, its caption (optional)"),
			"image":     str("a PNG or JPEG shared-space path (/shared/…), up to 16 MB"),
			"file":      str("any other shared-space path (/shared/…), up to 64 MB: a video (MP4) or a document"),
			"voice":     map[string]any{"type": "boolean", "description": "post the message as a voice note in your voice (not with an image or a file)"},
			"with_text": map[string]any{"type": "boolean", "description": "voice: post the message's text after the note too"},
			"say":       str("voice: what to speak, when it should differ from the message"),
			"voice_id":  str("voice: another voice for this note only, when the person asked for a specific one (an ElevenLabs voice id)"),
			"mentions":  map[string]any{"type": "array", "items": str("a contact key, a guest-… name of that group, or +country code and number"), "maxItems": 20, "description": "group text message only: members to tag (notified), each written @key in text"},
		}),
		Run: func(call ToolCall) (any, error) {
			var req struct {
				Chat     string   `json:"chat"`
				Text     string   `json:"text"`
				Image    string   `json:"image"`
				File     string   `json:"file"`
				Voice    bool     `json:"voice"`
				WithText bool     `json:"with_text"`
				Say      string   `json:"say"` // the runtime spoke it (the note comes in _meta); recorded as the note's words
				VoiceID  string   `json:"voice_id"`
				Mentions []string `json:"mentions"`
			}
			if err := decodeArgs(call, &req); err != nil {
				return nil, err
			}
			msg := whatsappMessage{Chat: req.Chat, Text: req.Text, Image: req.Image, File: req.File, Voice: req.Voice, Said: req.Text, Mentions: req.Mentions}
			if strings.TrimSpace(req.Say) != "" {
				msg.Said = req.Say
			}
			if id := strings.TrimSpace(req.VoiceID); id != "" && (!req.Voice || call.Meta.VoiceID != id) {
				// a runtime too old to speak another voice made the note in the agent's own: refused
				if !req.Voice {
					return nil, toolErr("voice_id goes with voice: true")
				}
				return nil, toolErr("your runtime did not speak this note in voice %s (it cannot yet, or it spoke another): it was not sent; send it without voice_id, or as text", id)
			}
			if req.Voice {
				// the note is the runtime's (_meta), spoken in the agent's voice: never the model's
				if call.Meta.Voice == "" {
					return nil, toolErr("the voice note was not made: your runtime speaks it, and it did not (no voice, a scheduled run, a send that waits for a person, or a runtime that cannot yet); send it as text")
				}
				audio, err := base64.StdEncoding.DecodeString(call.Meta.Voice)
				if err != nil || !bytes.HasPrefix(audio, []byte("OggS")) {
					return nil, toolErr("the voice note your runtime made is not Ogg Opus")
				}
				msg.Audio, msg.WithText = audio, call.Meta.VoiceWithText == "1"
			}
			msg.ImageSHA256, msg.FileSHA256 = call.Meta.ImageSHA256, call.Meta.FileSHA256
			return core().whatsappSend(call.Agent, msg)
		},
	}, {
		Name: "whatsapp_read",
		Description: "Read what was said lately in a WhatsApp chat your channel allows (a group of its allowed_groups, or a person of its " +
			"allowed_users): its last lines, oldest first, from your allowed people, and what you posted there yourself (`mine`). " +
			"Lines from anyone else are left out, only counted. Read it before you post to a chat with whatsapp_send from a turn " +
			"that is not that chat's own (a scheduled run, another agent's message), so what you post fits what was just said " +
			"there. Reading marks nothing: your next turn in that chat still gets what was said as its context.",
		InputSchema: schema([]string{"chat"}, map[string]any{
			"chat":  str("the chat as messages name it: a contact key, a group id (…@g.us) of your allowed_groups, or a phone number (+…) of your allowed_users"),
			"hours": map[string]any{"type": "number", "description": "how far back, 1 to 168 hours (default 3)"},
			"limit": map[string]any{"type": "integer", "description": "the most lines, 1 to 100 (default 40)"},
		}),
		Run: func(call ToolCall) (any, error) {
			var req struct {
				Chat  string  `json:"chat"`
				Hours float64 `json:"hours"`
				Limit int     `json:"limit"`
			}
			if err := decodeArgs(call, &req); err != nil {
				return nil, err
			}
			return core().whatsappRead(call.Agent, req.Chat, req.Hours, req.Limit)
		},
	}}
}

// whatsappRead is whatsapp_read: chat's recent lines from the agent's allowed people and its own
// posts (whatsapp.Connector.Recent), each with its time in the core's zone and its sender.
func (c *Core) whatsappRead(agent, chat string, hours float64, limit int) (any, error) {
	p := c.whatsappPolicy(agent)
	if !p.Enabled {
		return nil, toolErr("you have no WhatsApp channel")
	}
	if hours == 0 {
		hours = 3
	}
	if limit == 0 {
		limit = 40
	}
	if hours < 1 || hours > 168 {
		return nil, toolErr("hours must be 1 to 168")
	}
	if limit < 1 || limit > 100 {
		return nil, toolErr("limit must be 1 to 100")
	}
	names := c.whatsappNames(agent)
	jid, err := names.Allowed(p, chat)
	if err != nil {
		return nil, toolErr("%v", err)
	}
	c.whatsapp.Lock()
	conn := c.whatsapp.clients[agent]
	c.whatsapp.Unlock()
	if conn == nil {
		return nil, toolErr("your WhatsApp account is not linked on this core")
	}
	ctx, cancel := context.WithTimeout(whatsapp.WithNames(context.Background(), names), 10*time.Second)
	defer cancel()
	lines, hidden, err := conn.Recent(ctx, jid, time.Duration(hours*float64(time.Hour)), limit)
	if err != nil {
		return nil, toolErr("could not read the chat's log: %s", names.Plain(err.Error()))
	}
	type line struct {
		At   string `json:"at"`
		From string `json:"from"`
		Mine bool   `json:"mine,omitempty"`
		Text string `json:"text"`
	}
	out := make([]line, 0, len(lines))
	for _, l := range lines {
		from := l.Name
		if from == "" {
			from = "someone"
		}
		if l.Number != "" {
			from += " (" + orElse(l.Ref, "+"+l.Number) + ")"
		}
		if l.Mine {
			from = "you"
		}
		out = append(out, line{At: l.At.Local().Format(time.RFC3339), From: from, Mine: l.Mine, Text: l.Text})
	}
	return map[string]any{"chat": shownChat(names, jid, chat), "lines": out, "left_out_unverified": hidden}, nil
}

// shownChat is jid as the agent is shown it; asIs when it is shown numbers.
func shownChat(n whatsapp.Names, jid types.JID, asIs string) string {
	switch {
	case !n.On:
		return asIs
	case jid.Server == types.DefaultUserServer:
		return n.Chat("+" + jid.User)
	}
	return n.Chat(jid.ToNonAD().String())
}

// whatsappMessage is a whatsapp_send: text, an image or a file (a video or a document) with its
// caption, or a voice note (Audio, Ogg Opus, recorded as what it says: Said) with its text after it
// when WithText.
type whatsappMessage struct {
	Chat, Text, Image, File, Said string
	Voice, WithText               bool
	Audio                         []byte
	// Mentions: group members tagged in a text message (+ and digits)
	Mentions []string
	// ImageSHA256, FileSHA256: the approved bytes' digests (CallMeta): anything else is refused
	ImageSHA256, FileSHA256 string
}

// maxWhatsAppImage is the largest image whatsapp_send posts (WhatsApp's own limit for a photo).
const maxWhatsAppImage = 16 << 20

// maxWhatsAppFile is the largest file whatsapp_send posts (a video or a document): what uploads
// within whatsappSendTimeout on an ordinary uplink, well under WhatsApp's own limit for a document.
const maxWhatsAppFile = 64 << 20

// whatsappSendTimeout bounds one whatsapp_send, under a runtime's own bound on a tool call (60 s):
// a send the agent was told failed must not go out after.
const whatsappSendTimeout = 50 * time.Second

// maxWhatsAppVoice is the largest voice note whatsapp_send posts: what fits in one tools/call
// (MaxMCPRequest) as base64.
const maxWhatsAppVoice = 3 << 20

func (c *Core) whatsappSend(agent string, m whatsappMessage) (any, error) {
	chat, text, image, file := m.Chat, m.Text, m.Image, m.File
	p := c.whatsappPolicy(agent)
	if !p.Enabled {
		return nil, toolErr("you have no WhatsApp channel")
	}
	if len(text) > 16<<10 || image == "" && file == "" && strings.TrimSpace(text) == "" {
		return nil, toolErr("text must be 1 byte to 16 KB (or send an image or a file)")
	}
	if n := btoi(m.Voice) + btoi(image != "") + btoi(file != ""); n > 1 {
		return nil, toolErr("send one of a voice note, an image or a file, not both")
	}
	if len(m.Mentions) > 0 && (m.Voice || image != "" || file != "") {
		return nil, toolErr("mentions go with a text message, not a voice note, an image or a file")
	}
	if len(m.Mentions) > 20 {
		return nil, toolErr("tag at most 20 people in one message")
	}
	if len(m.Audio) > maxWhatsAppVoice {
		return nil, toolErr("the voice note is over %d MB: say less", maxWhatsAppVoice>>20)
	}
	names := c.whatsappNames(agent)
	jid, err := names.Allowed(p, chat)
	if err != nil {
		return nil, toolErr("%v", err)
	}
	if c.Returns != nil {
		// whatever the call claims of itself: an update being prepared for that chat goes as its reply
		if err := c.Returns.sideDoor(agent, jid); err != nil {
			return nil, err
		}
	}
	var data, fileData []byte
	if image != "" {
		if data, _, err = c.Workdir.ReadBytes(agent, image, maxWhatsAppImage); err != nil {
			return nil, err
		}
	}
	if file != "" {
		if fileData, _, err = c.Workdir.ReadBytes(agent, file, maxWhatsAppFile); err != nil {
			return nil, err
		}
		if len(fileData) == 0 {
			return nil, toolErr("%s is empty", file)
		}
	}
	// what a person approved goes, or nothing: the bytes read here are the ones uploaded
	if m.ImageSHA256 != "" && sha256Hex(data) != m.ImageSHA256 {
		return nil, toolErr("%s changed after a person approved it: it is not sent", image)
	}
	if m.FileSHA256 != "" && sha256Hex(fileData) != m.FileSHA256 {
		return nil, toolErr("%s changed after a person approved it: it is not sent", file)
	}
	c.whatsapp.Lock()
	conn := c.whatsapp.clients[agent]
	c.whatsapp.Unlock()
	if conn == nil {
		return nil, toolErr("your WhatsApp account is not linked on this core")
	}
	ctx, cancel := context.WithTimeout(whatsapp.WithNames(context.Background(), names), whatsappSendTimeout)
	defer cancel()
	var ids []types.MessageID
	sentAs := ""
	switch {
	case fileData != nil:
		ids, sentAs, err = conn.SendFile(ctx, jid, fileData, file, text)
	case m.Audio != nil:
		// the note first, its text after it when asked
		var id types.MessageID
		if id, err = conn.SendVoice(ctx, jid, m.Audio, m.Said); err == nil {
			ids = append(ids, id)
			if m.WithText {
				var more []types.MessageID
				more, err = conn.Send(ctx, jid, text)
				ids = append(ids, more...)
			}
		}
	case data != nil:
		ids, err = conn.SendImage(ctx, jid, data, text)
	case len(m.Mentions) > 0:
		ids, err = conn.SendTagging(ctx, jid, text, m.Mentions)
	default:
		ids, err = conn.Send(ctx, jid, text)
	}
	if errors.Is(err, whatsapp.ErrNotConnected) {
		return nil, toolErr("your WhatsApp account is not connected right now; try again later")
	} else if errors.Is(err, whatsapp.ErrNotTagged) {
		return nil, toolErr("nothing was sent (%s): send it without mentions, naming them in the text", names.Plain(err.Error()))
	} else if errors.Is(err, whatsapp.ErrUpload) && errors.Is(err, context.DeadlineExceeded) {
		return nil, toolErr("the file took over %s to upload, so nothing was sent: send a smaller one, or say where it is", whatsappSendTimeout)
	} else if errors.Is(err, context.DeadlineExceeded) {
		return nil, toolErr("sent %d part(s), then WhatsApp did not confirm within %s: the next part may have arrived; don't send it again without checking", len(ids), whatsappSendTimeout)
	} else if err != nil {
		return nil, toolErr("sent %d part(s), then failed: %s", len(ids), names.Plain(err.Error()))
	}
	out := map[string]any{"chat": shownChat(names, jid, jid.String()), "parts": len(ids)}
	if sentAs != "" {
		out["sent_as"] = sentAs
	}
	return out, nil
}

// sha256Hex is b's sha256, hex.
func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
