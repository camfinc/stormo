package luau

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Reading a SQLite database (docs/needletail.md §5.3). The host reads the database's bytes
// through the descriptor every read uses (no link followed, no private path) and hands them to a
// helper process (`needletail sqlite`, sqlite_child.go) that queries a copy in memory: confined
// to nothing on disk and no network, its memory capped, killed at the run's deadline and when
// the run ends. So a database the agent's commands write cannot lead SQLite to another file
// (ATTACH, VACUUM INTO, a journal beside it, a path swapped under it), a query can neither hold
// the runtime past its deadline nor take its memory, nothing is locked or written, and every
// query of a run sees the same data.
const (
	// maxSQLiteDB is one database: the helper holds it twice while it opens it (its read, SQLite's
	// copy, rounded up by the allocator), and RLIMIT_DATA counts both; measured on Linux under
	// sqliteMemory, 48 MB opens and groups every row, 60 MB does not
	maxSQLiteDB       = 48 << 20
	maxSQLiteOpen     = 2 // databases a run may query
	maxSQLiteHelpers  = 2 // helpers live in the whole runtime: 2 × sqliteMemory at most
	maxSQLiteRows     = 5000
	maxSQLiteBytes    = 1 << 20                                    // one answer's rows
	maxSQLiteAnswer   = maxSQLiteBytes + maxSQLiteColumns + 16<<10 // rows, columns, the envelope
	maxSQL            = 64 << 10
	maxSQLiteParams   = 100
	maxSQLiteValue    = 4 << 20
	maxSQLiteParamLen = 64 << 10
	// sqliteMemory caps the helper's memory (RLIMIT_DATA): its copy of the database and what a
	// query sorts. Two helpers' worth stays a quarter of a 2 GB agent.
	sqliteMemory = 256 << 20
	// maxSQLiteColumns bounds an answer's column names (as JSON), beside its rows.
	maxSQLiteColumns = 32 << 10
	// maxExactInt is the largest integer a Luau number holds exactly.
	maxExactInt = 1 << 53
)

// sqliteTries and sqliteWait: a database being written is read again, a few times.
var (
	sqliteTries = 5
	sqliteWait  = 200 * time.Millisecond
)

// sqliteLive counts the helpers running in the process.
var sqliteLive atomic.Int32

// sqliteDB is a run's helper for one database: it holds the copy taken at the run's first query
// of it.
type sqliteDB struct {
	mu   sync.Mutex
	cmd  *osexec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
	errs *tailBuffer
	log  func(string)
	once sync.Once
	dead atomic.Bool
	// placed: the helper holds a place in sqliteLive, given back when it stops (set once it is
	// running and ready; until then sqliteDB holds the place)
	placed bool
}

// stop kills the helper and waits for it (once).
func (d *sqliteDB) stop() {
	d.once.Do(func() {
		d.dead.Store(true)
		_ = d.in.Close()
		if d.cmd.Process != nil {
			_ = d.cmd.Process.Kill()
		}
		_ = d.cmd.Wait()
		if d.placed {
			sqliteLive.Add(-1)
		}
	})
}

// closeSQLite ends the run's helpers (Exec, when the script ended).
func (c *Call) closeSQLite() {
	c.mu.Lock()
	open := c.sqlite
	c.sqlite = nil
	c.mu.Unlock()
	for _, d := range open {
		d.stop()
	}
}

// sqliteRequest is one query sent to the helper; sqliteAnswer its answer.
type sqliteRequest struct {
	SQL    string `json:"sql"`
	Params []any  `json:"params,omitempty"`
}

type sqliteAnswer struct {
	Error *struct {
		Code string `json:"code"`
		Msg  string `json:"msg"`
	} `json:"error,omitempty"`
	Columns   []string         `json:"columns"`
	Rows      []map[string]any `json:"rows"`
	Truncated bool             `json:"truncated"`
	size      int              // the answer line's bytes
}

