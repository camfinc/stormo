package slack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/sched"
	"github.com/camfinc/stormo/internal/needletail/tools"
	"github.com/camfinc/stormo/internal/needletail/voice"
	"github.com/camfinc/stormo/pkg/elevenlabs"
)

// Deliver posts a scheduled run's output (sched.Deliverer): to the home channel (a target with
// no channel), a channel, or a thread in one; a user id is their DM. A job the agent made (not
// Trusted) reaches only what the messaging policy allows, as send_message does; a repo job's
// targets are the repo's. A [SILENT] output is never posted (the scheduler does not hand one
// over; checked again here). The output is posted as it is, with no "Cronjob Response" wrapper
// (Hermes' cron.wrap_response: false), and never broadcasts.
func (g *Gateway) Deliver(ctx context.Context, d sched.Delivery) error {
	ctx = messaging.WithQuarantine(ctx, nil)
	if why := g.deliveryQuarantine(ctx, d); why != "" {
		return messaging.Deferred("scheduled Slack delivery", why)
	}
	if d.Target.Platform != "slack" {
		return fmt.Errorf("%w: needletail does not deliver to %s", sched.ErrUnsupportedPlatform, d.Target.Platform)
	}
	if strings.TrimSpace(d.Text) == "" || sched.Silent(d.Text) {
		return nil
	}
	channel, thread := d.Target.Channel, d.Target.Thread
	// the agent's before_send handlers first; the messaging policy decides after them
	mt := deliveryTarget(d.Target)
	// a failure (or auto-pause) notice is the runtime's: a broken handler does not keep it back
	text, err := g.beforeSendAs(messaging.WithoutEndorsed(ctx), messaging.Outgoing{Kind: messaging.KindDelivery, Session: d.Session, Text: d.Text}, mt, d.Failure)
	if err != nil {
		return err
	}
	if messaging.Endorsed(ctx) != "" && text != g.o.Redact(d.Text) {
		// a held report a person approved is posted as approved or not at all: the handlers
		// (which never act under the endorsement) would change it
		return fmt.Errorf("%w: the agent's before_send handlers would change the report the owner approved; it is not delivered altered", messaging.ErrBlocked)
	}
	if text != g.o.Redact(d.Text) && messaging.Endorsed(ctx) == "" && g.o.Rescreen != nil && !g.o.Rescreen(ctx, d.Session, text, d.Screened) {
		return messaging.Deferred("scheduled Slack delivery", messaging.HeldOutbound+" (as the agent's before_send handlers rewrote it)")
	}
	if why := g.deliveryQuarantine(ctx, d); why != "" {
		return messaging.Deferred("scheduled Slack delivery", why)
	}
	if !d.Trusted {
		if err := g.CheckTarget(d.Target); err != nil {
			return err
		}
	}
	if channel == "" {
		if g.o.HomeChannel == "" {
			return errors.New("no home channel: set the Slack channel's home_channel")
		}
		channel = g.o.HomeChannel
	}
	channel, err = g.channelFor(ctx, channel)
	if err != nil {
		return err
	}
	if _, err = g.post(ctx, channel, thread, text); err == nil && !d.Failure {
		g.posted(ctx, channel, thread, messaging.Posted{From: d.Session, Text: text, Screened: d.Screened})
	}
	return err
}

// posted tells the conversation a message landed in about it (Options.Posted): a DM's, or a
// thread's. A new top-level post in a channel has none yet: whoever answers it starts a thread
// that reads it.
func (g *Gateway) posted(ctx context.Context, channel, thread string, p messaging.Posted) {
	if g.o.Posted == nil {
		return
	}
	switch {
	case strings.HasPrefix(channel, "D"):
		p.Session, p.Direct = DMSessionID(channel), true
	case thread != "":
		p.Session = SessionID(channel, thread)
	default:
		return
	}
	p.Text = g.o.Redact(p.Text)
	g.o.Posted(ctx, p)
}

