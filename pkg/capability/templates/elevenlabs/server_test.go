package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type seen struct {
	path, key string
	body      map[string]any
}

func fakeAPI(t *testing.T, got *[]seen, answer func(w http.ResponseWriter, r *http.Request)) {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := seen{path: r.URL.RequestURI(), key: r.Header.Get("xi-api-key")}
		json.NewDecoder(r.Body).Decode(&s.body)
		*got = append(*got, s)
		answer(w, r)
	}))
	t.Cleanup(api.Close)
	t.Setenv("ELEVENLABS_BASE_URL", api.URL)
	t.Setenv("ELEVENLABS_API_KEY", "k-test")
}

func TestTTSWritesTheAudioAndItsTimings(t *testing.T) {
	var got []seen
	fakeAPI(t, &got, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("character-cost", "31")
		json.NewEncoder(w).Encode(map[string]any{
			"audio_base64":         base64.StdEncoding.EncodeToString([]byte("ID3audio")),
			"alignment":            map[string]any{"characters": []string{"H", "i"}, "character_start_times_seconds": []float64{0, 0.2}, "character_end_times_seconds": []float64{0.2, 0.41}},
			"normalized_alignment": map[string]any{"characters": []string{"H", "i"}},
		})
	})
	dir := t.TempDir()
	script := filepath.Join(dir, "in", "vo.lines.txt")
	os.MkdirAll(filepath.Dir(script), 0o755)
	os.WriteFile(script, []byte("  Hola.\nSegunda línea.\n"), 0o644)
	out := filepath.Join(dir, "out")
	os.MkdirAll(out, 0o755)
	stab := 0.4
	j := job{Out: out, Files: []string{script}, Input: input{TextFile: "vo.lines.txt", Voice: "abcdEFGH1234", Language: "es", Stability: &stab, Name: "vo"}}
	res, err := run(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].key != "k-test" || got[0].path != "/v1/text-to-speech/abcdEFGH1234/with-timestamps?output_format=mp3_44100_128" {
		t.Fatalf("request %+v", got)
	}
	b := got[0].body
	if b["text"] != "Hola.\nSegunda línea." || b["model_id"] != defaultTTSModel || b["language_code"] != "es" || b["voice_settings"].(map[string]any)["stability"] != 0.4 {
		t.Fatalf("body %v", b)
	}
	if f := res["files"].([]string); f[0] != "vo.mp3" || f[1] != "vo.alignment.json" || res["duration_sec"] != 0.41 || res["credits"] != 31.0 || res["characters"] != 20 {
		t.Fatalf("answer %v", res)
	}
	if a, _ := os.ReadFile(filepath.Join(out, "vo.mp3")); string(a) != "ID3audio" {
		t.Fatal("the audio was not written")
	}
	var al map[string]map[string]any
	raw, _ := os.ReadFile(filepath.Join(out, "vo.alignment.json"))
	if json.Unmarshal(raw, &al) != nil || al["alignment"]["character_end_times_seconds"] == nil || al["normalized_alignment"] == nil {
		t.Fatalf("alignment file %s", raw)
	}
	res, _ = run(context.Background(), j)
	if f := res["files"].([]string); f[0] != "vo-2.mp3" || f[1] != "vo-2.alignment.json" {
		t.Fatalf("a second read overwrote the first: %v", f)
	}
}

