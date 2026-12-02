package whatsapp

import (
	"encoding/binary"
	"math"
)

// mp4Video is what an MP4's header says of a video WhatsApp plays in the chat: its length and its
// size as shown (a phone's rotated recording swapped).
type mp4Video struct {
	Seconds       uint32
	Width, Height uint32
}

// probeMP4 reads data's MP4 header (ftyp, then moov wherever it is, before or after mdat): ok when
// it has a video track and every video track is H.264 (avc1/avc3) and every sound track AAC (mp4a),
// what every WhatsApp client plays. Anything it cannot tell (another codec, no moov, a malformed
// box) is not ok: the caller sends it as a document. Bounded on any input: each box is checked
// against its parent before it is read, and only the fixed path moov/trak/mdia/minf/stbl/stsd is
// descended.
func probeMP4(data []byte) (v mp4Video, ok bool) {
	var ftyp, moov []byte
	boxes(data, func(typ string, body []byte) bool {
		switch typ {
		case "ftyp":
			if ftyp == nil {
				ftyp = body
			}
		case "moov":
			if moov == nil {
				moov = body
			}
		}
		return true
	})
	if ftyp == nil || moov == nil {
		return v, false
	}
	var timescale, duration uint64
	video, playable := false, true
	boxes(moov, func(typ string, body []byte) bool {
		switch typ {
		case "mvhd":
			timescale, duration = mvhd(body)
		case "trak":
			t := track(body)
			switch t.handler {
			case "vide":
				if t.codec != "avc1" && t.codec != "avc3" {
					playable = false
				}
				if !video {
					video, v.Width, v.Height = true, t.width, t.height
				}
			case "soun":
				if t.codec != "mp4a" {
					playable = false
				}
			}
		}
		return true
	})
	if !video || !playable {
		return mp4Video{}, false
	}
	if timescale > 0 && duration > 0 {
		// to the nearest second, at least 1: what a player shows
		s := duration / timescale
		if duration%timescale*2 >= timescale { // timescale is a uint32: no overflow
			s++
		}
		v.Seconds = uint32(min(max(s, 1), math.MaxUint32))
	}
	return v, true
}

// boxes calls fn with each box of b (its type and body) in order, until fn says stop or a box is
// malformed (shorter than its header, or longer than what is left). A size of 0 runs to b's end, a
// size of 1 is a 64-bit size after the type.
func boxes(b []byte, fn func(typ string, body []byte) bool) {
	for len(b) >= 8 {
		size, header := uint64(binary.BigEndian.Uint32(b)), uint64(8)
		switch size {
		case 0:
			size = uint64(len(b))
		case 1:
			if len(b) < 16 {
				return
			}
			size, header = binary.BigEndian.Uint64(b[8:16]), 16
		}
		if size < header || size > uint64(len(b)) {
			return
		}
		if !fn(string(b[4:8]), b[header:size]) {
			return
		}
		b = b[size:]
	}
}

// child is the body of b's first box of type typ (nil when none).
func child(b []byte, typ string) (found []byte) {
	boxes(b, func(t string, body []byte) bool {
		if t == typ {
			found = body
			return false
		}
		return true
	})
	return found
}

// mvhd is the movie's timescale and duration (0, 0 when the box is short).
func mvhd(b []byte) (timescale, duration uint64) {
	switch {
	case len(b) >= 32 && b[0] == 1:
		return uint64(binary.BigEndian.Uint32(b[20:24])), binary.BigEndian.Uint64(b[24:32])
	case len(b) >= 20 && b[0] == 0:
		return uint64(binary.BigEndian.Uint32(b[12:16])), uint64(binary.BigEndian.Uint32(b[16:20]))
	}
	return 0, 0
}

// mp4Track is one trak: its handler (vide, soun, …), its first sample entry's codec and its size as
// shown.
type mp4Track struct {
	handler, codec string
	width, height  uint32
}

func track(b []byte) (t mp4Track) {
	if h := child(b, "tkhd"); h != nil {
		t.width, t.height = tkhdSize(h)
	}
	mdia := child(b, "mdia")
	if h := child(mdia, "hdlr"); len(h) >= 12 {
		t.handler = string(h[8:12])
	}
	// stsd: version/flags, entry count, then the first sample entry (a box: its type is the codec)
	if stsd := child(child(child(mdia, "minf"), "stbl"), "stsd"); len(stsd) >= 16 {
		t.codec = string(stsd[12:16])
	}
	return t
}

// tkhdSize is a track header's width and height (16.16 fixed point), swapped when its matrix turns
// the picture a quarter (a = 0: rotated 90 or 270 degrees).
func tkhdSize(b []byte) (w, h uint32) {
	base := 24 // version 0: flags, creation, modification, track id, reserved, duration
	if len(b) > 0 && b[0] == 1 {
		base = 36
	}
	// reserved 8, layer 2, alternate group 2, volume 2, reserved 2, then the 3x3 matrix (36), width, height
	if len(b) < base+60 {
		return 0, 0
	}
	a := int32(binary.BigEndian.Uint32(b[base+16:]))
	w = binary.BigEndian.Uint32(b[base+52:]) >> 16
	h = binary.BigEndian.Uint32(b[base+56:]) >> 16
	if a == 0 {
		w, h = h, w
	}
	return w, h
}