// deliveryAlertText is the home notice about the kept reports waiting for review: a count and the
// jobs' opaque ids, never a report, a target, a job's name or an error.
func deliveryAlertText(jobs []string) string {
	if len(jobs) == 0 {
		return "Scheduled report delivery recovered: no kept report is waiting for review now."
	}
	n := "1 scheduled report"
	if len(jobs) > 1 {
		n = fmt.Sprintf("%d scheduled reports", len(jobs))
	}
	return fmt.Sprintf("%s could not be delivered and %s kept for review (jobs %s); further runs of those jobs are on hold. "+
		"Please confirm where each should go and that I have access, so I can retry it (or discard it).", n, map[bool]string{true: "is", false: "are"}[len(jobs) == 1], strings.Join(jobs, ", "))
}

var _ sched.DeliveryAlerter = (*Gateway)(nil)

// AlertDeliveries keeps the one home notice about kept reports (sched.DeliveryAlerter): a new post
// when there is none, else the same message updated in place. A deterministic runtime notice,
// never model or handler output: it bypasses before_send, reaches only the configured home and
// never broadcasts. A failure is an error, so the scheduler tries again.
func (g *Gateway) AlertDeliveries(ctx context.Context, a sched.DeliveryAlert) (sched.AlertRef, error) {
	if g.o.HomeChannel == "" {
		return sched.AlertRef{}, errors.New("no home channel: cannot alert about scheduled delivery failure")
	}
	text := Format(g.o.Redact(deliveryAlertText(a.JobIDs)), false)
	if a.Ref.TS != "" && a.Ref.Channel != "" {
		if err := g.o.Web.Update(ctx, a.Ref.Channel, a.Ref.TS, text); err == nil {
			return a.Ref, nil
		} else if len(a.JobIDs) == 0 {
			return sched.AlertRef{}, err // the recovered notice only updates
		}
		// the old notice is gone (deleted, too old to edit): a new one
	}
	if len(a.JobIDs) == 0 {
		return sched.AlertRef{}, nil
	}
	channel, err := g.channelFor(ctx, g.o.HomeChannel)
	if err != nil {
		return sched.AlertRef{}, err
	}
	ts, err := g.o.Web.PostMessage(ctx, channel, "", text)
	if err != nil {
		return sched.AlertRef{}, err
	}
	return sched.AlertRef{Channel: channel, TS: ts}, nil
}

// CheckTarget holds a scheduled job's target to the messaging policy: what cronjob_manage
// checks when the agent sets deliver or failure_deliver, and Deliver for a job the agent made.
func (g *Gateway) CheckTarget(t sched.Target) error {
	m := messaging.Target{Platform: t.Platform, Channel: t.Channel, Thread: t.Thread}
	if u := userIDRe.FindStringSubmatch(t.Channel); u != nil {
		m = messaging.Target{Platform: t.Platform, User: u[1]}
	}
	_, err := g.Policy().Check(m, false)
	return err
}

var (
	channelIDRe = regexp.MustCompile(`^[CGD][A-Z0-9]{8,}$`)
	userIDRe    = regexp.MustCompile(`^<?@?([UW][A-Z0-9]{8,})>?$`)
)

// channelFor is a channel id as given, or a user's DM channel (conversations.open).
func (g *Gateway) channelFor(ctx context.Context, target string) (string, error) {
	if m := userIDRe.FindStringSubmatch(target); m != nil {
		return g.o.Web.OpenDM(ctx, m[1])
	}
	if !channelIDRe.MatchString(target) {
		return "", fmt.Errorf("%q is not a Slack channel or user id", target)
	}
	return target, nil
}

// Policy is the messaging policy as this gateway applies it: the home channel, the channels and
// threads the agent is engaged in, the DMs of the people allowed_users names (by id: a DM channel
// is theirs only when its person is one of them), and a broadcast only with the config's grant
// (slack.broadcast).
func (g *Gateway) Policy() messaging.Policy {
	users := []string{}
	for _, u := range g.o.AllowedUsers {
		if u != "*" {
			users = append(users, u)
		}
	}
	return messaging.Policy{Home: g.o.HomeChannel, AllowedUsers: users, Broadcast: g.o.Broadcast, Engaged: g.engaged, DMUser: g.dmUser}
}

// dmUser is the person of a DM channel: the author the gateway saw write there, else Slack's
// conversations.info (cached).
func (g *Gateway) dmUser(channel string) (string, error) {
	g.mu.Lock()
	u, ok := g.dmUsers[channel]
	g.mu.Unlock()
	if ok {
		return u, nil
	}
	ctx, cancel := context.WithTimeout(g.base, 10*time.Second)
	defer cancel()
	u, err := g.o.Web.DMUser(ctx, channel)
	if err != nil {
		return "", err
	}
	g.rememberDM(channel, u)
	return u, nil
}

