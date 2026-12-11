package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/voice"
	"github.com/camfinc/stormo/pkg/elevenlabs"
)

// maxCoreVoice is the largest voice note (base64) a core call carries: under the core's 4 MiB
// tools/call bound with room for the rest.
const maxCoreVoice = 3<<20 + 512<<10

// prepareCoreCall is the runtime's half of a core call the model makes (mcp.Client.Prepare): a
// whatsapp_send with voice: true is spoken here, in the agent's voice (or voice_id's, for that note
// only, under voice.Speaker.Allow) and through the same pass as
// a voice reply (redacted, speakable, within the longest note), and the core posts the note it is
// given in _meta (Ogg Opus). Refused, so the agent sends text: no voice; a turn no person asked in
// (unattended: what it sends on its own is written); a send that would wait for a person (a voice
// message is not offered for approval); or one with an image.
func (rt *runtime) prepareCoreCall(ctx context.Context, name string, args json.RawMessage, gated bool) (map[string]string, error) {
	if name != "whatsapp_send" {
		return nil, nil
	}
	var a struct {
		Text     string `json:"text"`
		Image    string `json:"image"`
		File     string `json:"file"`
		Voice    bool   `json:"voice"`
		WithText bool   `json:"with_text"`
		Say      string `json:"say"`
		VoiceID  string `json:"voice_id"`
	}
	if json.Unmarshal(args, &a) != nil || !a.Voice {
		return nil, nil // the core answers bad arguments; a written send needs nothing here
	}
	switch {
	case rt.speaker == nil:
		return nil, fmt.Errorf("%w: you have no voice: send it as text", messaging.ErrRefused)
	case rt.unattended(ctx):
		return nil, fmt.Errorf("%w: a voice note goes only where a person asked for one, and no person asked in this turn: send it as text", messaging.ErrRefused)
	case gated:
		return nil, fmt.Errorf("%w: a voice message is not offered for approval: send it as text", messaging.ErrRefused)
	case a.Image != "" || a.File != "":
		// refused before the note is spoken (and paid for): the core refuses it too
		return nil, errors.New("send one of a voice note, an image or a file, not both")
	}
	q := voice.Request{Say: rt.red.Redact(a.Say), WithText: a.WithText, Voice: strings.TrimSpace(a.VoiceID)}
	if q.Voice != "" {
		// checked before anything is spoken: a voice it may not use is the model's to fix, not a
		// note in the agent's own voice
		if _, err := rt.speaker.Allow(ctx, q.Voice); err != nil {
			return nil, err
		}
	}
	spoken, withText, err := rt.speaker.Prepare(rt.red.Redact(a.Text), q)
	if err != nil {
		return nil, err
	}
	audio, err := rt.speaker.Speak(ctx, q, spoken, elevenlabs.FormatOpus)
	if err != nil {
		rt.logger.Printf("voice: whatsapp_send note not made: %v", err)
		return nil, errors.New("the voice note could not be made right now: send it as text")
	}
	enc := base64.StdEncoding.EncodeToString(audio.Data)
	if len(enc) > maxCoreVoice {
		return nil, errors.New("this voice note is too long to post: say less (say) or send it as text")
	}
	meta := map[string]string{"voice": enc}
	if withText {
		meta["voice_with_text"] = "1"
	}
	if q.Voice != "" {
		meta["voice_id"] = q.Voice // the core posts a voice_id send only when its runtime says it spoke that voice
	}
	return meta, nil
}

// unattended is whether ctx's turn runs with no person asking in it: a scheduled run, an
// approval's outcome, a return or its recovery, or a swarm thread (another agent's message). A
// follow-up a person asked for is not one.
func (rt *runtime) unattended(ctx context.Context) bool {
	if messaging.Scheduled(ctx) || messaging.ApprovalOutcome(ctx) {
		return true
	}
	if e := messaging.ExecutionOf(ctx); e != nil && messaging.BringsBack(e.Kind) {
		return true
	}
	root := messaging.SessionOf(ctx)
	if rt.store != nil {
		if r, ok := rt.store.Root(root); ok {
			root = r
		}
	}
	return strings.HasPrefix(root, "swarm-bus-")
}
