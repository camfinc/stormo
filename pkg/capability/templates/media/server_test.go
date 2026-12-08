package main

import "testing"

// clip is n synthetic frames, each a distinct moment (a bright bar that moves), unless still.
func clip(n int, still bool) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		f := make([]byte, cmpW*cmpH)
		pos := i % cmpH
		if still {
			pos = 10
		}
		for y := 0; y < cmpH; y++ {
			for x := 0; x < cmpW; x++ {
				if y >= pos && y < pos+6 {
					f[y*cmpW+x] = 220
				} else {
					f[y*cmpW+x] = byte(20 + x)
				}
			}
		}
		out[i] = f
	}
	return out
}

func TestMatchFramesClean(t *testing.T) {
	src := clip(90, false)
	r := matchFrames(src, src, 1, 30)
	if r.Mismatched != 0 || r.ExtraEnd != 0 || r.ExtraStart != 0 || r.MissingEnd != 0 || r.MissingStart != 0 || r.Offset != 0 {
		t.Fatalf("identical clips: %+v", r)
	}
}

func TestMatchFramesJumpBackAndFrozenTail(t *testing.T) {
	src := clip(90, false)
	edit := append([][]byte{}, src...)
	edit[41] = src[33] // one frame a quarter second back, then on again
	edit[60], edit[61] = src[52], src[53]
	for k := 0; k < 4; k++ { // the last picture held four frames past the end
		edit = append(edit, src[89])
	}
	r := matchFrames(edit, src, 1, 30)
	if r.Mismatched != 3 || len(r.Jumps) != 2 {
		t.Fatalf("want 3 mismatched frames in 2 runs, got %+v", r)
	}
	if j := r.Jumps[0]; j.Off != -8 || j.Frames != 1 || j.At != round(41.0/30) {
		t.Fatalf("first jump: %+v", j)
	}
	if j := r.Jumps[1]; j.Off != -8 || j.Frames != 2 {
		t.Fatalf("second jump: %+v", j)
	}
	if r.ExtraEnd != 4 {
		t.Fatalf("want 4 frames past the end, got %+v", r)
	}
}

func TestMatchFramesStillSceneIsNotAJump(t *testing.T) {
	src := clip(60, true)
	if r := matchFrames(src, src, 1, 30); r.Mismatched != 0 {
		t.Fatalf("a still scene matched its neighbours: %+v", r)
	}
}

func TestMatchFramesTrimmedEdit(t *testing.T) {
	src := clip(90, false)
	r := matchFrames(src[10:80], src, 1, 30)
	if r.Mismatched != 0 || r.Offset != 10 || r.MissingStart != 10 || r.MissingEnd != 10 {
		t.Fatalf("a trimmed edit: %+v", r)
	}
}

// unique is n frames that never repeat: a pattern seeded by each frame's index.
func unique(n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		f := make([]byte, cmpW*cmpH)
		x := uint32(i)*2654435761 + 1
		for k := range f {
			x ^= x << 13
			x ^= x >> 17
			x ^= x << 5
			f[k] = byte(x)
		}
		out[i] = f
	}
	return out
}

func TestMatchFramesLongTrim(t *testing.T) {
	src := unique(400)
	r := matchFrames(src[150:350], src, 1, 30) // five seconds cut at the start, far past the window
	if r.Mismatched != 0 || r.Offset != 150 || r.MissingStart != 150 || r.MissingEnd != 50 || r.ExtraEnd != 0 {
		t.Fatalf("a long trim: %+v", r)
	}
}

func TestNamed(t *testing.T) {
	files := []string{"/shared/group/logo.png", "/job/uploads/video.mp4"}
	img, vid, err := named(files, "logo.png", "image", "the image")
	if err != nil || img != files[0] || vid != files[1] {
		t.Fatalf("got %q %q %v", img, vid, err)
	}
	if _, _, err := named(files, "other.png", "image", "the image"); err == nil {
		t.Fatal("a name not handed over was taken")
	}
	if _, _, err := named(files[:1], "logo.png", "image", "the image"); err == nil {
		t.Fatal("one file was enough")
	}
	if _, _, err := named(files, "", "image", "the image"); err == nil {
		t.Fatal("no name was enough")
	}
}
