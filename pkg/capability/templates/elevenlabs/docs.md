Narration, sound effects and music on ElevenLabs, paid on the instance's account; the key stays with
the core. `op` picks the work:

- `voices` (free): the account's voices, `{voices: [{id, name, category, labels}]}`; `search` narrows
  it by name. A narration needs a `voice` id from here.
- `tts` (default): `text`, or `text_file` naming a handed-over text file (`files: ["/shared/<layer>/…/vo.txt"]`),
  in `voice`. `model` defaults to `eleven_v4` (audio tags such as `[whispers]` or `[excited]` direct
  the read); `language` forces one (`es`); `stability`, `similarity`, `style`, `speed` tune the
  voice. Writes `<name>.mp3` and `<name>.alignment.json` (`{alignment, normalized_alignment}`:
  per-character start and end times, for captions and word timings).
- `sfx`: a sound from a `prompt` (`seconds` 0.5-30, or left to the model; `loop: true` for a
  seamless loop; `influence` 0-1 how literally). Default model `eleven_text_to_sound_v3`.
- `music`: a bed from a `prompt` (genre, mood, instruments, tempo, structure), `seconds` 3-300,
  instrumental unless `instrumental: false`. Default model `music_v2_5`.

Files go to your `out` folder (name your idea's folder there to land them where the piece lives);
a name already taken becomes `<name>-2…`. Answer: `{files, model, voice, characters, duration_sec,
credits}` as they apply (`credits` when ElevenLabs reports them). Each job is billed when it answers:
re-reading the same text bills again, so fix the text or the settings before asking again. Never
clone or imitate a real person's voice without their consent.
