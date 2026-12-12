package sched

import (
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/luau"
)

// One script serves several jobs: each job's args reach it (argv for a shell script, nt.args for
// a .luau one), and cronjob_manage bounds them.
func TestScriptArgs(t *testing.T) {
	t0, _ := time.Parse(time.RFC3339, t0String)
	r := bareRig(t, t0)
	writeScript(t, r.home, "collect.sh", "echo \"collecting $1 for $2\"\n")
	writeScript(t, r.home, "collect.luau", "--[[needletail\nformat: 1\n]]\nreturn 'luau ' .. nt.args[1]\n")
	eng, err := luau.Shared()
	if err != nil {
		t.Fatal(err)
	}
	r.s.o.Luau = (&luau.Runtime{Runner: eng, Home: r.home, ScriptTimeout: 10 * time.Second}).RunScript
	call := onceTool(t, r)
	mk := func(script string, args []string) string {
		v := call(map[string]any{"action": "create", "schedule": "every 1h", "prompt": "Report.", "script": script, "args": args, "deliver": "local"})
		job, ok := v["job"].(map[string]any)
		if !ok {
			t.Fatalf("create: %v", v)
		}
		return job["job_id"].(string)
	}
	travel, studio, lu := mk("collect.sh", []string{"travel", "week"}), mk("collect.sh", []string{"studio", "day"}), mk("collect.luau", []string{"travel"})
	for _, id := range []string{travel, studio, lu} {
		r.turns.reply(id, "ok")
		r.due(id)
	}
	r.tick()
	in := map[string]string{}
	for _, c := range r.turns.taken() {
		in[c.job] = c.input
	}
	if !strings.Contains(in[travel], "collecting travel for week") || !strings.Contains(in[studio], "collecting studio for day") || !strings.Contains(in[lu], "luau travel") {
		t.Fatalf("inputs: %v", in)
	}
	if v := call(map[string]any{"action": "create", "schedule": "every 1h", "prompt": "x", "script": "collect.sh", "args": []string{"a\nb"}, "deliver": "local"}); v["failed"] != true {
		t.Fatalf("a two-line arg: %v", v)
	}
	if v := call(map[string]any{"action": "update", "job_id": travel, "args": []string{}}); v["failed"] == true || len(r.job(travel).Strings("script_args")) != 0 {
		t.Fatalf("clear: %v", v)
	}
}
