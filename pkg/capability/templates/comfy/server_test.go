package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeComfy is Comfy Cloud as the worker meets it: REST uploads, status, jobs and views, and the MCP
// server's submit_workflow behind a spend prompt.
type fakeComfy struct {
	mu        sync.Mutex
	keys      []string
	uploads   []string
	submitted []map[string]any
	confirmed int
	polls     int
	outputs   map[string]any
}

func (f *fakeComfy) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.keys = append(f.keys, r.Header.Get("X-API-Key"))
		switch {
		case r.URL.Path == "/api/upload/image":
			file, hdr, err := r.FormFile("image")
			if err != nil || r.FormValue("type") != "input" {
				http.Error(w, "bad upload", 400)
				return
			}
			b, _ := io.ReadAll(file)
			f.uploads = append(f.uploads, hdr.Filename+":"+string(b))
			json.NewEncoder(w).Encode(map[string]string{"name": "up_" + hdr.Filename})
		case r.URL.Path == "/mcp":
			var m struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			json.NewDecoder(r.Body).Decode(&m)
			if m.Method == "initialize" {
				w.Header().Set("Mcp-Session-Id", "s1")
			} else if r.Header.Get("Mcp-Session-Id") != "s1" {
				http.Error(w, "no session", 400)
				return
			}
			if m.ID == 0 {
				w.WriteHeader(202)
				return
			}
			result := map[string]any{}
			if m.Method == "tools/call" {
				args := m.Params["arguments"].(map[string]any)
				var text string
				switch {
				case args["dry_run"] == true:
					text = `{"result":{"status":"validated","submitted":false}}`
				case args["confirm"] == true:
					if args["quote_token"] != "q-1" {
						text = `{"error":"stale quote"}`
						break
					}
					f.confirmed++
					f.submitted = append(f.submitted, args["workflow"].(map[string]any))
					text = `{"result":{"prompt_id":"p-42"}}`
				default:
					text = `{"spend":"~374 credits","quote_token":"q-1","message":"call again with confirm: true"}`
				}
				result = map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}
			}
			w.Header().Set("Content-Type", "text/event-stream")
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", b)
		case r.URL.Path == "/api/job/p-42/status":
			f.polls++
			st := "in_progress"
			if f.polls > 1 {
				st = "completed"
			}
			json.NewEncoder(w).Encode(map[string]string{"status": st})
		case r.URL.Path == "/api/jobs/p-42":
			json.NewEncoder(w).Encode(map[string]any{"outputs": f.outputs})
		case r.URL.Path == "/api/view":
			if r.URL.Query().Get("type") != "output" {
				http.Error(w, "type", 400)
				return
			}
			fmt.Fprint(w, "bytes of "+r.URL.Query().Get("filename"))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
}

func setup(t *testing.T) (*fakeComfy, string, string) {
	t.Helper()
	f := &fakeComfy{outputs: map[string]any{
		"101": map[string]any{"videos": []map[string]string{{"filename": "take_00001.mp4", "subfolder": "x", "type": "output"}}},
		"102": map[string]any{"text": []string{"draft-task-77"}},
		"9":   map[string]any{"images": []map[string]string{{"filename": "preview.png", "type": "temp"}}},
	}}
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	t.Setenv("COMFY_BASE_URL", srv.URL)
	t.Setenv("COMFY_API_KEY", "ck-test")
	old := pollEvery
	pollEvery = 10 * time.Millisecond
	t.Cleanup(func() { pollEvery = old })
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	out := filepath.Join(dir, "out")
	os.MkdirAll(in, 0o755)
	os.MkdirAll(out, 0o755)
	os.WriteFile(filepath.Join(in, "ref.png"), []byte("png-bytes"), 0o644)
	return f, in, out
}

func graphJob(in, out string) job {
	var j job
	j.Files, j.Out = []string{filepath.Join(in, "ref.png")}, out
	j.Input.Workflow = map[string]json.RawMessage{
		"1":   json.RawMessage(`{"class_type":"LoadImage","inputs":{"image":""}}`),
		"2":   json.RawMessage(`{"class_type":"LoadImage","inputs":{"image":""}}`),
		"100": json.RawMessage(`{"class_type":"ByteDance2ReferenceNodeV2","inputs":{"model":"Seedance 2.5 Draft","model.reference_images.image_1":["1",0]}}`),
		"101": json.RawMessage(`{"class_type":"SaveVideo","inputs":{"video":["100",0]}}`),
	}
	j.Input.Uploads = map[string]map[string]string{"1": {"image": "ref.png"}, "2": {"image": "ref.png"}}
	j.Input.Name = "take1"
	return j
}