// KnownDMUser is the person of a DM channel as the gateway knows it now (the author it saw write
// there, or a lookup it made), without asking Slack: "" when it does not know. The memory's
// audience of a DM turn (the gateway learns the person from the message before the turn runs).
func (g *Gateway) KnownDMUser(channel string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.dmUsers[channel]
}

func (g *Gateway) rememberDM(channel, user string) {
	if user == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.dmUsers) >= 5000 {
		g.dmUsers = map[string]string{}
	}
	g.dmUsers[channel] = user
}

// engaged is whether the agent is in a conversation: a channel it has a conversation in (thread
// ""), or a thread it posted in, was mentioned in or has the session of. (A DM channel is never
// asked: the policy decides it by its person, dmUser.)
func (g *Gateway) engaged(channel, thread string) bool {
	if thread == "" {
		return slices.Contains(g.known(), channel)
	}
	return g.threads.has(channel+":"+thread) || g.o.Exists(SessionID(channel, thread))
}

// Send posts a message the agent sends on its own (send_message, Luau's send_message) under
// the messaging policy.
func (g *Gateway) Send(ctx context.Context, r messaging.Request) (messaging.Sent, error) {
	ctx = messaging.WithQuarantine(ctx, nil)
	if strings.TrimSpace(r.Text) == "" && len(r.Files) == 0 {
		return messaging.Sent{}, errors.New("message is required (or files to send)")
	}
	t, err := messaging.Parse(r.Target)
	if err != nil {
		return messaging.Sent{}, err
	}
	if t.Platform != "slack" && len(r.Files) > 0 {
		return messaging.Sent{}, fmt.Errorf("%w: files are sent to Slack only", messaging.ErrRefused)
	}
	if t.Platform != "slack" {
		g.mu.Lock()
		other := g.elsewhere
		g.mu.Unlock()
		if other == nil {
			return messaging.Sent{}, fmt.Errorf("%w: %s (no %s gateway runs here)", messaging.ErrRefused, r.Target, t.Platform)
		}
		return other.Send(ctx, r)
	}
	gate := g.quarantineSend(ctx, t, r.Broadcast)
	if _, ok := messaging.AsApproval(gate); !ok && gate != nil {
		return messaging.Sent{}, gate
	}
	// the agent's before_send handlers first (they change only the text); the messaging policy
	// decides after them. An approved send that already went through them (Filtered) is posted
	// exactly as approved: they never run under the endorsement.
	text := r.Text
	if !messaging.Filtered(ctx) {
		if text, err = g.beforeSend(messaging.WithoutEndorsed(ctx), messaging.Outgoing{Kind: messaging.KindSend, Session: messaging.SessionOf(ctx), Text: r.Text, Broadcast: r.Broadcast}, t); err != nil {
			return messaging.Sent{}, err
		}
	}
	if messaging.Endorsed(ctx) != "" && !messaging.Filtered(ctx) && text != g.o.Redact(r.Text) {
		// an approved send from before the handlers bound it: posted as approved or not at all
		return messaging.Sent{}, fmt.Errorf("%w: the agent's before_send handlers would change the message the owner approved; it is not sent altered", messaging.ErrBlocked)
	}
	if gate == nil {
		// a handler that read marked data marked the run: the send is decided again on what
		// they left, so their rewrite goes elsewhere only as a person approves it
		gate = g.quarantineSend(ctx, t, r.Broadcast)
	}
	if gate == nil {
		// a run that took in screened web content: what it sends is screened as the handlers
		// left it (and what a voice note speaks), else a person approves exactly that; files the
		// screen cannot read always go to a person (docs/needletail.md §7, "Screened web content")
		judged := text
		if r.Voice != nil && strings.TrimSpace(r.Voice.Say) != "" {
			judged += "\n\n[spoken as a voice note] " + r.Voice.Say
		}
		what := "send_message to " + t.String()
		if r.Broadcast {
			what += " (a broadcast to everyone in the channel)"
		}
		// files to the audience the owner configured (approvals.marked internal: the home channel,
		// an allowed person's DM) go as a marked run's would, their caption screened; elsewhere a
		// person sees them first
		gate = messaging.ScreenOutboundWith(ctx, what, judged, len(r.Files) > 0 && !g.inside(t))
	}
	if _, ok := messaging.AsApproval(gate); !ok && gate != nil {
		return messaging.Sent{}, gate
	}
	if _, ok := messaging.AsApproval(gate); ok && r.Voice != nil {
		return messaging.Sent{}, fmt.Errorf("%w: a voice message is not offered for approval: send it as text", messaging.ErrRefused)
	}
	if need, ok := messaging.AsApproval(gate); ok {
		// what a person approves is the message as the handlers left it: bound, and posted so
		bound := map[string]any{"target": r.Target, "message": text}
		if r.Broadcast {
			bound["broadcast"] = true
		}
		if len(r.Files) > 0 {
			paths := []string{}
			for _, f := range r.Files {
				paths = append(paths, f.Path)
			}
			bound["files"] = paths // the card binds their content (describeBound)
		}
		need.Payload, _ = json.Marshal(bound)
		need.Filtered = true
		return messaging.Sent{}, need
	}
	broadcast, err := g.Policy().Check(t, r.Broadcast)
	if err != nil {
		return messaging.Sent{}, err
	}
	channel, thread := t.Channel, t.Thread
	switch {
	case t.User != "":
		if channel, err = g.o.Web.OpenDM(ctx, t.User); err != nil {
			return messaging.Sent{}, err
		}
	case channel == "":
		channel = g.o.HomeChannel
	}
	said := messaging.Posted{From: messaging.SessionOf(ctx), Text: text}
	for _, f := range r.Files {
		said.Files = append(said.Files, orDefault(f.Path, f.Name))
	}
	if r.Voice != nil {
		if g.o.Speaker == nil {
			return messaging.Sent{}, fmt.Errorf("%w: you have no voice", messaging.ErrRefused)
		}
		q := voice.Request{Say: r.Voice.Say, WithText: r.Voice.WithText, Voice: r.Voice.VoiceID}
		spoken, withText, err := g.o.Speaker.Prepare(g.o.Redact(text), q)
		if err != nil {
			return messaging.Sent{}, err
		}
		audio, err := g.o.Speaker.Speak(ctx, q, spoken, elevenlabs.FormatMP3)
		if err != nil {
			return messaging.Sent{}, err
		}
		said.Text = messaging.SaidAloud(spoken, text, withText)
		if !withText {
			text = ""
		}
		r.Files = append([]messaging.File{{Name: audio.Name, Data: audio.Data}}, r.Files...)
	}
	if len(r.Files) > 0 {
		ts, err := g.postFiles(ctx, channel, thread, text, broadcast, r.Files)
		if err != nil {
			return messaging.Sent{}, err
		}
		g.posted(ctx, channel, thread, said)
		return messaging.Sent{Platform: "slack", Channel: channel, TS: ts, Home: channel == g.o.HomeChannel && thread == ""}, nil
	}
	ts, err := g.postAs(ctx, channel, thread, text, broadcast)
	if err != nil {
		return messaging.Sent{}, err
	}
	g.posted(ctx, channel, thread, said)
	return messaging.Sent{Platform: "slack", Channel: channel, TS: ts, Home: channel == g.o.HomeChannel && thread == ""}, nil
}

