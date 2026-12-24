package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// The adapter's golden home is what the runtime reads: the two must agree on needletail.yaml.
func TestLoadGoldenHome(t *testing.T) {
	home := filepath.Join("..", "..", "..", "pkg", "engine", "needletail", "testdata", "home")
	c, err := Load(home, env(map[string]string{"SWARM_UNIT": "sales", "NEEDLETAIL_API_PORT": "9000"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Agent != "atlas" || c.Model.Primary.KeyEnv != "OPENROUTER_API_KEY" || c.Model.Primary.Model != "openai/gpt-6-luna" {
		t.Errorf("config = %+v", c.Config)
	}
	if c.Limits.Turns != DefaultTurns || c.Limits.CommandTimeout != DefaultCommandTimeout || c.Limits.LuauTimeout != DefaultLuauTimeout ||
		c.Limits.ScriptTimeout != DefaultScriptTimeout || c.Memory.MemoryCharLimit != 2200 {
		t.Errorf("defaults = %+v %+v", c.Limits, c.Memory)
	}
	if c.Port != 9000 || c.SharedDir != "/shared" || len(c.SharedRoots()) != 2 || c.SharedRoots()[1] != "/shared/sales" {
		t.Errorf("env = %d %s %v", c.Port, c.SharedDir, c.SharedRoots())
	}
	// The example's engine/needletail/config.yaml: its grants after the two the adapter always
	// gives, the CRM token as a header, its wall clock.
	if len(c.Endpoints()) != 1 || strings.Join(c.Luau.Grants, ",") != "fs.read:home,fs.write:home/work/**,http:crm.example.com,fs.read:shared" ||
		len(c.Luau.HTTPSecrets) != 1 || c.Luau.HTTPSecrets[0].Env != "CRM_API_TOKEN" || c.Timezone != "America/New_York" {
		t.Errorf("endpoints %v grants %v http_secrets %+v timezone %q", c.Endpoints(), c.Luau.Grants, c.Luau.HTTPSecrets, c.Timezone)
	}
	if c.Slack != nil || len(c.Schedules.Repo) != 1 || c.Schedules.Turns != 0 {
		t.Errorf("slack %+v schedules %+v", c.Slack, c.Schedules)
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, File), []byte("version: 1\nmodel: {primary: {base_url: http://x, model: m}}\nslack: {broadcast: true}\nschedules: {turns: 2, repo: [a, b]}\n"), 0o644)
	if c, err := Load(dir, env(nil)); err != nil || !c.Slack.Broadcast || c.Schedules.Turns != 2 || len(c.Schedules.Repo) != 2 {
		t.Errorf("slack and schedules: %v %+v", err, c)
	}
	if c.Memory.Recall != nil {
		t.Errorf("the golden home sets memory.recall: %+v", c.Memory.Recall)
	}
	_ = os.WriteFile(filepath.Join(dir, File), []byte("version: 1\nmodel: {primary: {base_url: http://x, model: m}}\nmemory: {memory_char_limit: 100, user_char_limit: 50, recall: {auto: false, jobs: true, max: 2, budget: 600}}\n"), 0o644)
	if c, err := Load(dir, env(nil)); err != nil || c.Memory.Recall == nil || *c.Memory.Recall.Auto || !c.Memory.Recall.Jobs || c.Memory.Recall.Max != 2 || c.Memory.Recall.Budget != 600 {
		t.Errorf("memory.recall: %v %+v", err, c)
	}
}

func TestLoadRefuses(t *testing.T) {
	for name, body := range map[string]string{
		"unknown key": "version: 1\nagent: a\nmodel: {primary: {base_url: http://x, model: m}}\nsurprise: 1\n",
		"version 2":   "version: 2\nagent: a\nmodel: {primary: {base_url: http://x, model: m}}\n",
		"no model":    "version: 1\nagent: a\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, File), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir, env(nil)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, File), []byte("version: 1\nmodel: {primary: {base_url: http://x, model: m}}\n"), 0o644)
	if _, err := Load(dir, env(map[string]string{"NEEDLETAIL_API_PORT": "http"})); err == nil || !strings.Contains(err.Error(), "port") {
		t.Errorf("bad port: %v", err)
	}
	if c, err := Load("", env(map[string]string{"AGENT_HOME": dir})); err != nil || c.Home != dir {
		t.Errorf("AGENT_HOME: %v", err)
	}
}

// The wall clock schedules run on: needletail.yaml's timezone, else $TZ, else UTC.
func TestLocation(t *testing.T) {
	dir := t.TempDir()
	base := "version: 1\nmodel: {primary: {base_url: http://x, model: m}}\n"
	for _, c := range []struct{ yaml, tz, want string }{
		{"timezone: America/New_York\n", "Europe/Lisbon", "America/New_York"},
		{"", "Europe/Lisbon", "Europe/Lisbon"},
		{"", "", "UTC"},
		{"", "Not/AZone", "UTC"},
	} {
		_ = os.WriteFile(filepath.Join(dir, File), []byte(base+c.yaml), 0o644)
		cfg, err := Load(dir, env(map[string]string{"TZ": c.tz}))
		if err != nil || cfg.Location == nil || cfg.Location.String() != c.want {
			t.Errorf("%q TZ=%q: %v %v", c.yaml, c.tz, cfg.Location, err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base+"timezone: Not/AZone\n"), 0o644)
	if _, err := Load(dir, env(nil)); err == nil {
		t.Error("a bad timezone was accepted")
	}
}

func TestBackgroundLearningDefaultsOff(t *testing.T) {
	home := t.TempDir()
	base := "version: 1\nmodel: {primary: {base_url: http://x, model: m}}\n"
	for _, enabled := range []bool{false, true} {
		body := base
		if enabled {
			body += "background_learning: true\n"
		}
		if err := os.WriteFile(filepath.Join(home, File), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(home, env(nil))
		if err != nil {
			t.Fatal(err)
		}
		if c.BackgroundLearning != enabled || c.Reflection {
			t.Fatalf("config=%+v", c)
		}
	}
}

// The golden home carries the example instance's scrub rules: the runtime's scrubber flags what
// the dream's does with them; without any, the engine's own rules still apply. A rule whose
// pattern does not compile is refused at load.
func TestScrubRulesFromTheInstance(t *testing.T) {
	home := filepath.Join("..", "..", "..", "pkg", "engine", "needletail", "testdata", "home")
	c, err := Load(home, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, found := c.Scrubber().Scrub("Order AB12CD34 shipped; token acme_abcdefgh1jkl."); strings.Join(found, ",") != "order-id,secret" {
		t.Errorf("instance rules: found %v", found)
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, File), []byte("version: 1\nmodel: {primary: {base_url: http://x, model: m}}\n"), 0o644)
	if c, err := Load(dir, env(nil)); err != nil || c.Scrub != nil {
		t.Fatalf("no scrub: %v %+v", err, c)
	} else if _, found := c.Scrubber().Scrub("Order AB12CD34 to dana@acme-mail.co"); strings.Join(found, ",") != "email" {
		t.Errorf("engine rules alone: found %v", found)
	}
	_ = os.WriteFile(filepath.Join(dir, File), []byte("version: 1\nmodel: {primary: {base_url: http://x, model: m}}\nscrub: {rules: [{kind: x, pattern: '(['}]}\n"), 0o644)
	if _, err := Load(dir, env(nil)); err == nil {
		t.Error("an invalid scrub pattern was accepted")
	}
}

// files and stt: defaults when absent (14 days, vision auto, no speech-to-text), read when set,
// refused out of bounds.
func TestLoadFilesAndSTT(t *testing.T) {
	dir := t.TempDir()
	base := "version: 1\nmodel: {primary: {base_url: http://x, model: m}}\n"
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base), 0o644)
	c, err := Load(dir, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.FileRetention() != 14*24*time.Hour || c.VisionMode() != "auto" || c.STTEnabled() {
		t.Errorf("defaults: %v %q %v", c.FileRetention(), c.VisionMode(), c.STTEnabled())
	}
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base+"files: {retention_days: 3, vision: off}\nstt: {enabled: true, provider: elevenlabs, language: es}\n"), 0o644)
	if c, err = Load(dir, env(nil)); err != nil || c.FileRetention() != 3*24*time.Hour || c.VisionMode() != "off" || !c.STTEnabled() || c.STT.Language != "es" {
		t.Errorf("set: %v %+v", err, c)
	}
	for _, bad := range []string{"files: {retention_days: 900}\n", "files: {vision: maybe}\n", "stt: {enabled: true, provider: other}\n"} {
		_ = os.WriteFile(filepath.Join(dir, File), []byte(base+bad), 0o644)
		if _, err := Load(dir, env(nil)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// tts: read when set (the agent speaks), refused with another provider, a bad key name or a note
// out of bounds.
func TestLoadTTS(t *testing.T) {
	dir := t.TempDir()
	base := "version: 1\nmodel: {primary: {base_url: http://x, model: m}}\n"
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base+"tts: {voice: AcmeVoice1, model: eleven_v4, max_seconds: 90, persona: warm, taken: {Other1: nova}}\n"), 0o644)
	c, err := Load(dir, env(nil))
	if err != nil || c.TTS == nil || c.TTS.Voice != "AcmeVoice1" || c.TTS.MaxSeconds != 90 || c.TTS.Taken["Other1"] != "nova" || c.TTS.TTSKeyEnv() != "ELEVENLABS_API_KEY" {
		t.Fatalf("tts: %+v %v", c, err)
	}
	for _, bad := range []string{"tts: {provider: other}\n", "tts: {key_env: lower}\n", "tts: {max_seconds: 5}\n", "tts: {max_seconds: 900}\n", "tts: {tone: warm}\n"} {
		_ = os.WriteFile(filepath.Join(dir, File), []byte(base+bad), 0o644)
		if _, err := Load(dir, env(nil)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// limits.chat_turns: how many chat turns may run at once (ChatTurns: the runtime's 2 when unset,
// 1 to 16).
func TestLoadChatTurns(t *testing.T) {
	dir := t.TempDir()
	base := "version: 1\nmodel: {primary: {base_url: http://x, model: m}}\n"
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base), 0o644)
	if c, err := Load(dir, env(nil)); err != nil || c.ChatTurns() != DefaultChatTurns || DefaultChatTurns != 2 {
		t.Fatalf("default: %v %v", err, c)
	}
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base+"limits: {chat_turns: 5}\n"), 0o644)
	if c, err := Load(dir, env(nil)); err != nil || c.ChatTurns() != 5 {
		t.Errorf("set: %v %+v", err, c)
	}
	for _, bad := range []string{"limits: {chat_turns: 17}\n", "limits: {chat_turns: -2}\n"} {
		_ = os.WriteFile(filepath.Join(dir, File), []byte(base+bad), 0o644)
		if _, err := Load(dir, env(nil)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// limits.compact_tokens: the prompt size past which a conversation is compacted (200,000 when
// unset, at least 100,000).
func TestLoadCompactTokens(t *testing.T) {
	dir := t.TempDir()
	base := "version: 1\nmodel: {primary: {base_url: http://x, model: m}}\n"
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base), 0o644)
	if c, err := Load(dir, env(nil)); err != nil || c.CompactTokens() != 200_000 {
		t.Fatalf("default: %v %v", err, c)
	}
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base+"limits: {compact_tokens: 350000}\n"), 0o644)
	if c, err := Load(dir, env(nil)); err != nil || c.CompactTokens() != 350_000 {
		t.Errorf("set: %v %+v", err, c)
	}
	for _, bad := range []string{"limits: {compact_tokens: 99999}\n", "limits: {compact_tokens: -1}\n"} {
		_ = os.WriteFile(filepath.Join(dir, File), []byte(base+bad), 0o644)
		if _, err := Load(dir, env(nil)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// web.search: a provider this runtime has (brave, tavily), at most 20 results.
func TestLoadWebSearch(t *testing.T) {
	dir := t.TempDir()
	base := "version: 1\nmodel: {primary: {base_url: http://x, model: m}}\n"
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base+"web: {search: {provider: tavily, max_results: 3}}\n"), 0o644)
	if c, err := Load(dir, env(nil)); err != nil || c.Web.Search.Provider != "tavily" || c.Web.Search.MaxResults != 3 {
		t.Fatalf("%v %+v", err, c)
	}
	_ = os.WriteFile(filepath.Join(dir, File), []byte(base+"web: {trusted_hosts: [docs.example.org]}\n"), 0o644)
	if c, err := Load(dir, env(nil)); err != nil || c.Web.Search != nil || len(c.Web.TrustedHosts) != 1 {
		t.Fatalf("trusted hosts alone: %v %+v", err, c)
	}
	for _, bad := range []string{"web: {search: {provider: bing}}\n", "web: {search: {provider: brave, max_results: 50}}\n",
		"web: {trusted_hosts: [\"*.example.org\"]}\n", "web: {trusted_hosts: [\"https://example.org\"]}\n"} {
		_ = os.WriteFile(filepath.Join(dir, File), []byte(base+bad), 0o644)
		if _, err := Load(dir, env(nil)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// scrub.kinds reaches the runtime: what is off is not looked for, and what memory may hold.
func TestScrubKindsFromTheInstance(t *testing.T) {
	dir := t.TempDir()
	body := "version: 1\nmodel: {primary: {base_url: http://x, model: m}}\nscrub: {kinds: {phone: {memory_anywhere: true}, email: {off: true}}}\n"
	if err := os.WriteFile(filepath.Join(dir, File), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(dir, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.MemoryAnywhere(), ",") + " " + strings.Join(c.ScrubOff(), ","); got != "phone email" {
		t.Errorf("anywhere = %q", got)
	}
	if _, found := c.Scrubber().Scrub("ana@acme-mail.co +1 415 555 0123"); strings.Join(found, ",") != "phone" {
		t.Errorf("found %v", found)
	}
}
