package whatsapp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

// The fixtures are real ffmpeg output (ffmpeg 8, -map_metadata -1 -fflags +bitexact):
//   - h264.mp4: 64x112 H.264 + AAC, 2 s, moov after mdat (ffmpeg's default)
//   - rotated.mp4: stored 112x64 H.264, display rotation 90 (stream copy), moov first (+faststart)
//   - hevc.mp4: 64x112 H.265 (hvc1), 1 s
func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// box builds one MP4 box.
func box(typ string, body ...[]byte) []byte {
	b := bytes.Join(body, nil)
	out := binary.BigEndian.AppendUint32(nil, uint32(8+len(b)))
	return append(append(out, typ...), b...)
}

func TestProbeMP4(t *testing.T) {
	for _, c := range []struct {
		file    string
		ok      bool
		seconds uint32
		w, h    uint32
	}{
		{"h264.mp4", true, 2, 64, 112},
		{"rotated.mp4", true, 1, 64, 112}, // stored 112x64, shown upright
		{"hevc.mp4", false, 0, 0, 0},      // not every client plays HEVC: a document
	} {
		v, ok := probeMP4(fixture(t, c.file))
		if ok != c.ok || v.Seconds != c.seconds || v.Width != c.w || v.Height != c.h {
			t.Errorf("%s: %+v ok=%v, want %d s %dx%d ok=%v", c.file, v, ok, c.seconds, c.w, c.h, c.ok)
		}
	}
	// not an MP4, or one without a header it can read
	for name, data := range map[string][]byte{
		"empty":         nil,
		"pdf":           []byte("%PDF-1.7\n"),
		"ftyp only":     box("ftyp", []byte("isom\x00\x00\x02\x00")),
		"moov only":     box("moov", box("mvhd", make([]byte, 100))),
		"zero-size box": append(box("ftyp", []byte("isom")), 0, 0, 0, 0, 'm', 'o', 'o', 'v'),
		"64-bit lie":    append(box("ftyp", []byte("isom")), 0, 0, 0, 1, 'm', 'o', 'o', 'v', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff),
		"short 64-bit":  append(box("ftyp", []byte("isom")), 0, 0, 0, 1, 'm', 'o', 'o', 'v', 0),
		"size < header": append(box("ftyp", []byte("isom")), 0, 0, 0, 4, 'm', 'o', 'o', 'v'),
		"child too long": append(box("ftyp", []byte("isom")),
			box("moov", []byte{0, 0, 0x10, 0, 't', 'r', 'a', 'k'})...),
		"no video track": append(box("ftyp", []byte("isom")), box("moov", box("trak",
			box("mdia", box("hdlr", make([]byte, 8), []byte("soun")),
				box("minf", box("stbl", box("stsd", make([]byte, 8), box("mp4a")))))))...),
	} {
		if v, ok := probeMP4(data); ok {
			t.Errorf("%s: ok (%+v)", name, v)
		}
	}
	// a cut file never panics and is never taken for a whole one it isn't
	for _, name := range []string{"h264.mp4", "rotated.mp4", "hevc.mp4"} {
		data := fixture(t, name)
		for i := range data {
			probeMP4(data[:i])
		}
	}
	rng := rand.New(rand.NewSource(1))
	for range 2000 {
		b := make([]byte, rng.Intn(256))
		rng.Read(b)
		probeMP4(append(box("ftyp", []byte("isom")), b...))
	}
}

func FuzzProbeMP4(f *testing.F) {
	for _, name := range []string{"h264.mp4", "rotated.mp4", "hevc.mp4"} {
		f.Add(fixture(f, name))
	}
	f.Add([]byte{0, 0, 0, 1, 'f', 't', 'y', 'p', 0, 0, 0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		probeMP4(data) // never panics, never loops
	})
}

