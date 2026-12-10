package whatsapp

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// faststart is data with its moov box moved ahead of its media (what ffmpeg's -movflags +faststart
// and qt-faststart do), its chunk offsets shifted to match. A phone plays a WhatsApp video while it
// downloads (the upload's streaming sidecar says it can): with the header at the end there is
// nothing to play until the whole file is in, and some phones show the video as broken. data comes
// back unchanged when moov already leads, when the file is anything it cannot move safely
// (fragmented, a compressed moov, a malformed box, an offset that would no longer fit) or when it
// is not an MP4 at all: the file is still sent, as it was.
func faststart(data []byte) []byte {
	type span struct {
		typ        string
		start, end int
		toEnd      bool // its size field is 0: it runs to the end of the file
	}
	var top []span
	for at := 0; at < len(data); {
		if len(data)-at < 8 {
			return data
		}
		size, header := uint64(binary.BigEndian.Uint32(data[at:])), uint64(8)
		toEnd := size == 0
		switch size {
		case 0:
			size = uint64(len(data) - at)
		case 1:
			if len(data)-at < 16 {
				return data
			}
			size, header = binary.BigEndian.Uint64(data[at+8:]), 16
		}
		if size < header || size > uint64(len(data)-at) {
			return data
		}
		top = append(top, span{string(data[at+4 : at+8]), at, at + int(size), toEnd})
		at += int(size)
	}
	mdat, moov := -1, -1
	for i, s := range top {
		switch s.typ {
		case "mdat":
			if mdat < 0 {
				mdat = i
			}
		case "moov":
			if moov >= 0 {
				return data // two headers: not one this knows how to move
			}
			moov = i
		case "moof", "sidx", "styp":
			return data // fragmented: its offsets are relative, and it streams already
		}
	}
	if mdat < 0 || moov < 0 || moov < mdat || top[moov].toEnd {
		return data // moved ahead, a moov that runs to the end would swallow the media
	}
	from, to := top[mdat].start, top[moov].start // the bytes that move down by the header's size
	head := append([]byte(nil), data[top[moov].start:top[moov].end]...)
	shift := uint64(len(head))
	_, body := boxBody(head)
	if child(body, "cmov") != nil {
		return data
	}
	ok := true
	boxes(body, func(typ string, trak []byte) bool {
		if typ != "trak" {
			return true
		}
		stbl := child(child(child(trak, "mdia"), "minf"), "stbl")
		found := false
		boxes(stbl, func(typ string, b []byte) bool {
			if typ != "stco" && typ != "co64" {
				return true
			}
			found = true
			if !shiftOffsets(b, typ == "co64", uint64(from), uint64(to), shift) {
				ok = false
				return false
			}
			return true
		})
		if !found {
			ok = false // a track whose chunks it cannot find: leave the file alone
		}
		return ok
	})
	if !ok {
		return data
	}
	out := make([]byte, 0, len(data))
	out = append(out, data[:from]...)
	out = append(out, head...)
	out = append(out, data[from:to]...)
	return append(out, data[top[moov].end:]...)
}

// boxBody is b's header length and body, b one whole box (as faststart cut it).
func boxBody(b []byte) (int, []byte) {
	if binary.BigEndian.Uint32(b) == 1 {
		return 16, b[16:]
	}
	return 8, b[8:]
}

// shiftOffsets adds shift to each chunk offset of an stco (32-bit) or co64 box body that points
// into [from, to): what sat between the first mdat and moov. False, nothing to trust, when the box
// is shorter than its entry count says or a 32-bit offset would overflow.
func shiftOffsets(b []byte, wide bool, from, to, shift uint64) bool {
	if len(b) < 8 {
		return false
	}
	n, width := uint64(binary.BigEndian.Uint32(b[4:8])), uint64(4)
	if wide {
		width = 8
	}
	if n > uint64(len(b)-8)/width {
		return false
	}
	for i := range n {
		p := b[8+i*width:]
		var off uint64
		if wide {
			off = binary.BigEndian.Uint64(p)
		} else {
			off = uint64(binary.BigEndian.Uint32(p))
		}
		if off < from || off >= to {
			continue
		}
		off += shift
		if wide {
			binary.BigEndian.PutUint64(p, off)
		} else {
			if off > math.MaxUint32 {
				return false
			}
			binary.BigEndian.PutUint32(p, uint32(off))
		}
	}
	return true
}

// thumbSide is the long side of a video's preview picture: WhatsApp's own clients send one about
// this small, carried inside the message.
const thumbSide = 160

// ffmpegThumbnail is a small JPEG of a frame of an MP4 (a second in when it lasts two or more, so
// not a fade-in's black first frame), for the video message's preview. nil when ffmpeg is not on
// this host or fails: the video is sent without one, which every client still plays (phones show
// a blank tile until it loads).
func ffmpegThumbnail(ctx context.Context, data []byte, seconds uint32) []byte {
	bin := ffmpegPath()
	if bin == "" {
		return nil
	}
	dir, err := os.MkdirTemp("", "stormo-thumb-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in.mp4")
	if os.WriteFile(in, data, 0o600) != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	at := "0"
	if seconds >= 2 {
		at = "1"
	}
	side := strconv.Itoa(thumbSide)
	// what an agent sent, read on the core's host: the MP4 demuxer only (no format guessed from its
	// bytes, so no playlist or concat reaching other files), files only, no external data references,
	// the picture only
	cmd := exec.CommandContext(ctx, bin, "-nostdin", "-v", "error", "-protocol_whitelist", "file", "-f", "mov", "-enable_drefs", "0",
		"-ss", at, "-i", in, "-an", "-sn", "-dn", "-frames:v", "1",
		"-vf", "scale='if(gt(iw,ih),"+side+",-2)':'if(gt(iw,ih),-2,"+side+")'",
		"-f", "image2", "-c:v", "mjpeg", "-q:v", "5", "pipe:1")
	var out bytes.Buffer
	cmd.Stdout = &out
	if cmd.Run() != nil || !bytes.HasPrefix(out.Bytes(), []byte{0xff, 0xd8}) || out.Len() > 64<<10 {
		return nil
	}
	return out.Bytes()
}

// ffmpegPath is ffmpeg on PATH, else where a package manager puts it (an app started from the
// Finder gets a PATH without those), else "".
func ffmpegPath() string {
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	for _, p := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg", "/usr/bin/ffmpeg"} {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}
