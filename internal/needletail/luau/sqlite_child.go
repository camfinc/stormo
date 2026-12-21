package luau

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"runtime/debug"
	"strconv"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// SQLiteChild is `needletail sqlite`, sqlite_query's helper (sqlite.go): it confines itself
// (sqlite_confine_*.go), reads a header line {"size": n} and the database's n bytes from in,
// then answers each request line {"sql", "params"} with one line on out: {"columns", "rows",
// "truncated"} or {"error": {"code", "msg"}}. It exits when in ends, or after a failure that
// leaves the copy in doubt.
func SQLiteChild(in io.Reader, out io.Writer) int {
	w := bufio.NewWriter(out)
	say := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			b, _ = json.Marshal(childErr("bad_value", "a row holds a number JSON cannot carry (infinity)"))
		}
		_, _ = w.Write(append(b, '\n'))
		_ = w.Flush()
	}
	if err := confineSQLite(); err != nil {
		say(childErr("unavailable", "the helper could not confine itself: "+err.Error()))
		return 1
	}
	debug.SetMemoryLimit(sqliteMemory / 2)
	r := bufio.NewReaderSize(in, 64<<10)
	var head struct {
		Size int `json:"size"`
	}
	line, err := r.ReadSlice('\n')
	if err != nil || json.Unmarshal(line, &head) != nil || head.Size < 100 || head.Size > maxSQLiteDB {
		say(childErr("bad_args", "no database was handed over"))
		return 1
	}
	body := make([]byte, head.Size)
	if _, err := io.ReadFull(r, body); err != nil {
		say(childErr("bad_args", "the database was cut short"))
		return 1
	}
	ctx := context.Background()
	var s *sqliteCopy
	if failed := guard(func() { s, err = openCopy(ctx, body) }); failed || err != nil {
		say(childErr("bad_database", fmt.Sprintf("could not be opened: %v", err)))
		return 1
	}
	// SQLite holds its own copy now: the Go one goes back to the system before any query, as
	// RLIMIT_DATA counts it while it is mapped
	body = nil
	debug.FreeOSMemory()
	say(map[string]bool{"ok": true})
	dec := json.NewDecoder(r)
	dec.UseNumber()
	for {
		var q sqliteRequest
		if err := dec.Decode(&q); err != nil {
			return 0
		}
		var ans any
		if failed := guard(func() { ans = s.run(ctx, q) }); failed {
			say(childErr("bad_database", "the database could not be read: it may be damaged"))
			return 1
		}
		say(ans)
	}
}

// guard runs f, true when it panicked: a database made to break SQLite fails the query.
func guard(f func()) (failed bool) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if recover() != nil {
			failed = true
		}
	}()
	f()
	return false
}

func childErr(code, msg string) map[string]any {
	if len(msg) > 4<<10 {
		msg = msg[:4<<10] + "…"
	}
	return map[string]any{"error": map[string]string{"code": code, "msg": msg}}
}

// sqliteCopy is the helper's database: a connection to a copy in memory.
type sqliteCopy struct {
	db   *sql.DB
	conn *sql.Conn
}

func (s *sqliteCopy) close() {
	_ = s.conn.Close()
	_ = s.db.Close()
}

