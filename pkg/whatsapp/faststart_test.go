package whatsapp

import (
	"bytes"
	"context"
	"encoding/binary"
	"image/jpeg"
	"math"
	"math/rand"
	"testing"
)

// topTypes is data's top-level box types, in order.
func topTypes(data []byte) (out []string) {
	boxes(data, func(typ string, _ []byte) bool {
		out = append(out, typ)
		return true
	})
	return out
}

// chunkOffsets is every stco/co64 entry of data's moov, track by track.
func chunkOffsets(t *testing.T, data []byte) (out []uint64) {
	t.Helper()
	boxes(child(data, "moov"), func(typ string, trak []byte) bool {
		if typ != "trak" {
			return true
		}
		boxes(child(child(child(trak, "mdia"), "minf"), "stbl"), func(typ string, b []byte) bool {
			if typ != "stco" && typ != "co64" {
				return true
			}
			n := int(binary.BigEndian.Uint32(b[4:8]))
			for i := range n {
				if typ == "co64" {
					out = append(out, binary.BigEndian.Uint64(b[8+i*8:]))
				} else {
					out = append(out, uint64(binary.BigEndian.Uint32(b[8+i*4:])))
				}
			}
			return true
		})
		return true
	})
	return out
}

func TestFaststart(t *testing.T) {
	// ffmpeg's default: moov after mdat; moved ahead of it, every chunk still where its offset says
	in := fixture(t, "h264.mp4")
	orig := append([]byte(nil), in...)
	out := faststart(in)
	if !bytes.Equal(in, orig) {
		t.Fatal("faststart changed its input")
	}
	if got := topTypes(out); len(got) < 3 || got[1] == "mdat" || indexOf(got, "moov") > indexOf(got, "mdat") {
		t.Fatalf("boxes after faststart: %v (before %v)", got, topTypes(in))
	}
	if len(out) != len(in) {
		t.Fatalf("size %d, want %d", len(out), len(in))
	}
	before, after := chunkOffsets(t, in), chunkOffsets(t, out)
	if len(before) == 0 || len(before) != len(after) {
		t.Fatalf("chunk offsets: %d before, %d after", len(before), len(after))
	}
	for i := range before {
		if after[i] == before[i] || !bytes.Equal(in[before[i]:before[i]+16], out[after[i]:after[i]+16]) {
			t.Fatalf("chunk %d: %d -> %d does not point at the same bytes", i, before[i], after[i])
		}
	}
	if v, ok := probeMP4(out); !ok || v.Seconds != 2 || v.Width != 64 || v.Height != 112 {
		t.Fatalf("probe after faststart: %+v %v", v, ok)
	}
	if again := faststart(out); !bytes.Equal(again, out) {
		t.Fatal("faststart of a faststart file changed it")
	}

	// already moov first: unchanged
	rot := fixture(t, "rotated.mp4")
	if got := faststart(rot); !bytes.Equal(got, rot) {
		t.Fatal("rotated.mp4 (moov first) changed")
	}

	// 64-bit offsets move too, and what sits after moov stays where it was
	payload := []byte("0123456789abcdef")
	ftyp := box("ftyp", []byte("isom\x00\x00\x02\x00"))
	mdatAt := uint64(len(ftyp)) + 8
	co64 := binary.BigEndian.AppendUint32(make([]byte, 4), 2)
	co64 = binary.BigEndian.AppendUint64(co64, mdatAt)
	co64 = binary.BigEndian.AppendUint64(co64, mdatAt+8)
	moov := box("moov", box("trak", box("mdia", box("minf", box("stbl", box("co64", co64))))))
	tail := box("free", []byte("after"))
	synth := bytes.Join([][]byte{ftyp, box("mdat", payload), moov, tail}, nil)
	got := faststart(synth)
	if offs := chunkOffsets(t, got); len(offs) != 2 || offs[0] != mdatAt+uint64(len(moov)) ||
		!bytes.Equal(got[offs[1]:offs[1]+8], payload[8:]) || !bytes.HasSuffix(got, tail) {
		t.Fatalf("co64: offsets %v in %q", offs, got)
	}

	// anything it cannot move safely comes back as it was
	cmov := bytes.Join([][]byte{ftyp, box("mdat", payload), box("moov", box("cmov", []byte("z")))}, nil)
	noChunks := bytes.Join([][]byte{ftyp, box("mdat", payload), box("moov", box("trak", box("mdia")))}, nil)
	shortStco := bytes.Join([][]byte{ftyp, box("mdat", payload),
		box("moov", box("trak", box("mdia", box("minf", box("stbl", box("stco", []byte{0, 0, 0, 0, 0, 0, 0, 9}))))))}, nil)
	frag := bytes.Join([][]byte{ftyp, box("mdat", payload), box("moof"), moov}, nil)
	for name, data := range map[string][]byte{
		"empty": nil, "pdf": []byte("%PDF-1.7\n"), "cmov": cmov, "no chunk table": noChunks,
		"short stco": shortStco, "fragmented": frag, "cut": synth[:len(synth)-3],
		"two moov": bytes.Join([][]byte{ftyp, box("mdat", payload), moov, moov}, nil),
		// a last moov whose size field is 0 (to the end): moved ahead it would swallow the media
		"moov to the end": bytes.Join([][]byte{ftyp, box("mdat", payload), append([]byte{0, 0, 0, 0}, moov[4:]...)}, nil),
	} {
		if got := faststart(data); !bytes.Equal(got, data) {
			t.Errorf("%s: changed", name)
		}
	}
	for i := range in {
		faststart(in[:i]) // never panics
	}
	rng := rand.New(rand.NewSource(2))
	for range 2000 {
		b := make([]byte, rng.Intn(256))
		rng.Read(b)
		faststart(append(append([]byte(nil), ftyp...), b...))
	}
}

func TestShiftOffsetsOverflow(t *testing.T) {
	b := binary.BigEndian.AppendUint32(make([]byte, 4), 1)
	b = binary.BigEndian.AppendUint32(b, math.MaxUint32-4)
	if shiftOffsets(b, false, 0, math.MaxUint64, 10) {
		t.Fatal("a 32-bit offset past 4 GiB was taken")
	}
}

func FuzzFaststart(f *testing.F) {
	for _, name := range []string{"h264.mp4", "rotated.mp4", "hevc.mp4"} {
		f.Add(fixture(f, name))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		out := faststart(data)
		if len(out) != len(data) {
			t.Fatalf("size %d -> %d", len(data), len(out))
		}
	})
}

func TestFFmpegThumbnail(t *testing.T) {
	if ffmpegPath() == "" {
		t.Skip("no ffmpeg on this host")
	}
	j := ffmpegThumbnail(context.Background(), faststart(fixture(t, "h264.mp4")), 2)
	img, err := jpeg.Decode(bytes.NewReader(j))
	if err != nil {
		t.Fatalf("thumbnail: %v (%d bytes)", err, len(j))
	}
	if b := img.Bounds(); b.Dy() != thumbSide || b.Dx() > thumbSide {
		t.Fatalf("thumbnail %v, want long side %d", b, thumbSide)
	}
	if ffmpegThumbnail(context.Background(), []byte("not a video"), 1) != nil {
		t.Fatal("a thumbnail of nothing")
	}
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}
