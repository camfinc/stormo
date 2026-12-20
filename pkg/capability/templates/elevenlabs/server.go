// The elevenlabs worker's adapter: narration (text to speech with per-character timings), sound
// effects, music and the account's voices on ElevenLabs, for the capability contract
// (docs/capabilities.md): GET /health, POST /run {job, agent, input, files, out}. The key comes
// from the environment (ELEVENLABS_API_KEY, the capability's secrets:); the agent never holds it.
// Standard library only: the image builds it with no module.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Defaults, from ElevenLabs' model catalog and docs as of December 2026: Eleven v4 leads its
// text-to-speech models; Sound Effects v3 and Music v2.5 replace v2 and v1 (both deprecated).
const (
	defaultTTSModel   = "eleven_v4"
	defaultSFXModel   = "eleven_text_to_sound_v3"
	loopSFXModel      = "eleven_text_to_sound_v2" // the one model that loops
	defaultMusicModel = "music_v2_5"
	defaultFormat     = "mp3_44100_128"
	maxText           = 100000
	maxTextFile       = 1 << 20
	maxAudio          = 256 << 20
)

type job struct {
	Job   int64    `json:"job"`
	Files []string `json:"files"`
	Out   string   `json:"out"`
	Input input    `json:"input"`
}

type input struct {
	Op           string   `json:"op"`
	Text         string   `json:"text"`
	TextFile     string   `json:"text_file"`
	Voice        string   `json:"voice"`
	Model        string   `json:"model"`
	Language     string   `json:"language"`
	Stability    *float64 `json:"stability"`
	Similarity   *float64 `json:"similarity"`
	Style        *float64 `json:"style"`
	Speed        *float64 `json:"speed"`
	Prompt       string   `json:"prompt"`
	Seconds      float64  `json:"seconds"`
	Influence    *float64 `json:"influence"`
	Loop         bool     `json:"loop"`
	Instrumental *bool    `json:"instrumental"`
	Search       string   `json:"search"`
	Format       string   `json:"output_format"`
	Name         string   `json:"name"`
}

type jobError struct {
	code int
	msg  string
}

func (e jobError) Error() string { return e.msg }