func TestSFXMusicAndVoices(t *testing.T) {
	var got []seen
	fakeAPI(t, &got, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v2/voices") {
			json.NewEncoder(w).Encode(map[string]any{"voices": []map[string]any{{"voice_id": "v1", "name": "Narrator", "category": "premade"}}})
			return
		}
		w.Write([]byte("ID3"))
	})
	out := t.TempDir()
	if _, err := run(context.Background(), job{Out: out, Input: input{Op: "sfx", Prompt: "whoosh", Seconds: 1.5, Loop: true}}); err != nil {
		t.Fatal(err)
	}
	if b := got[0].body; got[0].path != "/v1/sound-generation?output_format=mp3_44100_128" || b["model_id"] != loopSFXModel || b["loop"] != true || b["duration_seconds"] != 1.5 {
		t.Fatalf("sfx %+v", got[0])
	}
	if _, err := run(context.Background(), job{Out: out, Input: input{Op: "sfx", Prompt: "thud"}}); err != nil {
		t.Fatal(err)
	}
	if b := got[1].body; b["model_id"] != defaultSFXModel || b["duration_seconds"] != nil || b["loop"] != nil {
		t.Fatalf("sfx without length or loop %v", b)
	}
	res, err := run(context.Background(), job{Out: out, Input: input{Op: "music", Prompt: "lo-fi bed", Seconds: 20, Name: "bed"}})
	if err != nil {
		t.Fatal(err)
	}
	if b := got[2].body; got[2].path != "/v1/music?output_format=mp3_44100_128" || b["model_id"] != defaultMusicModel || b["music_length_ms"] != 20000.0 || b["force_instrumental"] != true {
		t.Fatalf("music %+v", got[2])
	}
	if res["files"].([]string)[0] != "bed.mp3" {
		t.Fatalf("music answer %v", res)
	}
	res, err = run(context.Background(), job{Input: input{Op: "voices", Search: "narr ator"}})
	if err != nil {
		t.Fatal(err)
	}
	if got[3].path != "/v2/voices?page_size=100&search=narr+ator" || res["voices"].([]map[string]any)[0]["id"] != "v1" {
		t.Fatalf("voices %+v %v", got[3], res)
	}
}

func TestRetriesARateLimitAndPassesARefusalBack(t *testing.T) {
	var got []seen
	n := 0
	fakeAPI(t, &got, func(w http.ResponseWriter, r *http.Request) {
		n++
		switch {
		case r.URL.Path == "/v1/sound-generation" && n == 1:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too_many_concurrent_requests", 429)
		case r.URL.Path == "/v1/sound-generation":
			w.Write([]byte("ID3"))
		default:
			http.Error(w, `{"detail":"voice_not_found"}`, 404)
		}
	})
	out := t.TempDir()
	if _, err := run(context.Background(), job{Out: out, Input: input{Op: "sfx", Prompt: "x"}}); err != nil || n != 2 {
		t.Fatalf("rate limit not retried: %v after %d", err, n)
	}
	_, err := run(context.Background(), job{Out: out, Input: input{Text: "hi", Voice: "missingVoice1"}})
	var je jobError
	if err == nil || !strings.Contains(err.Error(), "voice_not_found") || !asJobError(err, &je) || je.code != 400 || n != 3 {
		t.Fatalf("refusal: %v (%d calls)", err, n)
	}
}

func asJobError(err error, je *jobError) bool {
	e, ok := err.(jobError)
	*je = e
	return ok
}

func TestRefusesBadInputBeforeAnyCall(t *testing.T) {
	var got []seen
	fakeAPI(t, &got, func(w http.ResponseWriter, r *http.Request) { t.Fatalf("called the API for %s", r.URL) })
	out := t.TempDir()
	cases := map[string]job{
		"voice id":           {Out: out, Input: input{Text: "hi", Voice: "../x"}},
		"what to say":        {Out: out, Input: input{Text: "  ", Voice: "abcdEFGH1234"}},
		"not among":          {Out: out, Input: input{TextFile: "nope.txt", Voice: "abcdEFGH1234"}},
		"not both":           {Out: out, Input: input{Text: "a", TextFile: "b.txt", Voice: "abcdEFGH1234"}},
		"the sound":          {Out: out, Input: input{Op: "sfx"}},
		"from 0.5 to 30":     {Out: out, Input: input{Op: "sfx", Prompt: "x", Seconds: 40}},
		"from 3 to 300":      {Out: out, Input: input{Op: "music", Prompt: "x"}},
		"output_format":      {Out: out, Input: input{Text: "a", Voice: "abcdEFGH1234", Format: "mp3;rm"}},
		"no out folder":      {Input: input{Text: "a", Voice: "abcdEFGH1234"}},
		"tts (default), sfx": {Out: out, Input: input{Op: "dub"}},
	}
	for want, j := range cases {
		if _, err := run(context.Background(), j); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	t.Setenv("ELEVENLABS_API_KEY", "")
	if _, err := run(context.Background(), job{Out: out, Input: input{Op: "voices"}}); err == nil || !strings.Contains(err.Error(), "secrets: [ELEVENLABS_API_KEY]") {
		t.Fatalf("no key: %v", err)
	}
}