func TestRunUploadsConfirmsOnceWaitsAndSaves(t *testing.T) {
	f, in, out := setup(t)
	res, err := run(context.Background(), graphJob(in, out))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.uploads) != 1 || f.uploads[0] != "ref.png:png-bytes" {
		t.Fatalf("a file used twice is uploaded once: %v", f.uploads)
	}
	if f.confirmed != 1 || len(f.submitted) != 1 {
		t.Fatalf("one confirmed submit, got %d", f.confirmed)
	}
	sub := f.submitted[0]
	if sub["1"].(map[string]any)["inputs"].(map[string]any)["image"] != "up_ref.png" || sub["2"].(map[string]any)["inputs"].(map[string]any)["image"] != "up_ref.png" {
		t.Fatalf("uploaded names not set in the graph: %v", sub)
	}
	for _, k := range f.keys {
		if k != "ck-test" {
			t.Fatalf("a request without the key: %q", k)
		}
	}
	files := res["files"].([]string)
	if len(files) != 1 || files[0] != "take1.mp4" {
		t.Fatalf("files %v (temp previews are not outputs)", files)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "take1.mp4")); string(b) != "bytes of take_00001.mp4" {
		t.Fatalf("saved %q", b)
	}
	txt := res["outputs"].(map[string]any)["102"].(map[string]any)["text"].([]any)
	if txt[0] != "draft-task-77" || res["prompt_id"] != "p-42" || !strings.Contains(res["spend_prompt"].(string), "374 credits") {
		t.Fatalf("answer %v", res)
	}
}

func TestDryRunValidatesWithoutRunning(t *testing.T) {
	f, in, out := setup(t)
	j := graphJob(in, out)
	j.Input.DryRun = true
	res, err := run(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	if f.confirmed != 0 || f.polls != 0 || res["dry_run"] != true {
		t.Fatalf("a dry run ran: %v", res)
	}
	if v := res["validation"].(map[string]any)["result"].(map[string]any)["status"]; v != "validated" {
		t.Fatalf("validation %v", res["validation"])
	}
}

func TestFetchSavesARunWithoutSubmitting(t *testing.T) {
	f, _, out := setup(t)
	var j job
	j.Out = out
	j.Input.Op, j.Input.PromptID, j.Input.Name = "fetch", "p-42", "late"
	res, err := run(context.Background(), j)
	if err != nil {
		t.Fatal(err)
	}
	if f.confirmed != 0 || res["files"].([]string)[0] != "late.mp4" {
		t.Fatalf("fetch %v (submits %d)", res, f.confirmed)
	}
}

func TestADeadlineNamesTheRunToFetch(t *testing.T) {
	_, in, out := setup(t)
	pollEvery = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := run(ctx, graphJob(in, out))
	if err == nil || !strings.Contains(err.Error(), "fetch job with prompt_id p-42") {
		t.Fatalf("deadline: %v", err)
	}
}

func TestRefusals(t *testing.T) {
	_, in, out := setup(t)
	j := graphJob(in, out)
	j.Input.Uploads = map[string]map[string]string{"1": {"image": "missing.png"}}
	if _, err := run(context.Background(), j); err == nil || !strings.Contains(err.Error(), "not among the files") {
		t.Fatalf("unknown file: %v", err)
	}
	j = graphJob(in, out)
	j.Input.Uploads = map[string]map[string]string{"7": {"image": "ref.png"}}
	if _, err := run(context.Background(), j); err == nil || !strings.Contains(err.Error(), "node 7") {
		t.Fatalf("unknown node: %v", err)
	}
	j = graphJob(in, out)
	j.Input.Workflow = nil
	if _, err := run(context.Background(), j); err == nil || !strings.Contains(err.Error(), "workflow") {
		t.Fatalf("no workflow: %v", err)
	}
	t.Setenv("COMFY_API_KEY", "")
	if _, err := run(context.Background(), graphJob(in, out)); err == nil || !strings.Contains(err.Error(), "secrets: [COMFY_API_KEY]") {
		t.Fatalf("no key: %v", err)
	}
}