// openCopy is a connection to a database in memory with body as its content, for queries only.
func openCopy(ctx context.Context, body []byte) (*sqliteCopy, error) {
	db, err := sql.Open("sqlite", "file::memory:?_defensive=1&_dqs=0&_pragma=trusted_schema(0)&_pragma=temp_store(2)&_pragma=cell_size_check(1)&_pragma=mmap_size(0)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &sqliteCopy{db: db, conn: conn}
	fail := func(err error) (*sqliteCopy, error) { s.close(); return nil, err }
	err = conn.Raw(func(dc any) error {
		d, ok := dc.(interface{ Deserialize([]byte) error })
		if !ok {
			return fmt.Errorf("the driver (%T) cannot open a copy", dc)
		}
		return d.Deserialize(body)
	})
	if err != nil {
		return fail(err)
	}
	for id, n := range map[int]int{
		sqlite3.SQLITE_LIMIT_ATTACHED:            0, // no ATTACH, nor VACUUM INTO, which attaches
		sqlite3.SQLITE_LIMIT_LENGTH:              maxSQLiteValue,
		sqlite3.SQLITE_LIMIT_SQL_LENGTH:          maxSQL,
		sqlite3.SQLITE_LIMIT_COLUMN:              200,
		sqlite3.SQLITE_LIMIT_EXPR_DEPTH:          100,
		sqlite3.SQLITE_LIMIT_COMPOUND_SELECT:     50,
		sqlite3.SQLITE_LIMIT_FUNCTION_ARG:        32,
		sqlite3.SQLITE_LIMIT_VARIABLE_NUMBER:     maxSQLiteParams,
		sqlite3.SQLITE_LIMIT_LIKE_PATTERN_LENGTH: 1000,
		sqlite3.SQLITE_LIMIT_TRIGGER_DEPTH:       1,
		sqlite3.SQLITE_LIMIT_WORKER_THREADS:      0,
	} {
		if _, err := sqlite.Limit(conn, id, n); err != nil {
			return fail(err)
		}
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA query_only=1"); err != nil {
		return fail(err)
	}
	// the schema is read here, so a file that is no database fails as one
	var n int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&n); err != nil {
		return fail(err)
	}
	return s, nil
}

// run is one request's answer.
func (s *sqliteCopy) run(ctx context.Context, q sqliteRequest) any {
	if err := oneSelect(q.SQL); err != nil {
		return childErr("bad_args", err.(*hostError).msg)
	}
	params, err := sqliteParams(q.Params)
	if err != nil {
		return childErr("bad_args", err.(*hostError).msg)
	}
	rows, err := s.conn.QueryContext(ctx, q.SQL, params...)
	if err != nil {
		return childErr("sql", err.Error())
	}
	defer rows.Close()
	return sqliteRows(rows)
}

// sqliteRows is the answer: each row by its columns' names (a NULL is left out, as a nil is in
// Luau), at most maxSQLiteRows and maxSQLiteBytes of them.
func sqliteRows(rows *sql.Rows) any {
	cols, err := rows.Columns()
	if err != nil {
		return childErr("sql", err.Error())
	}
	seen := map[string]bool{}
	for _, name := range cols {
		if seen[name] {
			return childErr("bad_args", fmt.Sprintf("two columns are named %q: name them apart (AS)", name))
		}
		seen[name] = true
	}
	head, _ := json.Marshal(cols)
	if len(head) > maxSQLiteColumns {
		return childErr("bad_args", fmt.Sprintf("the columns' names are over %d KB: name them shorter (AS)", maxSQLiteColumns>>10))
	}
	out, size, truncated := []json.RawMessage{}, 0, false
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if len(out) == maxSQLiteRows {
			truncated = true
			break
		}
		if err := rows.Scan(ptrs...); err != nil {
			return childErr("sql", err.Error())
		}
		row := map[string]any{}
		for i, v := range vals {
			switch v := v.(type) {
			case nil:
				continue
			case int64:
				if v > maxExactInt || v < -maxExactInt {
					row[cols[i]] = strconv.FormatInt(v, 10)
				} else {
					row[cols[i]] = v
				}
			case []byte:
				row[cols[i]] = fmt.Sprintf("(%d bytes)", len(v))
			case time.Time:
				row[cols[i]] = v.Format(time.RFC3339Nano)
			default:
				row[cols[i]] = v
			}
		}
		b, err := json.Marshal(row)
		if err != nil {
			return childErr("bad_value", "a row holds a number JSON cannot carry (infinity)")
		}
		if size += len(b) + 1; size > maxSQLiteBytes { // its comma
			truncated = true
			break
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil && !truncated {
		return childErr("sql", err.Error())
	}
	return map[string]any{"columns": cols, "rows": out, "truncated": truncated}
}