// postFiles posts files with the message's text as their comment (a text too long for one
// message goes first on its own, the files after it in the same thread). Slack does not say
// which message ts the files got, so the ts is the text's when it went alone, else "".
func (g *Gateway) postFiles(ctx context.Context, channel, thread, text string, broadcast bool, files []messaging.File) (string, error) {
	comment, ts := "", ""
	if strings.TrimSpace(text) != "" {
		parts := Split(Format(g.o.Redact(text), broadcast), MaxMessage)
		if len(parts) == 1 {
			comment = parts[0]
		} else {
			var err error
			if ts, err = g.postAs(ctx, channel, thread, text, broadcast); err != nil {
				return "", err
			}
			if thread == "" {
				thread = ts
			}
		}
	}
	if _, err := g.o.Web.UploadFiles(ctx, channel, thread, comment, files); err != nil {
		return ts, err
	}
	if thread != "" {
		g.threads.add(channel + ":" + thread)
	}
	return ts, nil
}

// SendTool is Hermes' send_message for Slack, under the messaging policy (Send). The scheduler
// never offers it to a scheduled run (its reply is what is delivered).
func (g *Gateway) SendTool() tools.Tool {
	return tools.Tool{Name: messaging.SendTool, Description: sendDescription, Schema: json.RawMessage(sendSchema),
		Run: func(ctx context.Context, env *tools.Env, raw json.RawMessage) (any, error) {
			var a struct {
				Action      string   `json:"action"`
				Query       string   `json:"query"`
				Cursor      string   `json:"cursor"`
				ChannelType string   `json:"channel_type"`
				Target      string   `json:"target"`
				Message     string   `json:"message"`
				Broadcast   bool     `json:"broadcast"`
				Files       []string `json:"files"`
				Voice       bool     `json:"voice"`
				WithText    bool     `json:"with_text"`
				Say         string   `json:"say"`
				VoiceID     string   `json:"voice_id"`
			}
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, fmt.Errorf("bad arguments: %v", err)
			}
			switch strings.ToLower(strings.TrimSpace(a.Action)) {
			case "channels":
				if err := discoveryRefused(ctx, env); err != nil {
					return nil, err
				}
				return g.discover(ctx, a.Query, a.Cursor, a.ChannelType)
			case "channel_info":
				if err := discoveryRefused(ctx, env); err != nil {
					return nil, err
				}
				return g.inspectChannel(ctx, a.Target)
			case "list":
				return map[string]any{"targets": g.targets()}, nil
			case "", "send":
			default:
				return nil, fmt.Errorf("unknown action %q: send, list, channels or channel_info", a.Action)
			}
			if env != nil {
				ctx = messaging.WithSession(ctx, env.Session)
				if why := tools.UntrustedWhy(ctx, env); why != "" {
					ctx = messaging.WithUntrusted(ctx, why)
				}
			}
			if strings.EqualFold(strings.TrimSpace(a.Target), "here") {
				t, err := hereTarget(ctx, env)
				if err != nil {
					return nil, err
				}
				a.Target = t
			}
			files, err := SendFiles(ctx, env, a.Files)
			if err != nil {
				return nil, err
			}
			req := messaging.Request{Target: a.Target, Text: a.Message, Broadcast: a.Broadcast, Files: files}
			if a.Voice {
				req.Voice = &messaging.Voice{Say: a.Say, WithText: a.WithText, VoiceID: strings.TrimSpace(a.VoiceID)}
			} else if strings.TrimSpace(a.VoiceID) != "" {
				return nil, errors.New("voice_id goes with voice: true")
			}
			sent, err := g.Send(ctx, req)
			if err != nil {
				return nil, err
			}
			out := map[string]any{"success": true, "platform": sent.Platform, "chat_id": sent.Channel, "message_id": sent.TS}
			if len(files) > 0 {
				out["files"] = len(files)
			}
			if sent.Home {
				out["note"] = fmt.Sprintf("Sent to slack home channel (chat_id: %s)", sent.Channel)
			}
			return out, nil
		}}
}