func sqliteQuery(ctx context.Context, c *Call, in json.RawMessage) (any, error) {
	var a struct {
		SQL    string `json:"sql"`
		Params []any  `json:"params"`
	}
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.UseNumber()
	if err := dec.Decode(&a); err != nil {
		return nil, errf("bad_args", "sqlite.query: (path, sql, params): params is a list of values for the ? in sql")
	}
	if err := oneSelect(a.SQL); err != nil {
		return nil, err
	}
	if _, err := sqliteParams(a.Params); err != nil {
		return nil, err
	}
	p, err := c.readPlace("sqlite.query", in)
	if err != nil {
		return nil, err
	}
	if p.shared {
		return nil, errf("refused", "sqlite.query reads databases in the agent's home, not in the shared layers")
	}
	d, err := c.sqliteDB(ctx, p)
	if err != nil {
		return nil, err
	}
	ans, err := d.query(ctx, display(p), sqliteRequest{SQL: a.SQL, Params: a.Params})
	if err != nil {
		return nil, err
	}
	// what enters the script is the answer (the database's bytes went to the helper: moves)
	if err := c.quota(int64(ans.size), 0); err != nil {
		return nil, err
	}
	return map[string]any{"columns": ans.Columns, "rows": ans.Rows, "truncated": ans.Truncated}, nil
}

// sqliteDB is the run's helper for the database at p, started at its first query.
func (c *Call) sqliteDB(ctx context.Context, p place) (*sqliteDB, error) {
	key := display(p)
	c.mu.Lock()
	d, n := c.sqlite[key], len(c.sqlite)
	c.mu.Unlock()
	if d != nil {
		if d.dead.Load() {
			return nil, errf("bad_database", "%s's helper ended earlier in this run: run the tool again", key)
		}
		return d, nil
	}
	if n >= maxSQLiteOpen {
		return nil, errf("quota", "a run may query %d databases", maxSQLiteOpen)
	}
	if c.rt.SQLite == nil {
		return nil, errf("unavailable", "sqlite.query is not available in this runtime")
	}
	// a helper's place first, before the database is read into the runtime
	if sqliteLive.Add(1) > maxSQLiteHelpers {
		sqliteLive.Add(-1)
		return nil, errf("busy", "%d databases are being queried in this runtime: try again shortly", maxSQLiteHelpers)
	}
	started := false
	defer func() {
		if !started {
			sqliteLive.Add(-1)
		}
	}()
	var body []byte
	for try := 1; ; try++ {
		b, busy, err := c.readDatabase(p)
		if err != nil {
			return nil, err
		}
		if busy == "" {
			body = b
			break
		}
		if try >= sqliteTries {
			return nil, errf("busy", "%s %s: try again", key, busy)
		}
		select {
		case <-ctx.Done():
			return nil, errf("timeout", "%s %s", key, busy)
		case <-time.After(sqliteWait):
		}
	}
	if err := c.moves(int64(len(body))); err != nil {
		return nil, err
	}
	d, err := c.startSQLite(ctx, key, body)
	if err != nil {
		return nil, err
	}
	d.placed, started = true, true
	c.mu.Lock()
	if c.sqlite == nil {
		c.sqlite = map[string]*sqliteDB{}
	}
	c.sqlite[key] = d
	c.mu.Unlock()
	return d, nil
}

// startSQLite starts a helper and hands it the database's bytes, in the place sqliteDB took for
// it (sqliteLive, which sqliteDB gives back unless the helper is ready: then stop does).
func (c *Call) startSQLite(ctx context.Context, key string, body []byte) (*sqliteDB, error) {
	cmd := c.rt.SQLite()
	d := &sqliteDB{cmd: cmd, errs: &tailBuffer{max: 2048}, log: c.rt.Log}
	cmd.Stderr = d.errs
	in, err := cmd.StdinPipe()
	if err == nil {
		var out io.ReadCloser
		if out, err = cmd.StdoutPipe(); err == nil {
			d.in, d.out = in, bufio.NewReaderSize(out, maxSQLiteAnswer)
			err = cmd.Start()
		}
	}
	if err != nil {
		return nil, errf("unavailable", "sqlite.query's helper did not start: %v", err)
	}
	var ready sqliteAnswer
	err = d.exchange(ctx, func() error {
		head, _ := json.Marshal(map[string]int{"size": len(body)})
		if _, err := d.in.Write(append(head, '\n')); err != nil {
			return err
		}
		_, err := d.in.Write(body)
		return err
	}, &ready)
	if err == nil && ready.Error != nil {
		err = errf(ready.Error.Code, "%s %s", key, ready.Error.Msg)
	}
	if err != nil {
		d.stop()
		return nil, d.failure(ctx, key, err)
	}
	return d, nil
}

