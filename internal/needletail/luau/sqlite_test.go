package luau

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// The test binary is sqlite_query's helper too: started with childEnv set it is
// `needletail sqlite`; with probeEnv it confines itself as the helper does and reports what it
// can still reach.
const (
	childEnv = "NEEDLETAIL_TEST_SQLITE_CHILD"
	probeEnv = "NEEDLETAIL_TEST_SQLITE_PROBE"
)

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		os.Exit(SQLiteChild(os.Stdin, os.Stdout))
	}
	if p := os.Getenv(probeEnv); p != "" {
		os.Exit(probe(p))
	}
	os.Exit(m.Run())
}

func testSQLite() *osexec.Cmd {
	cmd := osexec.Command(os.Args[0])
	cmd.Env = []string{childEnv + "=1"}
	return cmd
}

// probe confines itself, then reads path from many goroutines (other threads) and allocates
// past the memory cap: each line says what happened.
func probe(path string) int {
	if err := confineSQLite(); err != nil {
		fmt.Println("confine:", err)
		return 1
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	opened := 0
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread() // a thread of its own
			if _, err := os.ReadFile(path); err == nil {
				mu.Lock()
				opened++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	fmt.Println("opened:", opened)
	var keep [][]byte
	for i := 0; i < (sqliteMemory>>20)*2; i++ {
		b := make([]byte, 1<<20)
		for j := range b {
			b[j] = 1
		}
		keep = append(keep, b)
	}
	fmt.Println("allocated past the cap:", len(keep), "MB")
	return 0
}

// makeDB writes a database at p (in DELETE journal mode unless wal) with stmts run in order.
func makeDB(t *testing.T, p string, wal bool, stmts ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	mode := "DELETE"
	if wal {
		mode = "WAL"
	}
	db, err := sql.Open("sqlite", "file:"+p+"?_pragma=journal_mode("+mode+")")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func fileSum(t *testing.T, p string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func value(t *testing.T, res *Result) map[string]any {
	t.Helper()
	if res.Err != nil {
		t.Fatalf("script failed: %v", res.Err)
	}
	var v map[string]any
	if err := json.Unmarshal(res.Value, &v); err != nil {
		t.Fatalf("%s: %v", res.Value, err)
	}
	return v
}

var readCaps = []string{"fs.read:home"}

func TestSQLiteQuery(t *testing.T) {
	rt, _ := newRuntime(t)
	p := filepath.Join(rt.Home, "data", "shop.db")
	makeDB(t, p, false, "CREATE TABLE orders(id INTEGER, day TEXT, total REAL, note TEXT, big INTEGER, raw BLOB)",
		"INSERT INTO orders VALUES (1, '2026-01-02', 10.5, NULL, 9007199254740993, x'0102'), (2, '2026-01-03', 4, 'paid "+secret+"', 7, NULL)")
	sum := fileSum(t, p)
	res, _ := exec(t, rt, readCaps, `
local a = sqlite_query("data/shop.db", "SELECT id, day, total, note, big, raw FROM orders WHERE day >= ? ORDER BY id", {"2026-01-01"})
local n = sqlite_query("data/shop.db", "/* ; */ WITH t AS (SELECT count(*) AS n FROM orders WHERE note IS NULL OR note <> ';') SELECT n FROM t;")
return {first = a.rows[1], second = a.rows[2], count = #a.rows, columns = a.columns, truncated = a.truncated, n = n.rows[1].n}`)
	v := value(t, res)
	first, second := v["first"].(map[string]any), v["second"].(map[string]any)
	if v["count"] != 2.0 || v["n"] != 2.0 || v["truncated"] != false || len(v["columns"].([]any)) != 6 {
		t.Fatalf("answer %s", res.Value)
	}
	if _, ok := first["note"]; ok || first["big"] != "9007199254740993" || first["raw"] != "(2 bytes)" || first["total"] != 10.5 || first["day"] != "2026-01-02" {
		t.Errorf("first row %v", first)
	}
	if note := second["note"].(string); strings.Contains(note, secret) || !strings.Contains(note, "[REDACTED]") {
		t.Errorf("a secret in a row reached the script: %q", note)
	}
	if fileSum(t, p) != sum {
		t.Error("reading changed the database file")
	}
	for _, side := range []string{"-journal", "-wal", "-shm"} {
		if _, err := os.Stat(p + side); err == nil {
			t.Errorf("reading left %s", side)
		}
	}
}

// Every query of a run sees the copy its first query took, whatever is written meanwhile.
func TestSQLiteOneCopyARun(t *testing.T) {
	rt, _ := newRuntime(t)
	p := filepath.Join(rt.Home, "n.db")
	makeDB(t, p, false, "CREATE TABLE t(x)", "INSERT INTO t VALUES (1)")
	src := `
local a = sqlite_query("n.db", "SELECT count(*) AS n FROM t").rows[1].n
write_file("go.txt", "1")
local b = sqlite_query("n.db", "SELECT count(*) AS n FROM t").rows[1].n
return {a = a, b = b}`
	// the test writes between the two queries when the script writes its marker
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := os.Stat(filepath.Join(rt.Home, "go.txt")); err == nil {
				makeDB(t, p, false, "INSERT INTO t VALUES (2)")
				return
			}
		}
	}()
	res, _ := exec(t, rt, []string{"fs.read:home", "fs.write:home"}, src)
	close(stop)
	<-done
	v := value(t, res)
	if v["a"] != v["b"] {
		t.Errorf("the run saw two states: %v then %v", v["a"], v["b"])
	}
}

func TestSQLiteRefusals(t *testing.T) {
	rt, _ := newRuntime(t)
	p := filepath.Join(rt.Home, "shop.db")
	makeDB(t, p, false, "CREATE TABLE t(x)", "INSERT INTO t VALUES (1)", "CREATE VIEW v AS SELECT x FROM t")
	makeDB(t, filepath.Join(rt.Home, "state", "private.db"), false, "CREATE TABLE t(x)")
	if err := os.Symlink(p, filepath.Join(rt.Home, "link.db")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(rt.Home, "notes.txt"), strings.Repeat("not a database ", 20))
	other := filepath.Join(t.TempDir(), "outside.db")
	makeDB(t, other, false, "CREATE TABLE secret(x)", "INSERT INTO secret VALUES ('outside')")
	sum := fileSum(t, p)
	for _, c := range []struct{ src, code string }{
		{`sqlite_query("shop.db", "DELETE FROM t")`, "bad_args"},
		{`sqlite_query("shop.db", "SELECT 1; DELETE FROM t")`, "bad_args"},
		{`sqlite_query("shop.db", "SELECT 1; ATTACH '` + other + `' AS o")`, "bad_args"},
		{`sqlite_query("shop.db", "ATTACH '` + other + `' AS o")`, "bad_args"},
		{`sqlite_query("shop.db", "VACUUM INTO '` + filepath.Join(rt.Home, "copy.db") + `'")`, "bad_args"},
		{`sqlite_query("shop.db", "PRAGMA query_only=0")`, "bad_args"},
		{`sqlite_query("shop.db", "WITH x AS (SELECT 1) DELETE FROM t")`, "sql"},
		{`sqlite_query("shop.db", "SELECT * FROM nope")`, "sql"},
		{`sqlite_query("shop.db", "SELECT ?", {{1}})`, "bad_args"},
		{`sqlite_query("link.db", "SELECT 1")`, "symlink"},
		{`sqlite_query("state/private.db", "SELECT 1")`, "refused"},
		{`sqlite_query("notes.txt", "SELECT 1")`, "bad_database"},
		{`sqlite_query("missing.db", "SELECT 1")`, "not_found"},
	} {
		res, _ := exec(t, rt, readCaps, c.src)
		if res.Err == nil || !strings.Contains(res.Err.Msg, c.code+":") {
			t.Errorf("%s: got %v, want %s", c.src, res.Err, c.code)
		}
	}
	res, _ := exec(t, rt, nil, `sqlite_query("shop.db", "SELECT 1")`)
	if res.Err == nil || !strings.Contains(res.Err.Msg, "denied") {
		t.Errorf("without fs.read: %v", res.Err)
	}
	if fileSum(t, p) != sum {
		t.Error("a refused statement changed the file")
	}
	if _, err := os.Stat(filepath.Join(rt.Home, "copy.db")); err == nil {
		t.Error("VACUUM INTO wrote a file")
	}
	// the view still reads: the schema is the database's own
	res, _ = exec(t, rt, readCaps, `return sqlite_query("shop.db", "SELECT x FROM v").rows[1].x`)
	if res.Err != nil || string(res.Value) != "1" {
		t.Errorf("a view: %v %s", res.Err, res.Value)
	}
}

// A database a write is under way in (or was cut short in) is not copied half-written; a WAL
// database is read when its log is empty, and not while it holds pages.
func TestSQLiteJournalsAndWAL(t *testing.T) {
	rt, _ := newRuntime(t)
	sqliteTries, sqliteWait = 2, 0
	defer func() { sqliteTries, sqliteWait = 5, 200e6 }()
	p := filepath.Join(rt.Home, "j.db")
	makeDB(t, p, false, "CREATE TABLE t(x)", "INSERT INTO t VALUES (1)")
	write(t, p+"-journal", "a journal")
	res, _ := exec(t, rt, readCaps, `sqlite_query("j.db", "SELECT x FROM t")`)
	if res.Err == nil || !strings.Contains(res.Err.Msg, "busy:") {
		t.Errorf("with a journal: %v", res.Err)
	}
	if err := os.WriteFile(p+"-journal", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ = exec(t, rt, readCaps, `return sqlite_query("j.db", "SELECT x FROM t").rows[1].x`)
	if res.Err != nil {
		t.Errorf("an empty journal is no write: %v", res.Err)
	}

	w := filepath.Join(rt.Home, "w.db")
	db, err := sql.Open("sqlite", "file:"+w+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"CREATE TABLE t(x)", "INSERT INTO t VALUES (1)"} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	res, _ = exec(t, rt, readCaps, `sqlite_query("w.db", "SELECT x FROM t")`)
	if res.Err == nil || !strings.Contains(res.Err.Msg, "busy:") {
		t.Errorf("a WAL holding pages: %v", res.Err)
	}
	if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	res, _ = exec(t, rt, readCaps, `return sqlite_query("w.db", "SELECT x FROM t").rows[1].x`)
	if res.Err != nil || string(res.Value) != "1" {
		t.Errorf("a checkpointed WAL database: %v %s", res.Err, res.Value)
	}
}

// A damaged database fails the call; the runtime goes on.
func TestSQLiteDamaged(t *testing.T) {
	rt, _ := newRuntime(t)
	p := filepath.Join(rt.Home, "d.db")
	var stmts []string
	stmts = append(stmts, "CREATE TABLE t(x TEXT)", "CREATE INDEX i ON t(x)")
	for i := 0; i < 200; i++ {
		stmts = append(stmts, "INSERT INTO t VALUES (hex(randomblob(200)))")
	}
	makeDB(t, p, false, stmts...)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for i := 4096 + 100; i < len(b); i += 997 {
		b[i] ^= 0xa5
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ := exec(t, rt, readCaps, `return #sqlite_query("d.db", "SELECT x FROM t ORDER BY x").rows`)
	if res.Err == nil {
		t.Logf("a damaged database read anyway: %s", res.Value)
	}
	res, _ = exec(t, rt, readCaps, `return 1`)
	if res.Err != nil {
		t.Fatalf("the runtime broke: %v", res.Err)
	}
}

func TestSQLiteLimits(t *testing.T) {
	rt, _ := newRuntime(t)
	for _, n := range []string{"a", "b", "c"} {
		makeDB(t, filepath.Join(rt.Home, n+".db"), false, "CREATE TABLE t(x)", "INSERT INTO t VALUES (1)")
	}
	res, _ := exec(t, rt, readCaps, `sqlite_query("a.db", "SELECT 1") sqlite_query("b.db", "SELECT 1") sqlite_query("c.db", "SELECT 1")`)
	if res.Err == nil || !strings.Contains(res.Err.Msg, "quota:") {
		t.Errorf("a third database: %v", res.Err)
	}
	res, _ = exec(t, rt, readCaps, `local r = sqlite_query("a.db", "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n LIMIT 6000) SELECT i FROM n") return {n = #r.rows, cut = r.truncated}`)
	if v := value(t, res); v["n"] != 5000.0 || v["cut"] != true {
		t.Errorf("rows: %s", res.Value)
	}
	res, _ = exec(t, rt, readCaps, `local r = sqlite_query("a.db", "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n LIMIT 3000) SELECT i, printf('%.900c', 'x') AS pad FROM n") return {n = #r.rows, cut = r.truncated}`)
	if v := value(t, res); v["cut"] != true || v["n"].(float64) >= 3000 {
		t.Errorf("bytes: %s", res.Value)
	}
	res, _ = exec(t, rt, readCaps, `sqlite_query("a.db", "SELECT zeroblob(100000000)")`)
	if res.Err == nil {
		t.Error("a value over the length limit was made")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1e9)
	defer cancel()
	r, _, err := rt.Exec(ctx, Exec{Name: "t", Session: "s1", Header: &Header{Format: 1, Caps: readCaps},
		Source: []byte(`sqlite_query("a.db", "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT count(*) FROM n")`)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Err == nil {
		t.Error("an endless query was not stopped")
	}
	// the answers enter the script: they count against the run's read quota
	caps, err := NewCaps(readCaps, readCaps)
	if err != nil {
		t.Fatal(err)
	}
	c := rt.NewCall("t", "s1", caps, false)
	c.read = ReadQuota - 1500
	if _, err := sqliteQuery(context.Background(), c, json.RawMessage(`{"path": "a.db", "sql": "SELECT 1 AS x"}`)); err != nil {
		t.Fatalf("a small answer: %v", err)
	}
	if _, err := sqliteQuery(context.Background(), c, json.RawMessage(`{"path": "a.db", "sql": "SELECT printf('%.2000c', 'x') AS pad"}`)); err == nil || !strings.Contains(err.Error(), "quota") {
		t.Errorf("an answer past the read quota: %v", err)
	}
	c.closeSQLite() // the run's end
	// column names past their bound are refused, not a helper killed
	long := strings.Repeat("c", 20<<10)
	res, _ = exec(t, rt, readCaps, `return sqlite_query("a.db", "SELECT 1 AS `+long+`1, 2 AS `+long+`2")`)
	if res.Err == nil || !strings.Contains(res.Err.Msg, "names") {
		t.Errorf("long column names: %v", res.Err)
	}
	res, _ = exec(t, rt, readCaps, `return #sqlite_query("a.db", "SELECT 1 AS x").rows`)
	if res.Err != nil {
		t.Errorf("after the refusal: %v", res.Err)
	}
	waitHelpers(t)
}

// luau_test's dry run reads databases: a tool built on one can be tried.
func TestSQLiteDryRun(t *testing.T) {
	rt, _ := newRuntime(t)
	makeDB(t, filepath.Join(rt.Home, "a.db"), false, "CREATE TABLE t(x)", "INSERT INTO t VALUES (3)")
	res, _, err := rt.Exec(context.Background(), Exec{Name: "t", Session: "s1", DryRun: true, Header: &Header{Format: 1, Caps: readCaps},
		Source: []byte(`return sqlite_query("a.db", "SELECT x FROM t").rows[1].x`)})
	if err != nil || res.Err != nil || string(res.Value) != "3" {
		t.Fatalf("%v %v %s", err, res.Err, res.Value)
	}
}

// The run's deadline stops a query whose first row is instant and whose next step never ends.
func TestSQLiteDeadlineAfterFirstRow(t *testing.T) {
	rt, _ := newRuntime(t)
	makeDB(t, filepath.Join(rt.Home, "a.db"), false, "CREATE TABLE t(x)", "INSERT INTO t VALUES (1), (2)")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	done := make(chan *Result, 1)
	go func() {
		r, _, err := rt.Exec(ctx, Exec{Name: "t", Session: "s1", Header: &Header{Format: 1, Caps: readCaps},
			Source: []byte(`return #sqlite_query("a.db", "SELECT x, CASE WHEN x = 1 THEN 0 ELSE (WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT count(*) FROM n) END AS y FROM t ORDER BY x").rows`)})
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	select {
	case r := <-done:
		if r != nil && r.Err == nil {
			t.Errorf("the endless query answered: %s", r.Value)
		}
		t.Logf("stopped after %v: %v", time.Since(start), r.Err)
	case <-time.After(20 * time.Second):
		t.Fatal("the query ran past the deadline")
	}
	waitHelpers(t)
}

// waitHelpers fails when a helper outlives its run.
func waitHelpers(t *testing.T) {
	t.Helper()
	for i := 0; sqliteLive.Load() != 0; i++ {
		if i == 50 {
			t.Fatalf("%d helpers outlived their run", sqliteLive.Load())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// A query that holds more than the helper's memory fails; the runtime goes on. The helper's
// confinement holds on every thread. Linux only: the cap and the confinement are.
func TestSQLiteConfined(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the helper is confined on Linux only")
	}
	secretFile := filepath.Join(t.TempDir(), "secret")
	write(t, secretFile, "x")
	cmd := osexec.Command(os.Args[0])
	cmd.Env = []string{probeEnv + "=" + secretFile, "GOTRACEBACK=none"}
	out, err := cmd.CombinedOutput()
	t.Logf("probe: %v\n%s", err, out)
	if !strings.Contains(string(out), "opened: 0") {
		t.Error("a confined helper read a file")
	}
	if strings.Contains(string(out), "allocated past the cap") {
		t.Error("the helper's memory is not capped")
	}

	rt, _ := newRuntime(t)
	makeDB(t, filepath.Join(rt.Home, "a.db"), false, "CREATE TABLE t(x)", "INSERT INTO t VALUES (1)")
	res, _ := exec(t, rt, readCaps, `return sqlite_query("a.db", "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n LIMIT 6000000) SELECT count(DISTINCT printf('%.200c', 'x') || i) AS n FROM n").rows[1].n`)
	// SQLite's allocator fails first (an error the helper survives), or Go's heap does (the helper
	// dies): either way the query fails and nothing else
	if res.Err == nil || !strings.Contains(res.Err.Msg, "resources:") && !strings.Contains(res.Err.Msg, "out of memory") {
		t.Errorf("a query over the memory cap: %v %s", res.Err, res.Value)
	}
	res, _ = exec(t, rt, readCaps, `return sqlite_query("a.db", "SELECT x FROM t").rows[1].x`)
	if res.Err != nil || string(res.Value) != "1" {
		t.Errorf("after: %v %s", res.Err, res.Value)
	}
	waitHelpers(t)
}

// A helper that refuses before reading (it could not confine itself) says why, even when the
// database is larger than what the pipe holds and the write failed first.
func TestSQLiteRefusedBeforeRead(t *testing.T) {
	rt, _ := newRuntime(t)
	rt.SQLite = func() *osexec.Cmd {
		return osexec.Command("sh", "-c", `printf '%s\n' '{"error":{"code":"unavailable","msg":"the helper could not confine itself: landlock is not available"}}'`)
	}
	stmts := []string{"CREATE TABLE t(x)"}
	for i := 0; i < 200; i++ {
		stmts = append(stmts, "INSERT INTO t VALUES (randomblob(8000))")
	}
	makeDB(t, filepath.Join(rt.Home, "big.db"), false, stmts...)
	res, _ := exec(t, rt, readCaps, `return sqlite_query("big.db", "SELECT 1")`)
	if res.Err == nil || !strings.Contains(res.Err.Msg, "unavailable") || !strings.Contains(res.Err.Msg, "confine") {
		t.Errorf("a refusal before reading: %v", res.Err)
	}
	waitHelpers(t)
}