func bad(format string, a ...any) error { return jobError{400, fmt.Sprintf(format, a...)} }

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") })
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, r *http.Request) {
		var j job
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&j); err != nil {
			http.Error(w, "body: "+err.Error(), 400)
			return
		}
		out, err := run(r.Context(), j)
		if err != nil {
			code := 422
			var je jobError
			if errors.As(err, &je) {
				code = je.code
			}
			http.Error(w, err.Error(), code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	log.Printf("elevenlabs: listening on :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}

func run(ctx context.Context, j job) (map[string]any, error) {
	key := os.Getenv("ELEVENLABS_API_KEY")
	if key == "" {
		return nil, bad("no ELEVENLABS_API_KEY: add secrets: [ELEVENLABS_API_KEY] to this capability in stormo.yaml (the value comes from the secrets file)")
	}
	c := client{key: key, base: strings.TrimRight(envOr("ELEVENLABS_BASE_URL", "https://api.elevenlabs.io"), "/")}
	in := j.Input
	op := in.Op
	if op == "" {
		op = "tts"
	}
	if op != "voices" && j.Out == "" {
		return nil, bad("no out folder for the audio")
	}
	if in.Format != "" && !format.MatchString(in.Format) {
		return nil, bad("output_format: like mp3_44100_128, pcm_44100 or opus_48000_64")
	}
	switch op {
	case "voices":
		return c.voices(ctx, in.Search)
	case "tts":
		return c.tts(ctx, j)
	case "sfx":
		return c.sfx(ctx, j)
	case "music":
		return c.music(ctx, j)
	}
	return nil, bad("op: tts (default), sfx, music or voices")
}

var (
	format  = regexp.MustCompile(`^(mp3|pcm|opus|ulaw|alaw|wav)_\d+(_\d+)?$`)
	voiceID = regexp.MustCompile(`^[A-Za-z0-9]{8,64}$`)
)

func (c client) voices(ctx context.Context, search string) (map[string]any, error) {
	q := url.Values{"page_size": {"100"}}
	if s := strings.TrimSpace(search); s != "" {
		q.Set("search", s)
	}
	body, _, err := c.do(ctx, http.MethodGet, "/v2/voices?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var res struct {
		Voices []struct {
			ID       string            `json:"voice_id"`
			Name     string            `json:"name"`
			Category string            `json:"category"`
			Labels   map[string]string `json:"labels"`
		} `json:"voices"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, jobError{502, "ElevenLabs answered no voice list"}
	}
	list := []map[string]any{}
	for _, v := range res.Voices {
		list = append(list, map[string]any{"id": v.ID, "name": v.Name, "category": v.Category, "labels": v.Labels})
	}
	return map[string]any{"voices": list}, nil
}

func (c client) tts(ctx context.Context, j job) (map[string]any, error) {
	in := j.Input
	text, err := narration(in, j.Files)
	if err != nil {
		return nil, err
	}
	if !voiceID.MatchString(in.Voice) {
		return nil, bad("voice: a voice id (op: voices lists the account's)")
	}
	model := or(in.Model, defaultTTSModel)
	body := map[string]any{"text": text, "model_id": model}
	if in.Language != "" {
		body["language_code"] = in.Language
	}
	settings := map[string]any{}
	for k, v := range map[string]*float64{"stability": in.Stability, "similarity_boost": in.Similarity, "style": in.Style, "speed": in.Speed} {
		if v != nil {
			settings[k] = *v
		}
	}
	if len(settings) > 0 {
		body["voice_settings"] = settings
	}
	fmtName := or(in.Format, defaultFormat)
	answer, hdr, err := c.do(ctx, http.MethodPost, "/v1/text-to-speech/"+in.Voice+"/with-timestamps?output_format="+fmtName, body)
	if err != nil {
		return nil, err
	}
	var res struct {
		Audio      string          `json:"audio_base64"`
		Alignment  json.RawMessage `json:"alignment"`
		Normalized json.RawMessage `json:"normalized_alignment"`
	}
	if err := json.Unmarshal(answer, &res); err != nil || res.Audio == "" {
		return nil, jobError{502, model + " answered no audio"}
	}
	audio, err := base64.StdEncoding.DecodeString(res.Audio)
	if err != nil {
		return nil, jobError{502, "the audio is not base64"}
	}
	name := safeName(in.Name, "vo")
	file := free(j.Out, name, ext(fmtName))
	if err := os.WriteFile(filepath.Join(j.Out, file), audio, 0o644); err != nil {
		return nil, err
	}
	align := strings.TrimSuffix(file, filepath.Ext(file)) + ".alignment.json"
	raw, _ := json.MarshalIndent(map[string]json.RawMessage{"alignment": orNull(res.Alignment), "normalized_alignment": orNull(res.Normalized)}, "", "  ")
	if err := os.WriteFile(filepath.Join(j.Out, align), append(raw, '\n'), 0o644); err != nil {
		return nil, err
	}
	out := map[string]any{"files": []string{file, align}, "voice": in.Voice, "model": model, "characters": len([]rune(text))}
	if d, ok := lastEnd(res.Alignment); ok {
		out["duration_sec"] = d
	}
	billed(out, hdr)
	return out, nil
}

func (c client) sfx(ctx context.Context, j job) (map[string]any, error) {
	in := j.Input
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil, bad("prompt: the sound to make")
	}
	if in.Seconds != 0 && (in.Seconds < 0.5 || in.Seconds > 30) {
		return nil, bad("seconds: from 0.5 to 30 (left out, the model picks the length)")
	}
	model := in.Model
	if model == "" {
		model = defaultSFXModel
		if in.Loop {
			model = loopSFXModel
		}
	}
	body := map[string]any{"text": prompt, "model_id": model}
	if in.Seconds != 0 {
		body["duration_seconds"] = in.Seconds
	}
	if in.Influence != nil {
		body["prompt_influence"] = *in.Influence
	}
	if in.Loop {
		body["loop"] = true
	}
	return c.audio(ctx, j, "/v1/sound-generation", body, model, "sfx")
}

func (c client) music(ctx context.Context, j job) (map[string]any, error) {
	in := j.Input
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil, bad("prompt: the music to compose (genre, mood, instruments, tempo, structure)")
	}
	if in.Seconds < 3 || in.Seconds > 300 {
		return nil, bad("seconds: from 3 to 300")
	}
	model := or(in.Model, defaultMusicModel)
	instrumental := in.Instrumental == nil || *in.Instrumental
	body := map[string]any{"prompt": prompt, "music_length_ms": int(in.Seconds * 1000), "model_id": model, "force_instrumental": instrumental}
	return c.audio(ctx, j, "/v1/music", body, model, "music")
}

// audio posts body to path, which answers the audio itself, and writes it to the out folder.
func (c client) audio(ctx context.Context, j job, path string, body map[string]any, model, fallback string) (map[string]any, error) {
	fmtName := or(j.Input.Format, defaultFormat)
	audio, hdr, err := c.do(ctx, http.MethodPost, path+"?output_format="+fmtName, body)
	if err != nil {
		return nil, err
	}
	if len(audio) == 0 {
		return nil, jobError{502, model + " answered no audio"}
	}
	file := free(j.Out, safeName(j.Input.Name, fallback), ext(fmtName))
	if err := os.WriteFile(filepath.Join(j.Out, file), audio, 0o644); err != nil {
		return nil, err
	}
	out := map[string]any{"files": []string{file}, "model": model}
	billed(out, hdr)
	return out, nil
}

// narration is the text to speak: text, or a handed-over text file (text_file names it).
func narration(in input, files []string) (string, error) {
	text := in.Text
	if in.TextFile != "" {
		if strings.TrimSpace(text) != "" {
			return "", bad("text or text_file, not both")
		}
		var path string
		for _, f := range files {
			if filepath.Base(f) == filepath.Base(in.TextFile) {
				path = f
			}
		}
		if path == "" {
			return "", bad("text_file %q is not among the files handed over", in.TextFile)
		}
		st, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		if st.Size() > maxTextFile {
			return "", bad("text_file is over 1 MB")
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		text = string(b)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", bad("text: what to say (or text_file: a handed-over text file)")
	}
	if n := len([]rune(text)); n > maxText {
		return "", bad("text: %d characters, %d at most in one job: split it", n, maxText)
	}
	return text, nil
}

type client struct {
	key, base string
}

// do sends one request; a rate limit or the API's own trouble (429, 500, 503) is retried twice:
// ElevenLabs bills only what it answers.
func (c client) do(ctx context.Context, method, path string, body any) ([]byte, http.Header, error) {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(raw))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("xi-api-key", c.key)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, nil, fmt.Errorf("ElevenLabs is not reachable: %v", err)
		}
		answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAudio))
		resp.Body.Close()
		if err != nil {
			return nil, nil, err
		}
		if resp.StatusCode == 200 {
			return answer, resp.Header, nil
		}
		retry := resp.StatusCode == 429 || resp.StatusCode == 500 || resp.StatusCode == 503
		if retry && attempt < 2 {
			wait := time.Duration(2<<attempt) * time.Second
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 && s <= 30 {
				wait = time.Duration(s) * time.Second
			}
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		msg := strings.TrimSpace(string(answer))
		if len(msg) > 500 {
			msg = msg[:500]
		}
		code := 502
		if resp.StatusCode == 400 || resp.StatusCode == 404 || resp.StatusCode == 422 {
			code = 400 // the request itself: a voice, model or setting the API refuses
		}
		return nil, nil, jobError{code, fmt.Sprintf("ElevenLabs answered %d: %s", resp.StatusCode, msg)}
	}
}

// billed adds what ElevenLabs says the request cost, in its own credits, when it says.
func billed(out map[string]any, h http.Header) {
	if n, err := strconv.ParseFloat(h.Get("character-cost"), 64); err == nil {
		out["credits"] = n
	}
}

// lastEnd is the end of the last spoken character in an alignment, in seconds.
func lastEnd(raw json.RawMessage) (float64, bool) {
	var al struct {
		Ends []float64 `json:"character_end_times_seconds"`
	}
	if json.Unmarshal(raw, &al) != nil || len(al.Ends) == 0 {
		return 0, false
	}
	return al.Ends[len(al.Ends)-1], true
}

func orNull(r json.RawMessage) json.RawMessage {
	if len(r) == 0 {
		return json.RawMessage("null")
	}
	return r
}

func ext(format string) string {
	kind, _, _ := strings.Cut(format, "_")
	switch kind {
	case "pcm":
		return ".pcm"
	case "opus":
		return ".opus"
	case "ulaw", "alaw":
		return ".raw"
	case "wav":
		return ".wav"
	}
	return ".mp3"
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func or(s, d string) string {
	if s = strings.TrimSpace(s); s != "" {
		return s
	}
	return d
}

var unsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func safeName(s, fallback string) string {
	s = strings.Trim(unsafe.ReplaceAllString(strings.TrimSuffix(filepath.Base(s), filepath.Ext(s)), "-"), "-.")
	if s == "" {
		return fallback
	}
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

// free is name+ext, or name-2+ext… when the out folder already has it (a narration's alignment
// file follows its audio's name, so the pair never splits).
func free(dir, name, ext string) string {
	for i := 1; ; i++ {
		n := name
		if i > 1 {
			n = fmt.Sprintf("%s-%d", name, i)
		}
		_, a := os.Stat(filepath.Join(dir, n+ext))
		_, b := os.Stat(filepath.Join(dir, n+".alignment.json"))
		if errors.Is(a, os.ErrNotExist) && errors.Is(b, os.ErrNotExist) {
			return n + ext
		}
	}
}