// query runs one query in the helper.
func (d *sqliteDB) query(ctx context.Context, key string, r sqliteRequest) (*sqliteAnswer, error) {
	line, err := json.Marshal(r)
	if err != nil {
		return nil, errf("bad_args", "the query could not be encoded")
	}
	var ans sqliteAnswer
	err = d.exchange(ctx, func() error {
		_, err := d.in.Write(append(line, '\n'))
		return err
	}, &ans)
	if err != nil {
		d.stop()
		return nil, d.failure(ctx, key, err)
	}
	if ans.Error != nil {
		return nil, errf(ans.Error.Code, "%s", ans.Error.Msg)
	}
	if ans.Rows == nil {
		ans.Rows = []map[string]any{}
	}
	return &ans, nil
}

// exchange sends a request and reads one answer line into v; the helper is killed when ctx ends
// meanwhile.
func (d *sqliteDB) exchange(ctx context.Context, send func() error, v any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dead.Load() {
		return errors.New("the helper ended")
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			d.dead.Store(true)
			if d.cmd.Process != nil {
				_ = d.cmd.Process.Kill()
			}
		case <-done:
		}
	}()
	if err := send(); err != nil {
		// a helper that refused before reading (it could not confine itself) closed its input
		// after saying why: its answer, if it gave one, is the reason
		if line, rerr := d.out.ReadSlice('\n'); rerr == nil && json.Unmarshal(line, v) == nil {
			return nil
		}
		return err
	}
	line, err := d.out.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return errors.New("the answer was over its size")
	}
	if err != nil {
		return err
	}
	if a, ok := v.(*sqliteAnswer); ok {
		a.size = len(line)
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	return dec.Decode(v)
}

// failure says why a helper's exchange failed: the run's time ran out, or the helper died (its
// memory, a damaged database), or the host's own error.
func (d *sqliteDB) failure(ctx context.Context, key string, err error) error {
	var he *hostError
	switch {
	case errors.As(err, &he):
		return he
	case ctx.Err() != nil:
		return errf("timeout", "the query was stopped at the run's time limit")
	}
	if d.log != nil {
		d.log(fmt.Sprintf("luau: sqlite helper for %s ended: %v (%s)", key, err, strings.TrimSpace(string(d.errs.bytes()))))
	}
	if d.cmd.ProcessState != nil || d.dead.Load() {
		return errf("resources", "%s: the query ended its helper: it needed more than %d MB, or the database is damaged", key, sqliteMemory>>20)
	}
	return errf("resources", "%s: the query's helper failed: %v", key, err)
}

// tailBuffer keeps the last max bytes written (a helper's stderr).
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]byte(nil), t.b...)
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

// sqliteHeader starts every SQLite database file.
const sqliteHeader = "SQLite format 3\x00"

// readDatabase reads the database's bytes, or says why they are not one committed state now: a
// writer's journal is there, a WAL holds pages the file does not, or the file changed meanwhile.
func (c *Call) readDatabase(p place) (body []byte, busy string, err error) {
	f, err := p.openFile(os.O_RDONLY, false)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, "", ioErr(p, err)
	}
	if c.memoryFile(p.rel, before) {
		return nil, "", errf("refused", "%s is the memory's store", display(p))
	}
	if before.Size() > maxSQLiteDB {
		return nil, "", errf("too_large", "%s is %.1f MB, over the %d MB a query reads", display(p), float64(before.Size())/(1<<20), maxSQLiteDB>>20)
	}
	if why := pendingWrite(p); why != "" {
		return nil, why, nil
	}
	body, err = io.ReadAll(io.LimitReader(f, maxSQLiteDB+1))
	if err != nil {
		return nil, "", ioErr(p, err)
	}
	if len(body) < 100 || string(body[:len(sqliteHeader)]) != sqliteHeader {
		return nil, "", errf("bad_database", "%s is not a SQLite database", display(p))
	}
	// the header again: its change counter moves with every commit, which a modification time
	// as coarse as the filesystem's may not
	var head [100]byte
	if _, err := f.ReadAt(head[:], 0); err != nil {
		return nil, "", ioErr(p, err)
	}
	after, err := f.Stat()
	if err != nil {
		return nil, "", ioErr(p, err)
	}
	if int64(len(body)) != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || !bytes.Equal(head[:], body[:100]) {
		return nil, "is being written", nil
	}
	if why := pendingWrite(p); why != "" {
		return nil, why, nil
	}
	// a WAL database whose log is empty is whole in its file, but a copy in memory has no log to
	// open: it is read as one without
	if body[18] == 2 && body[19] == 2 {
		body[18], body[19] = 1, 1
	}
	return body, "", nil
}

