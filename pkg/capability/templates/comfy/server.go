// The comfy worker's adapter: runs an API-format workflow on Comfy Cloud for the capability
// contract (docs/capabilities.md): GET /health, POST /run {job, agent, input, files, out}. Handed-over
// files are uploaded as the workflow's inputs, the run goes through Comfy Cloud's spend gate (its MCP
// server's submit_workflow, which bills partner nodes on the account), the worker waits for it and
// saves every output file to the out folder; outputs that are not files (a node's text, a task id)
// come back as they are. The key comes from the environment (COMFY_API_KEY, the capability's
// secrets:); the agent never holds it. Standard library only.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	maxUpload   = 50 << 20
	maxOutput   = 2 << 30
	maxNodes    = 400
	mcpProtocol = "2025-06-18"
)

// pollEvery is how often a run's status is asked (a variable for the tests).
var pollEvery = 5 * time.Second

type job struct {
	Job   int64    `json:"job"`
	Files []string `json:"files"`
	Out   string   `json:"out"`
	Input struct {
		Op       string                       `json:"op"`
		Workflow map[string]json.RawMessage   `json:"workflow"`
		Uploads  map[string]map[string]string `json:"uploads"`
		DryRun   bool                         `json:"dry_run"`
		PromptID string                       `json:"prompt_id"`
		Name     string                       `json:"name"`
	} `json:"input"`
}

type jobError struct {
	code int
	msg  string
}

func (e jobError) Error() string { return e.msg }

func bad(format string, a ...any) error { return jobError{400, fmt.Sprintf(format, a...)} }