// MaxSendFiles is the most files one message carries.
const MaxSendFiles = 4

// SendFiles reads the files a send names (send_message files) under the agent's read rules. A
// send a person approved runs only on the files as the card showed them: a file changed since
// (its sha256 bound as file_sha256:<path>) is refused.
func SendFiles(ctx context.Context, env *tools.Env, paths []string) ([]messaging.File, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if len(paths) > MaxSendFiles {
		return nil, fmt.Errorf("at most %d files per message", MaxSendFiles)
	}
	out := []messaging.File{}
	for _, p := range paths {
		data, display, err := tools.ReadAgentFile(env, p, MaxUpload)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		hash := hex.EncodeToString(sum[:])
		if want := messaging.Bound(ctx, BindFile+p); want != "" && want != hash {
			return nil, fmt.Errorf("%w: %s changed after the owner approved sending it; it is not sent", messaging.ErrBlocked, display)
		}
		out = append(out, messaging.File{Name: path.Base(display), Path: p, Data: data, SHA256: hash})
	}
	return out, nil
}

// BindFile prefixes the approval binding of a file a send carries (its sha256).
const BindFile = "file_sha256:"

// hereTarget is the conversation the tool was called from, as a send_message target. A DM is one
// conversation, but the person may have written in a thread of it: then "here" is that thread, where
// the turn's own reply goes too (the turn's input names it).
func hereTarget(ctx context.Context, env *tools.Env) (string, error) {
	if env == nil {
		return "", errors.New(`target "here" is the conversation you are in: there is none here`)
	}
	conv := env.Session
	if env.Conversation != nil {
		if c := env.Conversation(env.Session); c != "" {
			conv = c
		}
	}
	channel, thread, ok := Origin(conv)
	if !ok {
		return "", errors.New(`target "here" is a Slack conversation's: this one is not (name a target)`)
	}
	if thread == "" && strings.HasPrefix(channel, "D") {
		if in, ok := messaging.InputOf(ctx); ok {
			thread = in.Thread
		}
	}
	if thread == "" {
		return "slack:" + channel, nil
	}
	return "slack:" + channel + ":" + thread, nil
}