// pendingWrite: the database at p has a journal or a write-ahead log with something in it.
func pendingWrite(p place) string {
	for _, side := range []struct{ suffix, why string }{
		{"-journal", "is being written, or a write was cut short (its own program restores it when it next opens it)"},
		{"-wal", "has changes in its write-ahead log that are not in the file yet"},
	} {
		q := p
		q.rel += side.suffix
		st, err := q.lstat()
		var he *hostError
		switch {
		case err == nil && st.Size > 0:
			return side.why
		case err != nil && !(errors.As(err, &he) && he.code == "not_found"):
			return "has a journal that could not be looked at"
		}
	}
	return ""
}

// oneSelect refuses anything but one SELECT, WITH or VALUES statement: the driver would run each
// statement of a text in turn.
func oneSelect(q string) error {
	if len(q) > maxSQL {
		return errf("bad_args", "the sql is over %d bytes", maxSQL)
	}
	if strings.IndexByte(q, 0) >= 0 {
		return errf("bad_args", "the sql holds a NUL byte")
	}
	code := strings.TrimSpace(sqlCode(q))
	code = strings.TrimSpace(strings.TrimSuffix(code, ";"))
	if strings.Contains(code, ";") {
		return errf("bad_args", "one statement a call")
	}
	first := strings.ToUpper(code)
	if i := strings.IndexFunc(first, func(r rune) bool { return r < 'A' || r > 'Z' }); i >= 0 {
		first = first[:i]
	}
	switch first {
	case "SELECT", "WITH", "VALUES":
		return nil
	}
	return errf("bad_args", "sqlite.query reads: one SELECT (or WITH … SELECT)")
}

// sqlCode is q without its comments, its strings and quoted names left empty.
func sqlCode(q string) string {
	var b strings.Builder
	for i := 0; i < len(q); {
		switch ch := q[i]; {
		case ch == '-' && strings.HasPrefix(q[i:], "--"):
			n := strings.IndexByte(q[i:], '\n')
			if n < 0 {
				return b.String()
			}
			i += n
		case ch == '/' && strings.HasPrefix(q[i:], "/*"):
			n := strings.Index(q[i+2:], "*/")
			if n < 0 {
				return b.String()
			}
			b.WriteByte(' ')
			i += n + 4
		case ch == '\'' || ch == '"' || ch == '`' || ch == '[':
			end := ch
			if ch == '[' {
				end = ']'
			}
			j := i + 1
			for j < len(q) {
				if q[j] == end {
					if end != ']' && j+1 < len(q) && q[j+1] == end {
						j += 2
						continue
					}
					break
				}
				j++
			}
			b.WriteByte(ch)
			b.WriteByte(end)
			i = j + 1
		default:
			b.WriteByte(ch)
			i++
		}
	}
	return b.String()
}

// sqliteParams are the query's values as the driver takes them.
func sqliteParams(in []any) ([]any, error) {
	if len(in) > maxSQLiteParams {
		return nil, errf("bad_args", "at most %d params", maxSQLiteParams)
	}
	out := make([]any, len(in))
	for i, v := range in {
		switch v := v.(type) {
		case nil, bool:
			out[i] = v
		case string:
			if len(v) > maxSQLiteParamLen {
				return nil, errf("bad_args", "param %d is over %d bytes", i+1, maxSQLiteParamLen)
			}
			out[i] = v
		case json.Number:
			if n, err := v.Int64(); err == nil {
				out[i] = n
			} else if f, err := v.Float64(); err == nil {
				out[i] = f
			} else {
				return nil, errf("bad_args", "param %d is not a number SQLite holds", i+1)
			}
		default:
			return nil, errf("bad_args", "param %d is a table: params are strings, numbers and booleans", i+1)
		}
	}
	return out, nil
}
