package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/camfinc/stormo/internal/needletail/messaging"
	"github.com/camfinc/stormo/internal/needletail/voice"
	"github.com/camfinc/stormo/pkg/elevenlabs"
)

// maxCoreVoice is the largest voice note (base64) a core call carries: under the core's 4 MiB
// tools/call bound with room for the rest.
const maxCoreVoice = 3<<20 + 512<<10

// prepareCoreCall is the runtime's half of a core call the model makes (mcp.Client.Prepare): a
// whatsapp_send with voice: true is spoken here, in the agent's voice and through the same pass as
// a voice reply (redacted, speakable, within the longest note), and the core posts the note it is
// given in _meta (Ogg Opus). Refused, so the agent sends text: no voice, a scheduled run (its
// delivery is written), a send that would wait for a person (a voice message is not offered for
// approval), or one with an image.
func (rt *runtime) prepareCoreCall(ctx context.Context, name string, args json.RawMessage, gated bool) (map[string]string, error) {
	if name != "whatsapp_send" {
		return nil, nil
	}
	var a struct {
		Text     string `json:"text"`
		Image    string `json:"image"`
		Voice    bool   `json:"voice"`
		WithText bool   `json:"with_text"`
		Say      string `json:"say"`
	}
	if json.Unmarshal(args, &a) != nil || !a.Voice {
		return nil, nil // the core answers bad arguments; a written send needs nothing here
	}
	switch {
	case rt.speaker == nil:
		return nil, fmt.Errorf("%w: you have no voice: send it as text", messaging.ErrRefused)
	case messaging.Scheduled(ctx):
		return nil, fmt.Errorf("%w: a scheduled run does not speak: send it as text", messaging.ErrRefused)
	case gated:
		return nil, fmt.Errorf("%w: a voice message is not offered for approval: send it as text", messaging.ErrRefused)
	case a.Image != "":
		return nil, errors.New("send a voice note or an image, not both")
	}
	spoken, withText, err := rt.speaker.Prepare(rt.red.Redact(a.Text), voice.Request{Say: rt.red.Redact(a.Say), WithText: a.WithText})
	if err != nil {
		return nil, err
	}
	audio, err := rt.speaker.Speak(ctx, spoken, elevenlabs.FormatOpus)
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
	return meta, nil
}
