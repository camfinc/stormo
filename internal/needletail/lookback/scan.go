package lookback

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Report is what Scan found: the themes, and how each scheduled job's runs went.
type Report struct {
	Since    string  `json:"since"`
	Sessions int     `json:"sessions"` // read (with a message since Since)
	Marked   int     `json:"marked"`   // left out: they held content the agent must not obey
	Programs int     `json:"programs"`
	Themes   []Theme `json:"themes"`
	Jobs     []Job   `json:"jobs"`
}

// Job is a scheduled job's runs since Since: how many wrote a program, and how many tool calls
// a run made (the median).
type Job struct {
	ID               string  `json:"id"`
	Runs             int     `json:"runs"`
	RunsWithPrograms int     `json:"runs_with_programs"`
	Programs         int     `json:"programs"`
	ProgramsPerRun   float64 `json:"programs_per_run"`
	MedianCalls      float64 `json:"median_tool_calls"`
}

type header struct {
	ID        string `json:"id"`
	Parent    string `json:"parent"`
	Source    string `json:"source"`
	Untrusted bool   `json:"untrusted"`
}

type row struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id"`
	ToolCalls  []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"tool_calls"`
	At        string `json:"at"`
	Untrusted bool   `json:"untrusted"`
	Screened  bool   `json:"screened"`
}

var cronID = regexp.MustCompile(`^cron-([0-9a-f]{12})-`)

// Scan reads the session files in dir (read only: a serving runtime may be appending) and
// reports the programs written since since.
func Scan(dir string, since time.Time) (*Report, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	heads := map[string]header{}
	var recent []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		h, err := readHeader(filepath.Join(dir, e.Name()))
		if err != nil || h.ID == "" {
			continue
		}
		heads[h.ID] = h
		if info, err := e.Info(); err == nil && !info.ModTime().Before(since) {
			recent = append(recent, e.Name())
		}
	}
	rep := &Report{Since: since.UTC().Format(time.RFC3339), Themes: []Theme{}, Jobs: []Job{}}
	var uses []Use
	type run struct{ programs, calls int }
	runs := map[string][]run{}
	for _, name := range recent {
		h, rows, err := readSession(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		marked, screened, active := h.Untrusted, false, false
		results := map[string]string{}
		for _, r := range rows {
			marked = marked || r.Untrusted
			screened = screened || r.Screened
			if r.Role == "tool" {
				results[r.ToolCallID] = r.Content
			}
			if at, err := time.Parse(time.RFC3339Nano, r.At); err == nil && !at.Before(since) {
				active = true
			}
		}
		if !active {
			continue
		}
		rep.Sessions++
		if marked {
			rep.Marked++
			continue
		}
		job := ""
		if m := cronID.FindStringSubmatch(h.ID); m != nil {
			job = m[1]
		}
		root := rootOf(heads, h.ID)
		n := run{}
		for _, r := range rows {
			at, err := time.Parse(time.RFC3339Nano, r.At)
			if err != nil || at.Before(since) {
				continue
			}
			for _, c := range r.ToolCalls {
				n.calls++
				if c.Name != "terminal" {
					continue
				}
				var a struct {
					Command    string `json:"command"`
					Background bool   `json:"background"`
				}
				if json.Unmarshal([]byte(c.Arguments), &a) != nil {
					continue
				}
				for _, p := range Programs(a.Command) {
					n.programs++
					uses = append(uses, Use{Program: p, Session: h.ID, Root: root, Job: job, At: at, Failed: failed(results[c.ID]), Screened: screened})
				}
			}
		}
		rep.Programs += n.programs
		if job != "" {
			runs[job] = append(runs[job], n)
		}
	}
	rep.Themes = Group(uses)
	for id, rs := range runs {
		j := Job{ID: id, Runs: len(rs)}
		var calls []int
		for _, r := range rs {
			j.Programs += r.programs
			if r.programs > 0 {
				j.RunsWithPrograms++
			}
			calls = append(calls, r.calls)
		}
		j.ProgramsPerRun = float64(j.Programs) / float64(j.Runs)
		j.MedianCalls = median(calls)
		rep.Jobs = append(rep.Jobs, j)
	}
	slices.SortFunc(rep.Jobs, func(a, b Job) int { return b.Programs - a.Programs })
	return rep, nil
}

// failed reads a terminal result: a non-zero exit, a timeout or a cancel (and no result at all
// is no failure: the turn may have been cut).
func failed(result string) bool {
	var r struct {
		ExitCode *int `json:"exit_code"`
	}
	if json.Unmarshal([]byte(result), &r) != nil || r.ExitCode == nil {
		return false
	}
	return *r.ExitCode != 0
}

func rootOf(heads map[string]header, id string) string {
	seen := map[string]bool{}
	for {
		h, ok := heads[id]
		if !ok || h.Parent == "" || seen[id] {
			return id
		}
		seen[id] = true
		id = h.Parent
	}
}

func median(v []int) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return float64(s[n/2])
	}
	return float64(s[n/2-1]+s[n/2]) / 2
}

// maxLine bounds one session line (a long tool result).
const maxLine = 64 << 20

func readHeader(p string) (header, error) {
	f, err := os.Open(p)
	if err != nil {
		return header{}, err
	}
	defer f.Close()
	line, err := bufio.NewReaderSize(f, 64<<10).ReadSlice('\n')
	if err != nil && !errors.Is(err, bufio.ErrBufferFull) && !errors.Is(err, io.EOF) {
		return header{}, err
	}
	var h header
	_ = json.Unmarshal(line, &h)
	return h, nil
}

// readSession is a session file's header and its message lines; a line that does not parse (a
// torn last line a runtime is writing) is skipped.
func readSession(p string) (header, []row, error) {
	f, err := os.Open(p)
	if err != nil {
		return header{}, nil, err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<20)
	var h header
	var rows []row
	first := true
	for {
		line, err := readLine(br)
		if len(line) > 0 {
			if first {
				_ = json.Unmarshal(line, &h)
				first = false
			} else {
				var r row
				if json.Unmarshal(line, &r) == nil {
					rows = append(rows, r)
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return h, rows, nil
			}
			return h, rows, err
		}
	}
}

func readLine(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		part, err := br.ReadSlice('\n')
		if len(buf)+len(part) <= maxLine {
			buf = append(buf, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}
