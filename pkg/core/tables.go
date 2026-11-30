package core

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/camfinc/stormo/pkg/manifest"
)

// The agents' shared tables (docs/tables.md). An agent declares each one in its agent.yaml
// (tables:); the core keeps the rows in tables.db, a file of its own beside core.db, as
// <agent>__<name>, and migrates a table when its definition changes. Other agents and people
// reach a table as its access says. An agent's internal data never comes here: it stays in the
// agent's own state, which nobody else sees.
//
// tables.db is a persisted format: its own tables (stormo_*) move forward by PRAGMA user_version
// like core.db's, and an agent's table is <agent>__<name> with the core's columns _id, _created,
// _at, _by and _untrusted before the declared ones. A declared column carries no SQLite type: the
// core checks every value against the definition (times are Unix milliseconds, bools 0 or 1, json
// its text).

// TablesPath is the tables' database under the instance.
func TablesPath(root string) string { return filepath.Join(CoreDir(root), "tables.db") }

// tablesMigrations are tables.db's own schema, in order (append only).
var tablesMigrations = []string{
	// 1: the applied definitions and the agents' proposals
	`CREATE TABLE stormo_tables(
		owner TEXT NOT NULL, name TEXT NOT NULL,
		def TEXT NOT NULL, hash TEXT NOT NULL,
		created INTEGER NOT NULL, applied INTEGER NOT NULL,
		retired INTEGER NOT NULL DEFAULT 0,
		error TEXT NOT NULL DEFAULT '', wanted TEXT NOT NULL DEFAULT '',
		PRIMARY KEY(owner, name));
	CREATE TABLE stormo_table_proposals(
		id INTEGER PRIMARY KEY, owner TEXT NOT NULL, name TEXT NOT NULL,
		def TEXT NOT NULL, remove INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '',
		untrusted TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL,
		status TEXT NOT NULL DEFAULT 'open', decided INTEGER NOT NULL DEFAULT 0,
		decided_by TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '');
	CREATE INDEX stormo_table_proposals_open ON stormo_table_proposals(status, owner);`,
}

// System columns, before the declared ones in every table.
var systemColumns = []string{"_id", "_created", "_at", "_by", "_untrusted"}

// Bounds of the rows.
const (
	MaxRowsPerTable = 500_000
	MaxPutRows      = 200
	MaxValueBytes   = 64 << 10
	MaxRowsAnswer   = 500
	maxAnswerBytes  = 256 << 10
)

// Tables keeps the agents' shared tables; safe for concurrent use.
type Tables struct {
	db     *sql.DB
	path   string
	root   string
	secret string
	// backups is where snapshots go (VACUUM INTO); KeepHourly/KeepDaily how many stay.
	backups string
	now     func() time.Time
	// notify tells an agent what became of its proposal (the bus's core notice); nil: nobody.
	notify func(agent, subject, body string)
	// apply writes an accepted proposal into the agent's agent.yaml (config.Apply); tests replace it.
	apply func(owner, name string, def *manifest.Table) error

	mu     sync.Mutex
	agents map[string]*tableOwner
	// lastSnap is when the latest scheduled snapshot was taken.
	lastSnap time.Time
}

// tableOwner is what the core last read of one agent's agent.yaml.
type tableOwner struct {
	unit   string
	tables []manifest.Table
	mod    time.Time
	size   int64
	// bad is the file's last parse error, logged once; the last good definitions stay.
	bad string
}

// TablesOptions configure OpenTables.
type TablesOptions struct {
	Path         string
	Root         string
	SecretPrefix string
	Backups      string
	Now          func() time.Time
	Notify       func(agent, subject, body string)
	Apply        func(owner, name string, def *manifest.Table) error
}

// OpenTables opens (creating) tables.db and migrates its own schema. It does not read the agents'
// definitions yet: Refresh does, on boot and before every call.
func OpenTables(o TablesOptions) (*Tables, error) {
	if err := os.MkdirAll(filepath.Dir(o.Path), 0o700); err != nil {
		return nil, err
	}
	// 0600 before SQLite touches it: rows can hold clients' details.
	if f, err := os.OpenFile(o.Path, os.O_CREATE|os.O_RDONLY, 0o600); err == nil {
		f.Close()
	}
	db, err := sql.Open("sqlite", "file:"+o.Path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(wal)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	t := &Tables{db: db, path: o.Path, root: o.Root, secret: o.SecretPrefix, backups: o.Backups, now: o.Now, notify: o.Notify,
		apply: o.Apply, agents: map[string]*tableOwner{}}
	if t.now == nil {
		t.now = time.Now
	}
	if t.backups == "" {
		t.backups = filepath.Join(filepath.Dir(o.Path), "backups", "tables")
	}
	if err := t.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("tables.db %s: %w", o.Path, err)
	}
	return t, nil
}