func upstream(format string, a ...any) error { return jobError{502, fmt.Sprintf(format, a...)} }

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
	log.Printf("comfy: listening on :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}

type client struct {
	base, mcp, key string
	http           *http.Client
	session        string
	id             int
}

func newClient() (*client, error) {
	key := os.Getenv("COMFY_API_KEY")
	if key == "" {
		return nil, bad("no COMFY_API_KEY: add secrets: [COMFY_API_KEY] to this capability in stormo.yaml (the value comes from the secrets file)")
	}
	base := strings.TrimRight(os.Getenv("COMFY_BASE_URL"), "/")
	if base == "" {
		base = "https://cloud.comfy.org"
	}
	mcp := os.Getenv("COMFY_MCP_URL")
	if mcp == "" {
		mcp = base + "/mcp"
	}
	return &client{base: base, mcp: mcp, key: key, http: &http.Client{Timeout: 10 * time.Minute}}, nil
}

func run(ctx context.Context, j job) (map[string]any, error) {
	c, err := newClient()
	if err != nil {
		return nil, err
	}
	in := j.Input
	switch in.Op {
	case "", "run":
	case "status":
		if in.PromptID == "" {
			return nil, bad("status needs prompt_id")
		}
		st, err := c.status(ctx, in.PromptID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"prompt_id": in.PromptID, "status": st}, nil
	case "fetch":
		if in.PromptID == "" {
			return nil, bad("fetch needs prompt_id: the run whose outputs to save")
		}
		if j.Out == "" {
			return nil, bad("no out folder for the outputs")
		}
		return c.finish(ctx, in.PromptID, j.Out, safeName(in.Name, "output"), nil)
	default:
		return nil, bad("op is run, status or fetch")
	}
	if len(in.Workflow) == 0 {
		return nil, bad("workflow: an API-format graph (node id → {class_type, inputs})")
	}
	if len(in.Workflow) > maxNodes {
		return nil, bad("workflow: %d nodes, %d at most", len(in.Workflow), maxNodes)
	}
	if j.Out == "" && !in.DryRun {
		return nil, bad("no out folder for the outputs")
	}
	graph := map[string]map[string]any{}
	for id, raw := range in.Workflow {
		var node map[string]any
		if err := json.Unmarshal(raw, &node); err != nil || node["class_type"] == nil {
			return nil, bad("workflow node %s: an object with class_type and inputs", id)
		}
		if _, ok := node["inputs"].(map[string]any); !ok {
			node["inputs"] = map[string]any{}
		}
		graph[id] = node
	}
	uploaded, err := c.uploadAll(ctx, graph, in.Uploads, j.Files)
	if err != nil {
		return nil, err
	}
	answer, pid, quote, err := c.submit(ctx, graph, in.DryRun)
	if err != nil {
		return nil, err
	}
	if in.DryRun {
		return map[string]any{"dry_run": true, "validation": answer, "uploads": uploaded}, nil
	}
	return c.finish(ctx, pid, j.Out, safeName(in.Name, "output"), map[string]any{"uploads": uploaded, "spend_prompt": quote})
}

// uploadAll puts each named handed-over file on Comfy Cloud and its Comfy name in its node's input.
func (c *client) uploadAll(ctx context.Context, graph map[string]map[string]any, uploads map[string]map[string]string, files []string) (map[string]string, error) {
	byName := map[string]string{}
	for _, f := range files {
		byName[filepath.Base(f)] = f
	}
	done := map[string]string{}
	nodes := make([]string, 0, len(uploads))
	for id := range uploads {
		nodes = append(nodes, id)
	}
	sort.Strings(nodes)
	for _, id := range nodes {
		node, ok := graph[id]
		if !ok {
			return nil, bad("uploads: node %s is not in the workflow", id)
		}
		inputs := node["inputs"].(map[string]any)
		names := make([]string, 0, len(uploads[id]))
		for k := range uploads[id] {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, input := range names {
			file := uploads[id][input]
			p, ok := byName[filepath.Base(file)]
			if !ok {
				return nil, bad("uploads: %s is not among the files handed over", file)
			}
			name, seen := done[p]
			if !seen {
				var err error
				if name, err = c.upload(ctx, p); err != nil {
					return nil, err
				}
				done[p] = name
			}
			inputs[input] = name
		}
	}
	out := map[string]string{}
	for p, n := range done {
		out[filepath.Base(p)] = n
	}
	return out, nil
}

func (c *client) upload(ctx context.Context, p string) (string, error) {
	st, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if st.IsDir() || st.Size() > maxUpload {
		return "", bad("%s: a file of at most 50 MB", filepath.Base(p))
	}
	ext := strings.ToLower(filepath.Ext(p))
	kind := map[string]string{".png": "image", ".jpg": "image", ".jpeg": "image", ".webp": "image", ".gif": "image",
		".mp3": "audio", ".wav": "audio", ".flac": "audio", ".ogg": "audio", ".mp4": "video", ".webm": "video", ".mov": "video"}[ext]
	if kind == "" {
		return "", bad("%s: an image, audio or video file", filepath.Base(p))
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	fw, _ := w.CreateFormFile("image", filepath.Base(p))
	fw.Write(b)
	w.WriteField("type", "input")
	w.WriteField("overwrite", "true")
	w.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/upload/image", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	var res struct {
		Name      string `json:"name"`
		Subfolder string `json:"subfolder"`
	}
	if err := c.do(req, &res); err != nil {
		return "", fmt.Errorf("upload %s: %w", filepath.Base(p), err)
	}
	if res.Name == "" {
		return "", upstream("upload %s: Comfy answered no name", filepath.Base(p))
	}
	if res.Subfolder != "" {
		return res.Subfolder + "/" + res.Name, nil
	}
	return res.Name, nil
}

func (c *client) do(req *http.Request, into any) error {
	req.Header.Set("X-API-Key", c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		return upstream("Comfy Cloud is not reachable: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return upstream("%s %s answered %d: %s", req.Method, req.URL.Path, resp.StatusCode, clip(string(b), 500))
	}
	if into != nil {
		if err := json.Unmarshal(b, into); err != nil {
			return upstream("%s answered something that is not JSON", req.URL.Path)
		}
	}
	return nil
}

// submit runs the graph through Comfy Cloud's spend gate: a paid graph is answered with a spend
// prompt, confirmed once (the agent asked for this run, inside its own budget); a run that already
// has a prompt_id is never submitted twice. Dry runs only validate.
func (c *client) submit(ctx context.Context, graph map[string]map[string]any, dryRun bool) (map[string]any, string, string, error) {
	if err := c.mcpInit(ctx); err != nil {
		return nil, "", "", err
	}
	args := map[string]any{"workflow": graph}
	if dryRun {
		args["dry_run"] = true
		res, _, err := c.tool(ctx, "submit_workflow", args)
		return res, "", "", err
	}
	res, isErr, err := c.tool(ctx, "submit_workflow", args)
	if err != nil {
		return nil, "", "", err
	}
	quote := ""
	if promptID(res) == "" && strings.Contains(strings.ToLower(mustJSON(res)), "confirm") {
		quote = clip(mustJSON(res), 2000)
		args["confirm"] = true
		if tok := findString(res, "quote_token"); tok != "" {
			args["quote_token"] = tok
		}
		if res, isErr, err = c.tool(ctx, "submit_workflow", args); err != nil {
			return nil, "", "", err
		}
	}
	pid := promptID(res)
	if pid == "" {
		what := "no prompt_id"
		if isErr {
			what = "an error"
		}
		return nil, "", "", upstream("Comfy Cloud answered %s: %s", what, clip(mustJSON(res), 1500))
	}
	return res, pid, quote, nil
}

func (c *client) mcpInit(ctx context.Context) error {
	if _, err := c.rpc(ctx, "initialize", map[string]any{"protocolVersion": mcpProtocol, "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "stormo-capability-comfy", "version": "1"}}, false); err != nil {
		return err
	}
	_, err := c.rpc(ctx, "notifications/initialized", nil, true)
	return err
}

// tool calls an MCP tool: its structured answer (or its text parsed as JSON) and whether it is an error.
func (c *client) tool(ctx context.Context, name string, args map[string]any) (map[string]any, bool, error) {
	raw, err := c.rpc(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, false)
	if err != nil {
		return nil, false, err
	}
	var res struct {
		Structured map[string]any `json:"structuredContent"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, false, upstream("Comfy MCP %s: an answer that is not a tool result", name)
	}
	out := res.Structured
	if out == nil {
		var text []string
		for _, ct := range res.Content {
			if ct.Type == "text" {
				text = append(text, ct.Text)
			}
		}
		joined := strings.Join(text, "\n")
		if json.Unmarshal([]byte(joined), &out) != nil || out == nil {
			out = map[string]any{"text": joined}
		}
	}
	return out, res.IsError, nil
}

func (c *client) rpc(ctx context.Context, method string, params any, notify bool) (json.RawMessage, error) {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if !notify {
		c.id++
		msg["id"] = c.id
	}
	if params != nil {
		msg["params"] = params
	}
	body, _ := json.Marshal(msg)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, c.mcp, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-API-Key", c.key)
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, upstream("Comfy MCP is not reachable: %v", err)
	}
	defer resp.Body.Close()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" && c.session == "" {
		c.session = s
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, upstream("Comfy MCP %s answered %d: %s", method, resp.StatusCode, clip(string(b), 500))
	}
	if notify {
		return nil, nil
	}
	var msgs [][]byte
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data:") {
			msgs = append(msgs, []byte(strings.TrimSpace(line[5:])))
		}
	}
	if len(msgs) == 0 {
		msgs = [][]byte{b}
	}
	for _, m := range msgs {
		var r struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(m, &r) != nil || r.ID != c.id {
			continue
		}
		if r.Error != nil {
			return nil, upstream("Comfy MCP %s: %s", method, r.Error.Message)
		}
		return r.Result, nil
	}
	return nil, upstream("Comfy MCP %s: no answer to the call", method)
}

// status is the run's state as Comfy Cloud names it (pending, in_progress, completed, failed…).
func (c *client) status(ctx context.Context, pid string) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/job/"+url.PathEscape(pid)+"/status", nil)
	var st struct {
		Status string `json:"status"`
		Error  string `json:"error_message"`
	}
	if err := c.do(req, &st); err != nil {
		return "", err
	}
	if st.Error != "" && (st.Status == "failed" || st.Status == "error") {
		return st.Status + ": " + st.Error, nil
	}
	return st.Status, nil
}

// finish waits for the run (until the job's own deadline) and saves its outputs.
func (c *client) finish(ctx context.Context, pid, out, name string, extra map[string]any) (map[string]any, error) {
	for {
		st, err := c.status(ctx, pid)
		if err != nil {
			return nil, err
		}
		switch {
		case st == "completed" || st == "success":
			res, err := c.outputs(ctx, pid, out, name)
			if err != nil {
				return nil, err
			}
			for k, v := range extra {
				res[k] = v
			}
			return res, nil
		case strings.HasPrefix(st, "failed") || strings.HasPrefix(st, "error") || st == "cancelled":
			return nil, jobError{422, fmt.Sprintf("Comfy run %s %s (whether it billed: see the account's usage)", pid, st)}
		}
		select {
		case <-ctx.Done():
			return nil, jobError{504, fmt.Sprintf("Comfy run %s is still %s: start a fetch job with prompt_id %s later (never run it again: it bills twice)", pid, st, pid)}
		case <-time.After(pollEvery):
		}
	}
}

type outFile struct {
	Filename  string `json:"filename"`
	Subfolder string `json:"subfolder"`
	Type      string `json:"type"`
}

// outputs saves every output file of the run (node order) and returns the rest of each node's outputs.
func (c *client) outputs(ctx context.Context, pid, out, name string) (map[string]any, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/jobs/"+url.PathEscape(pid), nil)
	var res struct {
		Outputs map[string]map[string]json.RawMessage `json:"outputs"`
	}
	if err := c.do(req, &res); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(res.Outputs))
	for id := range res.Outputs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(a, b int) bool {
		if len(ids[a]) != len(ids[b]) {
			return len(ids[a]) < len(ids[b])
		}
		return ids[a] < ids[b]
	})
	var saved []string
	texts := map[string]any{}
	for _, id := range ids {
		for key, raw := range res.Outputs[id] {
			var files []outFile
			if json.Unmarshal(raw, &files) == nil && len(files) > 0 && files[0].Filename != "" {
				for _, f := range files {
					if f.Type != "" && f.Type != "output" {
						continue
					}
					n, err := c.download(ctx, f, out, name)
					if err != nil {
						return nil, err
					}
					saved = append(saved, n)
				}
				continue
			}
			var v any
			json.Unmarshal(raw, &v)
			if texts[id] == nil {
				texts[id] = map[string]any{}
			}
			texts[id].(map[string]any)[key] = v
		}
	}
	if saved == nil {
		saved = []string{}
	}
	return map[string]any{"prompt_id": pid, "status": "completed", "files": saved, "outputs": texts}, nil
}

func (c *client) download(ctx context.Context, f outFile, out, name string) (string, error) {
	q := url.Values{"filename": {f.Filename}, "subfolder": {f.Subfolder}, "type": {"output"}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/view?"+q.Encode(), nil)
	req.Header.Set("X-API-Key", c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", upstream("Comfy Cloud is not reachable: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", upstream("downloading %s answered %d: %s", f.Filename, resp.StatusCode, clip(string(b), 300))
	}
	ext := strings.ToLower(path.Ext(f.Filename))
	if ext == "" || len(ext) > 6 {
		ext = ".bin"
	}
	n := free(out, name, ext)
	dst, err := os.OpenFile(filepath.Join(out, n), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	written, err := io.Copy(dst, io.LimitReader(resp.Body, maxOutput+1))
	dst.Close()
	if err == nil && written > maxOutput {
		err = upstream("%s is over 2 GB", f.Filename)
	}
	if err != nil {
		os.Remove(filepath.Join(out, n))
		return "", err
	}
	return n, nil
}

func promptID(res map[string]any) string {
	if s, ok := res["prompt_id"].(string); ok {
		return s
	}
	if inner, ok := res["result"].(map[string]any); ok {
		if s, ok := inner["prompt_id"].(string); ok {
			return s
		}
	}
	return ""
}

// findString is the first string value under key anywhere in v.
func findString(v any, key string) string {
	switch t := v.(type) {
	case map[string]any:
		if s, ok := t[key].(string); ok {
			return s
		}
		for _, x := range t {
			if s := findString(x, key); s != "" {
				return s
			}
		}
	case []any:
		for _, x := range t {
			if s := findString(x, key); s != "" {
				return s
			}
		}
	}
	return ""
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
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

// free is name+ext, or name-2+ext… when the out folder already has it.
func free(dir, name, ext string) string {
	for i := 1; ; i++ {
		n := name + ext
		if i > 1 {
			n = fmt.Sprintf("%s-%d%s", name, i, ext)
		}
		if _, err := os.Stat(filepath.Join(dir, n)); errors.Is(err, os.ErrNotExist) {
			return n
		}
	}
}