func TestSendFile(t *testing.T) {
	c := open(t, Policy{Enabled: true, Groups: []string{group.String()}}, func(context.Context, string, string) (string, error) { return "", nil })
	c.connected = func() bool { return true }
	var kinds []whatsmeow.MediaType
	var uploaded []byte
	var thumbOf []byte
	c.thumbnail = func(_ context.Context, mp4 []byte, seconds uint32) []byte {
		if seconds != 2 {
			t.Errorf("thumbnail asked at %d s", seconds)
		}
		thumbOf = mp4
		return []byte("\xff\xd8jpeg")
	}
	c.upload = func(_ context.Context, data []byte, kind whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		uploaded = data
		// the upload happens before the account's lane is taken: a big file never holds up a reply
		if !c.lane.TryLock() {
			t.Fatal("lane held during the upload")
		}
		c.lane.Unlock()
		kinds = append(kinds, kind)
		return whatsmeow.UploadResponse{URL: "https://mmg/x", DirectPath: "/x", MediaKey: []byte("k"), FileLength: uint64(len(data)),
			StreamingSidecar: []byte("sidecar")}, nil
	}
	var sent []*waE2E.Message
	c.send = func(_ context.Context, _ types.JID, m *waE2E.Message) (types.MessageID, error) {
		sent = append(sent, m)
		return types.MessageID(fmt.Sprintf("out-%d", len(sent))), nil
	}
	ctx := context.Background()

	// an H.264 MP4: a video that plays in the chat, caption under it
	clip := fixture(t, "h264.mp4")
	ids, as, err := c.SendFile(ctx, group, clip, "crucero.mp4", "El borrador")
	if err != nil || as != "video" || len(ids) != 1 || kinds[0] != whatsmeow.MediaVideo {
		t.Fatalf("video: ids=%v as=%s err=%v kinds=%v", ids, as, err, kinds)
	}
	v := sent[0].GetVideoMessage()
	if v.GetCaption() != "El borrador" || v.GetMimetype() != "video/mp4" || v.GetSeconds() != 2 || v.GetWidth() != 64 || v.GetHeight() != 112 ||
		string(v.GetStreamingSidecar()) != "sidecar" || v.GetFileLength() != uint64(len(clip)) || v.GetDirectPath() != "/x" {
		t.Fatalf("video message = %v", v)
	}
	// its header goes first, so a phone plays it while it streams; the preview is of what is sent
	if types := topTypes(uploaded); indexOf(types, "moov") > indexOf(types, "mdat") || !bytes.Equal(thumbOf, uploaded) ||
		string(v.GetJPEGThumbnail()) != "\xff\xd8jpeg" {
		t.Fatalf("uploaded boxes %v, thumbnail %q", types, v.GetJPEGThumbnail())
	}
	if in, ok := c.accept(ctx, reaction(inGroup("", nil), "out-1", "😍")); !ok || in.Quoted != "[video] El borrador" {
		t.Fatalf("reaction to the video: %+v %v", in, ok)
	}
	// no preview (no ffmpeg on the host): sent all the same
	c.thumbnail = func(context.Context, []byte, uint32) []byte { return nil }
	sent = nil
	if _, as, err := c.SendFile(ctx, group, clip, "a.mp4", ""); err != nil || as != "video" || sent[0].GetVideoMessage().GetJPEGThumbnail() != nil {
		t.Fatalf("without a preview: as=%s err=%v", as, err)
	}
	sent, kinds = nil, nil

	// anything else: a document under its name, its caption a message after it
	sent, kinds = nil, nil
	ids, as, err = c.SendFile(ctx, group, []byte("%PDF-1.7\n"), "/shared/group/docs/Itinerario.pdf", "El itinerario")
	if err != nil || as != "document" || len(ids) != 2 || kinds[0] != whatsmeow.MediaDocument {
		t.Fatalf("document: ids=%v as=%s err=%v kinds=%v", ids, as, err, kinds)
	}
	d := sent[0].GetDocumentMessage()
	if d.GetFileName() != "Itinerario.pdf" || d.GetTitle() != "Itinerario.pdf" || d.GetMimetype() != "application/pdf" || d.GetCaption() != "" ||
		sent[1].GetConversation() != "El itinerario" {
		t.Fatalf("document message = %v, then %v", d, sent[1])
	}
	if in, ok := c.accept(ctx, reaction(inGroup("", nil), ids[0], "👍")); !ok || in.Quoted != "[document] Itinerario.pdf" {
		t.Fatalf("reaction to the document: %+v %v", in, ok)
	}

	// an MP4 not every client plays, or one over MaxVideo: a document too
	for name, data := range map[string][]byte{
		"hevc.mp4":  fixture(t, "hevc.mp4"),
		"large.mp4": append(append([]byte(nil), clip...), box("free", make([]byte, MaxVideo))...),
	} {
		sent = nil
		if _, as, err = c.SendFile(ctx, group, data, name, ""); err != nil || as != "document" ||
			sent[0].GetDocumentMessage().GetMimetype() != "video/mp4" || sent[0].GetDocumentMessage().GetFileName() != name {
			t.Fatalf("%s: as=%s err=%v sent=%v", name, as, err, sent)
		}
	}

	// a long caption follows as messages; an unknown type is what its bytes look like
	sent = nil
	long := strings.Repeat("x", maxCaption+1)
	if ids, _, err = c.SendFile(ctx, group, clip, "a.mp4", long); err != nil || len(ids) != 2 || sent[0].GetVideoMessage().GetCaption() != "" ||
		sent[1].GetConversation() != long {
		t.Fatalf("long caption: ids=%v err=%v", ids, err)
	}
	sent = nil
	if _, _, err = c.SendFile(ctx, group, []byte("plain words"), "notes.xyz\x07", ""); err != nil ||
		sent[0].GetDocumentMessage().GetMimetype() != "text/plain" || sent[0].GetDocumentMessage().GetFileName() != "notes.xyz" {
		t.Fatalf("unknown type: err=%v sent=%v", err, sent)
	}
	if _, _, err = c.SendFile(ctx, group, nil, "x.pdf", ""); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty file: %v", err)
	}
	// an upload that runs out of time is told apart: nothing reached the chat
	c.upload = func(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
		return whatsmeow.UploadResponse{}, context.DeadlineExceeded
	}
	sent = nil
	if _, _, err = c.SendFile(ctx, group, clip, "a.mp4", ""); !errors.Is(err, ErrUpload) || !errors.Is(err, context.DeadlineExceeded) || len(sent) != 0 {
		t.Fatalf("upload timeout: %v (sent %d)", err, len(sent))
	}
	c.connected = func() bool { return false }
	if _, _, err = c.SendFile(ctx, group, clip, "a.mp4", ""); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("unlinked: %v", err)
	}
}

func TestFileName(t *testing.T) {
	for in, want := range map[string]string{
		"/shared/group/handoffs/a b.mp4":  "a b.mp4",
		`C:\x\y.pdf`:                      "y.pdf",
		"":                                "file",
		"/":                               "file",
		"bad\nname.txt":                   "badname.txt",
		strings.Repeat("é", 300) + ".pdf": strings.Repeat("é", 196) + ".pdf",
	} {
		if got := fileName(in); got != want {
			t.Errorf("fileName(%q) = %q, want %q", in, got, want)
		}
	}
}