const sendDescription = `Send a message to Slack, or list the targets you may use.

Targets: 'slack' (the home channel), 'slack:<channel id>' for a channel you have a conversation in, 'slack:<channel id>:<thread ts>' for a thread you are in, or 'slack:<user id>' for an allowed user's DM. Call action 'list' to see known targets. Use 'channels' to discover Slack-visible channel IDs and names (query filters one page; follow next_cursor until has_more is false), then 'channel_info' with the exact target ID to check current metadata and runtime policy. By default it lists public channels and the private channels you are a member of (is_private: true); channel_type public_channel or private_channel narrows it. To read a channel's recent messages use ` + ReadTool + `. Discovery never joins channels or grants permission to send; metadata is not a delivery receipt. Your reply in this conversation reaches it anyway: use this only to post somewhere else, or to send files (files: up to 4 paths from your home or shared space, 100 MB each; target 'here' is this conversation). @channel, @here, @everyone and user groups are never pinged unless you set broadcast and the agent is granted it.`

const sendSchema = `{"type":"object","properties":{
"action":{"type":"string","enum":["send","list","channels","channel_info"],"description":"send (default), list known targets, channels to discover channels, or channel_info to check an exact channel ID."},
"target":{"type":"string","description":"'here' (this conversation), 'slack' (home channel), 'slack:<channel>', 'slack:<channel>:<thread_ts>' or 'slack:<user id>'; on Telegram too, 'telegram' (its home chat) or 'telegram:<chat id>' (list shows them)."},
"query":{"type":"string","description":"channels: case-insensitive channel-name substring, optionally starting with #; filters this page only."},
"cursor":{"type":"string","description":"channels: next_cursor from the preceding page; continue even if there were no matches."},
"channel_type":{"type":"string","enum":["public_channel","private_channel"],"description":"channels: leave it out for public channels and the private channels you are a member of; public_channel or private_channel for one kind only."},
"message":{"type":"string","description":"The message (Markdown)."},
"files":{"type":"array","items":{"type":"string"},"description":"Files to post with the message (images, videos, PDFs…): paths in your home or shared space, up to 4. The message may be empty then. Slack only."},
"broadcast":{"type":"boolean","description":"Ping @channel, @here, @everyone or a user group the message names. Refused unless the agent is granted broadcasts; leave it out otherwise."},
"voice":{"type":"boolean","description":"Send the message as a voice note in your voice (when you have one). Slack and Telegram."},
"with_text":{"type":"boolean","description":"voice: post the message's text with the audio."},
"say":{"type":"string","description":"voice: what to speak, when it should differ from the message."},
"voice_id":{"type":"string","description":"voice: another voice for this message only, when the person asked for a specific one (an ElevenLabs voice id); never a personal voice clone."}
}}`

func (g *Gateway) known() []string {
	if g.o.Channels == nil {
		return nil
	}
	return g.o.Channels()
}

func (g *Gateway) targets() []map[string]string {
	out := []map[string]string{}
	if g.o.HomeChannel != "" {
		out = append(out, map[string]string{"target": "slack", "description": "the home channel (" + g.o.HomeChannel + ")"})
	}
	for _, c := range g.known() {
		if c != g.o.HomeChannel {
			out = append(out, map[string]string{"target": "slack:" + c, "description": "a conversation you have had"})
		}
	}
	for _, u := range g.Policy().AllowedUsers {
		out = append(out, map[string]string{"target": "slack:" + u, "description": "a DM with an allowed user"})
	}
	g.mu.Lock()
	more := g.elsewhereTargets
	g.mu.Unlock()
	if more != nil {
		out = append(out, more()...)
	}
	return out
}

