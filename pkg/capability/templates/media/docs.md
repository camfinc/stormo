Give one video or audio file (`files: ["/shared/<layer>/…/clip.mp4"]`; or, from an upload you were
sent, attach it to the job). Pick the operation with `op`:

- `probe`: duration, size, resolution, fps, codecs, whether it has audio.
- `qa`: probe plus integrated loudness and `count` stills spread across it (default 3) and a
  contact sheet: look at the sheet before you deliver a render.
- `stills`: PNG frames at the seconds in `at`, or `count` of them spread across it, with a contact
  sheet.
- `loudness`: integrated loudness (LUFS), true peak (dBTP) and loudness range.
- `master`: a copy normalized to `lufs` (default -16) under `true_peak` (default -1.5) with a
  two-pass loudnorm; the video stream is copied as it is.
- `cover_candidates`: the video's strongest moments for a cover (scene cuts and samples, scored
  for sharpness, contrast and exposure; black, blown-out and look-alike frames left out) as a
  labelled contact sheet (`#n time`) and their times and scores. Look at the sheet and pick the
  moment that tells the story; scores only break ties.
- `cover`: the frame at `at` (or the best scored one) fitted to each of `formats` as a JPEG:
  `fit` crop or blur (the whole frame over a blurred copy of itself), `focus` to move a crop
  toward the subject. Clean frames: put words on them with an HTML page (the browser's page
  rendering) if you need them.

Two files, one named by the input (the other is the video):

- `overlay`: put an image (a logo, a watermark) on a video someone sent, unchanged otherwise. Hand
  over the video and the image and name the image with `image` (its file name). `corner` places it
  (top-left by default; top-right, bottom-left, bottom-right, top, bottom, center) `margin` pixels in
  (default 4% of the width), or `x`/`y` in pixels; `width` in pixels or as a fraction of the video's
  (default 0.22), its proportions kept; `radius` rounds its corners (pixels), `opacity` from 0 to 1.
  Every frame goes through once with its timestamp, and the audio is copied as it is: use this, not a
  render project, to brand a clip. Answers `placed` and `frames` against `source_frames`.
- `compare`: does an edit still show its source? Hand over both and name the original with `source`.
  Each frame of the edit is matched to the source's frames around its moment: `jumps` are runs of
  frames showing another moment (`off` frames away; a jump back then forward is a stutter or flicker
  stills never show), `extra_frames_end` a frozen or added tail, `missing_source_frames_*` what a trim
  left out, `verdict` it in words and `ok` when none. Run it on every edit of someone's video before
  you deliver it, and whenever they say it cuts, stutters or flickers.

Answers carry what was measured and `files`, the names written to your output folder.