// Close closes tables.db.
func (t *Tables) Close() error { return t.db.Close() }

func (t *Tables) migrate() error {
	var v int
	if err := t.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v > len(tablesMigrations) {
		return fmt.Errorf("schema version %d is newer than this stormo understands (%d); upgrade stormo", v, len(tablesMigrations))
	}
	for ; v < len(tablesMigrations); v++ {
		tx, err := t.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(tablesMigrations[v]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, v+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// physical is an agent's table's name in tables.db.
func physical(owner, name string) string { return owner + "__" + name }

// quote is an SQL identifier (every name the core writes is quoted).
func quote(id string) string { return `"` + strings.ReplaceAll(id, `"`, `""`) + `"` }

// appliedTable is a stormo_tables row.
type appliedTable struct {
	Owner, Name string
	Def         manifest.Table
	Hash        string
	Created     int64
	Applied     int64
	Retired     int64
	Error       string
	Wanted      string
}

func scanApplied(rows *sql.Rows) ([]appliedTable, error) {
	defer rows.Close()
	out := []appliedTable{}
	for rows.Next() {
		var a appliedTable
		var def string
		if err := rows.Scan(&a.Owner, &a.Name, &def, &a.Hash, &a.Created, &a.Applied, &a.Retired, &a.Error, &a.Wanted); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(def), &a.Def); err != nil {
			return nil, fmt.Errorf("%s.%s: applied definition unreadable: %w", a.Owner, a.Name, err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const appliedCols = `owner, name, def, hash, created, applied, retired, error, wanted`

func (t *Tables) applied(owner string) (map[string]appliedTable, error) {
	q, args := `SELECT `+appliedCols+` FROM stormo_tables`, []any{}
	if owner != "" {
		q, args = q+` WHERE owner = ?`, []any{owner}
	}
	rows, err := t.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	list, err := scanApplied(rows)
	if err != nil {
		return nil, err
	}
	out := map[string]appliedTable{}
	for _, a := range list {
		out[a.Owner+"."+a.Name] = a
	}
	return out, nil
}

// Refresh reads every agent's agent.yaml that changed since the last read and brings its tables
// to the definitions there. A file that does not parse, or an agent whose directory is gone, keeps
// what was applied last: only a definition read in full retires a table. force retries
// definitions that failed before.
func (t *Tables) Refresh(force bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh(force)
}

func (t *Tables) refresh(force bool) {
	for _, id := range manifest.AgentIDs(t.root) {
		p := filepath.Join(manifest.AgentDir(t.root, id), "agent.yaml")
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		o := t.agents[id]
		if o != nil && !force && st.ModTime().Equal(o.mod) && st.Size() == o.size {
			continue
		}
		a, err := manifest.Load(t.root, id, t.secret)
		if err != nil {
			if o == nil {
				o = &tableOwner{}
				t.agents[id] = o
			}
			if o.bad != err.Error() {
				log.Printf("tables: %s: agent.yaml does not load, keeping its tables as they were (%v)", id, err)
			}
			o.bad, o.mod, o.size = err.Error(), st.ModTime(), st.Size()
			continue
		}
		if o == nil {
			o = &tableOwner{}
			t.agents[id] = o
		}
		o.unit, o.tables, o.mod, o.size, o.bad = a.Unit, a.Tables, st.ModTime(), st.Size(), ""
		for _, e := range t.sync(id, a.Tables, force) {
			log.Printf("tables: %s: %v", id, e)
		}
	}
}

// sync brings one agent's tables to defs (every one in it applied or its failure recorded).
func (t *Tables) sync(owner string, defs []manifest.Table, force bool) []error {
	applied, err := t.applied(owner)
	if err != nil {
		return []error{err}
	}
	var errs []error
	declared := map[string]bool{}
	for _, d := range defs {
		declared[d.Name] = true
	}
	for _, d := range defs {
		cur, ok := applied[owner+"."+d.Name]
		if !ok && d.Was != "" && !declared[d.Was] {
			if old, had := applied[owner+"."+d.Was]; had {
				if err := t.renameTable(old, d.Name); err != nil {
					errs = append(errs, t.failed(owner, d, fmt.Errorf("rename %s to %s: %w", d.Was, d.Name, err)))
					continue
				}
				old.Name = d.Name
				cur, ok = old, true
				delete(applied, owner+"."+d.Was)
			}
		}
		switch {
		case !ok:
			if err := t.create(owner, d); err != nil {
				errs = append(errs, t.failed(owner, d, err))
			}
		case cur.Hash != d.Hash() || cur.Retired != 0:
			if cur.Wanted == d.Hash() && !force && cur.Retired == 0 {
				continue // failed before as it is; a change to it, a forced refresh or a boot retries
			}
			if err := t.alter(cur, d); err != nil {
				t.applyMeta(cur, d)
				errs = append(errs, t.failed(owner, d, err))
			}
		case cur.Error != "":
			_, _ = t.db.Exec(`UPDATE stormo_tables SET error = '', wanted = '' WHERE owner = ? AND name = ?`, owner, d.Name)
		}
	}
	for _, a := range applied {
		if !declared[a.Name] && a.Retired == 0 {
			// gone from a definition read in full: hidden, its rows kept (stormo tables drop removes them)
			if _, err := t.db.Exec(`UPDATE stormo_tables SET retired = ? WHERE owner = ? AND name = ?`, t.now().UnixMilli(), owner, a.Name); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errs
}

// applyMeta applies what needs no migration, who reaches the table, whether its rows hold
// untrusted input and its description, even when the rest of d is refused: narrowing access never
// waits on a type that does not fit.
func (t *Tables) applyMeta(cur appliedTable, d manifest.Table) {
	m := cur.Def
	m.Access, m.Untrusted, m.Description = d.Access, d.Untrusted, d.Description
	if m.Hash() == cur.Hash {
		return
	}
	def, _ := json.Marshal(m)
	if _, err := t.db.Exec(`UPDATE stormo_tables SET def = ?, hash = ? WHERE owner = ? AND name = ?`, string(def), m.Hash(), cur.Owner, cur.Name); err != nil {
		log.Printf("tables: %s.%s: access not applied: %v", cur.Owner, cur.Name, err)
	}
}

// failed records that d could not be applied: the table keeps its last applied definition.
func (t *Tables) failed(owner string, d manifest.Table, err error) error {
	_, _ = t.db.Exec(`UPDATE stormo_tables SET error = ?, wanted = ? WHERE owner = ? AND name = ?`, clip(err.Error(), 500), d.Hash(), owner, d.Name)
	return fmt.Errorf("table %s not brought to its definition: %w", d.Name, err)
}

func (t *Tables) create(owner string, d manifest.Table) error {
	tx, err := t.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	name := physical(owner, d.Name)
	cols := []string{"_id INTEGER PRIMARY KEY", "_created INTEGER NOT NULL", "_at INTEGER NOT NULL", "_by TEXT NOT NULL", "_untrusted TEXT NOT NULL DEFAULT ''"}
	for _, c := range d.Columns {
		cols = append(cols, quote(c.Name))
	}
	if _, err := tx.Exec(`CREATE TABLE ` + quote(name) + `(` + strings.Join(cols, ", ") + `)`); err != nil {
		return err
	}
	if err := setIndexes(tx, name, d); err != nil {
		return err
	}
	def, _ := json.Marshal(d)
	now := t.now().UnixMilli()
	if _, err := tx.Exec(`INSERT INTO stormo_tables(owner, name, def, hash, created, applied) VALUES(?,?,?,?,?,?)`, owner, d.Name, string(def), d.Hash(), now, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (t *Tables) renameTable(old appliedTable, to string) error {
	if err := t.snapshot("pre-rename"); err != nil {
		return err
	}
	tx, err := t.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`ALTER TABLE ` + quote(physical(old.Owner, old.Name)) + ` RENAME TO ` + quote(physical(old.Owner, to))); err != nil {
		return err
	}
	// a table of that name retired earlier would collide: the rename is refused above by SQLite
	if _, err := tx.Exec(`UPDATE stormo_tables SET name = ? WHERE owner = ? AND name = ?`, to, old.Owner, old.Name); err != nil {
		return err
	}
	return tx.Commit()
}

// physicalColumns are a table's columns in tables.db, declared ones only (in file order).
func physicalColumns(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, name string) ([]string, error) {
	rows, err := q.Query(`SELECT name FROM pragma_table_info(?)`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(n, "_") {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// alter brings an applied table to d: new columns are added, renamed ones renamed (was:), a column
// whose type changed is converted (refused when a value does not convert), the key and indexes
// follow. A column d no longer has stays in the file, hidden, with its values (declaring it again
// brings them back, checked against its type). A change that rewrites values, the key or a name is
// preceded by a snapshot.
func (t *Tables) alter(cur appliedTable, d manifest.Table) error {
	name := physical(cur.Owner, cur.Name)
	have, err := physicalColumns(t.db, name)
	if err != nil {
		return err
	}
	type change struct {
		col          manifest.Column
		from         string // the column it was ("" new)
		oldType      string // "" unknown (a hidden column brought back)
		add, convert bool
	}
	changes := []change{}
	rewrites := !slices.Equal(cur.Def.Key, d.Key)
	for _, c := range d.Columns {
		switch {
		case slices.Contains(have, c.Name):
			oc, declared := cur.Def.Column(c.Name)
			ch := change{col: c, from: c.Name}
			switch {
			case !declared:
				ch.convert = true // hidden before: its values are checked against the type
			case oc.Type != c.Type:
				ch.oldType, ch.convert = oc.Type, true
			}
			changes = append(changes, ch)
		case c.Was != "" && slices.Contains(have, c.Was):
			oc, declared := cur.Def.Column(c.Was)
			ch := change{col: c, from: c.Was}
			if !declared || oc.Type != c.Type {
				ch.oldType, ch.convert = oc.Type, true
			}
			rewrites = true
			changes = append(changes, ch)
		default:
			changes = append(changes, change{col: c, add: true})
		}
		if changes[len(changes)-1].convert {
			rewrites = true
		}
	}
	if rewrites {
		if err := t.snapshot("pre-migrate"); err != nil {
			return err
		}
	}
	tx, err := t.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, ch := range changes {
		switch {
		case ch.add:
			if _, err := tx.Exec(`ALTER TABLE ` + quote(name) + ` ADD COLUMN ` + quote(ch.col.Name)); err != nil {
				return err
			}
			continue
		case ch.from != ch.col.Name:
			if _, err := tx.Exec(`ALTER TABLE ` + quote(name) + ` RENAME COLUMN ` + quote(ch.from) + ` TO ` + quote(ch.col.Name)); err != nil {
				return err
			}
		}
		if ch.convert {
			if err := convertColumn(tx, name, ch.col, ch.oldType); err != nil {
				return err
			}
		}
	}
	for _, k := range d.Key {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM ` + quote(name) + ` WHERE ` + quote(k) + ` IS NULL`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%d rows have no %s, so it cannot be part of the key", n, k)
		}
	}
	if err := setIndexes(tx, name, d); err != nil {
		return err
	}
	def, _ := json.Marshal(d)
	if _, err := tx.Exec(`UPDATE stormo_tables SET def = ?, hash = ?, applied = ?, retired = 0, error = '', wanted = '' WHERE owner = ? AND name = ?`,
		string(def), d.Hash(), t.now().UnixMilli(), cur.Owner, cur.Name); err != nil {
		return err
	}
	return tx.Commit()
}

// convertColumn checks (and converts) every value of a column against its new type.
func convertColumn(tx *sql.Tx, table string, c manifest.Column, oldType string) error {
	rows, err := tx.Query(`SELECT _id, ` + quote(c.Name) + ` FROM ` + quote(table) + ` WHERE ` + quote(c.Name) + ` IS NOT NULL`)
	if err != nil {
		return err
	}
	type upd struct {
		id int64
		v  any
	}
	ups := []upd{}
	bad, sample := 0, ""
	for rows.Next() {
		var id int64
		var v any
		if err := rows.Scan(&id, &v); err != nil {
			rows.Close()
			return err
		}
		in := v
		if oldType != "" {
			in = decodeValue(oldType, v)
		}
		nv, err := encodeValue(c.Type, in)
		if err != nil {
			bad++
			if sample == "" {
				sample = fmt.Sprintf("row %d: %v", id, err)
			}
			continue
		}
		if !sameStored(v, nv) {
			ups = append(ups, upd{id, nv})
		}
	}
	rows.Close()
	if bad > 0 {
		return fmt.Errorf("%d values of %s are not %s (%s)", bad, c.Name, c.Type, sample)
	}
	for _, u := range ups {
		if _, err := tx.Exec(`UPDATE `+quote(table)+` SET `+quote(c.Name)+` = ? WHERE _id = ?`, u.v, u.id); err != nil {
			return err
		}
	}
	return nil
}

// sameStored is whether a stored value and a re-encoded one are the same SQLite value.
func sameStored(a, b any) bool {
	switch x := a.(type) {
	case []byte:
		if s, ok := b.(string); ok {
			return string(x) == s
		}
	}
	return fmt.Sprintf("%T:%v", a, a) == fmt.Sprintf("%T:%v", b, b)
}

// setIndexes makes a table's indexes the definition's: the key as a unique index, the others as
// plain ones; indexes the definition dropped are dropped.
func setIndexes(tx *sql.Tx, table string, d manifest.Table) error {
	type ix struct {
		name   string
		unique bool
		cols   string
	}
	rows, err := tx.Query(`SELECT name, "unique", origin FROM pragma_index_list(?)`, table)
	if err != nil {
		return err
	}
	have := []ix{}
	for rows.Next() {
		var n, origin string
		var u int
		if err := rows.Scan(&n, &u, &origin); err != nil {
			rows.Close()
			return err
		}
		if origin == "c" {
			have = append(have, ix{name: n, unique: u == 1})
		}
	}
	rows.Close()
	for i := range have {
		cr, err := tx.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, have[i].name)
		if err != nil {
			return err
		}
		cols := []string{}
		for cr.Next() {
			var c string
			if err := cr.Scan(&c); err != nil {
				cr.Close()
				return err
			}
			cols = append(cols, c)
		}
		cr.Close()
		have[i].cols = strings.Join(cols, ",")
	}
	want := []ix{}
	if len(d.Key) > 0 {
		want = append(want, ix{unique: true, cols: strings.Join(d.Key, ",")})
	}
	for _, i := range d.Indexes {
		want = append(want, ix{cols: strings.Join(i, ",")})
	}
	match := func(a, b ix) bool { return a.unique == b.unique && a.cols == b.cols }
	for _, h := range have {
		if !slices.ContainsFunc(want, func(w ix) bool { return match(w, h) }) {
			if _, err := tx.Exec(`DROP INDEX ` + quote(h.name)); err != nil {
				return err
			}
		}
	}
	for _, w := range want {
		if slices.ContainsFunc(have, func(h ix) bool { return match(w, h) }) {
			continue
		}
		cols := []string{}
		for _, c := range strings.Split(w.cols, ",") {
			cols = append(cols, quote(c))
		}
		kind, label := "INDEX", "ix_"+strings.ReplaceAll(w.cols, ",", "_")
		if w.unique {
			kind, label = "UNIQUE INDEX", "key"
		}
		n := table + "__" + label + "_" + fmt.Sprint(time.Now().UnixNano()%1_000_000)
		if _, err := tx.Exec(`CREATE ` + kind + ` ` + quote(n) + ` ON ` + quote(table) + `(` + strings.Join(cols, ", ") + `)`); err != nil {
			if w.unique && strings.Contains(err.Error(), "UNIQUE") {
				return fmt.Errorf("rows share a key (%s): make them unique first", w.cols)
			}
			return err
		}
	}
	return nil
}

// TableInfo is one table as a caller sees it.
type TableInfo struct {
	Table       string               `json:"table"` // <agent>.<name>
	Owner       string               `json:"owner"`
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	Columns     []manifest.Column    `json:"columns"`
	Key         []string             `json:"key,omitempty"`
	Indexes     [][]string           `json:"indexes,omitempty"`
	Access      manifest.TableAccess `json:"access"`
	// Level is how far the caller reaches it (read or write).
	Level     manifest.Level `json:"level"`
	Untrusted bool           `json:"untrusted,omitempty"`
	Rows      int64          `json:"rows"`
	Updated   string         `json:"updated,omitempty"`
	// Error is why the table's latest definition is not applied (it keeps the one before).
	Error string `json:"error,omitempty"`
}

// tableRef resolves "<agent>.<name>" (or "<name>", the caller's own when it is an agent) to the
// applied table and the caller's level; a table the caller cannot see is reported as unknown.
func (t *Tables) tableRef(c tableCaller, ref string) (appliedTable, manifest.Level, error) {
	ref = strings.TrimSpace(ref)
	owner, name, ok := strings.Cut(ref, ".")
	if !ok {
		owner, name = c.agent, ref
	}
	unknown := toolErr("no table %q you can reach (table_list shows yours and the ones shared with you)", ref)
	if owner == "" || !manifest.TableName.MatchString(name) {
		return appliedTable{}, "", unknown
	}
	var a appliedTable
	rows, err := t.db.Query(`SELECT `+appliedCols+` FROM stormo_tables WHERE owner = ? AND name = ? AND retired = 0`, owner, name)
	if err != nil {
		return a, "", err
	}
	list, err := scanApplied(rows)
	if err != nil {
		return a, "", err
	}
	if len(list) == 0 {
		return a, "", unknown
	}
	a = list[0]
	lvl := t.level(c, a)
	if lvl == manifest.LevelNone {
		return a, "", unknown
	}
	return a, lvl, nil
}

// tableCaller is who calls: an agent (by its key) or a person (a token).
type tableCaller struct {
	agent  string
	person string // the token's name
	// rowMarks: the agent's runtime marks a run that reads a marked row (its call's _meta)
	rowMarks bool
	// untrusted is why the calling run holds untrusted input ("" when it does not)
	untrusted string
}

func (c tableCaller) by() string {
	if c.agent != "" {
		return c.agent
	}
	return "person:" + c.person
}

// level is how far the caller reaches an applied table.
func (t *Tables) level(c tableCaller, a appliedTable) manifest.Level {
	switch {
	case c.agent == "":
		return a.Def.Access.People
	case c.agent == a.Owner:
		return manifest.LevelWrite
	}
	cu, ou := t.unitOf(c.agent), t.unitOf(a.Owner)
	if cu != "" && cu == ou {
		return a.Def.Access.Unit
	}
	if cu == "" {
		return manifest.LevelNone // an agent the instance does not know reaches nothing
	}
	return a.Def.Access.Group
}

func (t *Tables) unitOf(agent string) string {
	if o := t.agents[agent]; o != nil {
		return o.unit
	}
	return ""
}

// List is every table the caller reaches, by owner and name.
func (t *Tables) List(c tableCaller) ([]TableInfo, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh(false)
	all, err := t.applied("")
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := []TableInfo{}
	for _, k := range keys {
		a := all[k]
		if a.Retired != 0 {
			continue
		}
		lvl := t.level(c, a)
		if lvl == manifest.LevelNone {
			continue
		}
		info := TableInfo{Table: a.Owner + "." + a.Name, Owner: a.Owner, Name: a.Name, Description: a.Def.Description, Columns: a.Def.Columns,
			Key: a.Def.Key, Indexes: a.Def.Indexes, Access: a.Def.Access, Level: lvl, Untrusted: a.Def.Untrusted, Error: a.Error}
		var last sql.NullInt64
		if err := t.db.QueryRow(`SELECT COUNT(*), MAX(_at) FROM `+quote(physical(a.Owner, a.Name))).Scan(&info.Rows, &last); err != nil {
			return nil, err
		}
		if last.Valid {
			info.Updated = msTime(last.Int64)
		}
		out = append(out, info)
	}
	return out, nil
}

// Drop removes a retired table and its rows for good (the owner's `stormo tables drop`).
func (t *Tables) Drop(ref string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	owner, name, ok := strings.Cut(ref, ".")
	if !ok {
		return toolErr("name the table as <agent>.<name>")
	}
	var retired int64
	if err := t.db.QueryRow(`SELECT retired FROM stormo_tables WHERE owner = ? AND name = ?`, owner, name).Scan(&retired); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return toolErr("no table %s", ref)
		}
		return err
	}
	if retired == 0 {
		return toolErr("%s is still declared in agents/%s/agent.yaml: remove it there first (its rows stay hidden until it is dropped)", ref, owner)
	}
	if err := t.snapshot("pre-drop"); err != nil {
		return err
	}
	tx, err := t.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DROP TABLE IF EXISTS ` + quote(physical(owner, name))); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM stormo_tables WHERE owner = ? AND name = ?`, owner, name); err != nil {
		return err
	}
	return tx.Commit()
}

// Retired lists the tables gone from their definitions whose rows are kept.
func (t *Tables) Retired() ([]TableInfo, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	rows, err := t.db.Query(`SELECT ` + appliedCols + ` FROM stormo_tables WHERE retired != 0 ORDER BY owner, name`)
	if err != nil {
		return nil, err
	}
	list, err := scanApplied(rows)
	if err != nil {
		return nil, err
	}
	out := []TableInfo{}
	for _, a := range list {
		info := TableInfo{Table: a.Owner + "." + a.Name, Owner: a.Owner, Name: a.Name, Description: a.Def.Description, Columns: a.Def.Columns,
			Access: a.Def.Access, Updated: msTime(a.Retired)}
		_ = t.db.QueryRow(`SELECT COUNT(*) FROM ` + quote(physical(a.Owner, a.Name))).Scan(&info.Rows)
		out = append(out, info)
	}
	return out, nil
}

func msTime(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z") }