var _ sched.Deliverer = (*Gateway)(nil)
var _ messaging.Messenger = (*Gateway)(nil)

// quarantineSend is the information-flow rule for a message the agent sends on its own from a
// tainted run (docs/needletail.md §7): back to its own conversation (the runtime-known origin) it
// is a reply, allowed; anywhere else it needs a person's approval; a broadcast is refused.
func (g *Gateway) quarantineSend(ctx context.Context, target messaging.Target, broadcast bool) error {
	if messaging.Endorsed(ctx) != "" {
		return nil // a send a person approved: the approval endorses it
	}
	session := messaging.SessionOf(ctx)
	why := messaging.UntrustedWhy(ctx)
	if why == "" && g.o.Untrusted != nil && g.o.Untrusted(session) {
		why = messaging.UntrustedConversation
	}
	if why == "" {
		return nil
	}
	if broadcast {
		return messaging.Deferred("a broadcast", why)
	}
	if g.inside(target) {
		return nil // approvals.marked internal: an audience the owner configured
	}
	elsewhere := messaging.NeedsApproval("send_message to "+target.String()+" (outside this conversation)", why)
	channel, thread, ok := Origin(g.root(session))
	if !ok {
		return elsewhere
	}
	dest := target.Channel
	if strings.HasPrefix(channel, "D") {
		if in, ok := messaging.InputOf(ctx); ok {
			thread = in.Thread
		}
	}
	if target.User != "" {
		if !strings.HasPrefix(channel, "D") {
			return elsewhere
		}
		person, err := g.dmUser(channel)
		if err != nil || person != target.User {
			return elsewhere
		}
		dest = channel
	} else if dest == "" {
		dest = g.o.HomeChannel
	}
	if dest != channel || target.Thread != thread {
		return elsewhere
	}
	return nil
}

// inside is whether target reaches only an audience the owner configured, under approvals.marked
// internal: the home channel (any thread of it) or the DM of a person allowed_users names. A
// tainted run's message there goes without a person (docs/needletail.md §7, "Marked runs").
func (g *Gateway) inside(target messaging.Target) bool {
	if !g.o.Internal {
		return false
	}
	users := g.Policy().AllowedUsers
	if target.User != "" {
		return slices.Contains(users, target.User)
	}
	switch channel := target.Channel; {
	case channel == "" || channel == g.o.HomeChannel:
		return g.o.HomeChannel != ""
	case strings.HasPrefix(channel, "D"):
		person, err := g.dmUser(channel)
		return err == nil && slices.Contains(users, person)
	}
	return false
}

// deliveryTarget is a scheduled delivery's target as the messaging policy reads it: a user id
// is their DM.
func deliveryTarget(t sched.Target) messaging.Target {
	if u := userIDRe.FindStringSubmatch(t.Channel); u != nil {
		return messaging.Target{Platform: "slack", User: u[1]}
	}
	return messaging.Target{Platform: "slack", Channel: t.Channel, Thread: t.Thread}
}

// Admits implements sched.Admitter: a marked run's report goes to d's target without a person
// (deliveryQuarantine finds nothing holding it). Deliver checks again.
func (g *Gateway) Admits(ctx context.Context, d sched.Delivery) bool {
	return d.Target.Platform == "slack" && g.deliveryQuarantine(ctx, d) == ""
}

// deliveryQuarantine is why a scheduled report waits for a person ("" when it goes): its run's
// mark, unless a person approved it or, under approvals.marked internal, it goes where its repo
// job says or to an audience the owner configured.
func (g *Gateway) deliveryQuarantine(ctx context.Context, d sched.Delivery) string {
	if messaging.Endorsed(ctx) != "" {
		return "" // a held report a person approved
	}
	why := messaging.UntrustedWhy(ctx)
	if why == "" && g.o.Untrusted != nil && g.o.Untrusted(d.Session) {
		why = messaging.UntrustedConversation
	}
	if why != "" && g.o.Internal && (d.Trusted || g.inside(deliveryTarget(d.Target))) {
		return ""
	}
	return why
}
