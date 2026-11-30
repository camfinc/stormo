package core

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Snapshots of tables.db (docs/tables.md, "Backups"): a consistent copy (VACUUM INTO) every hour,
// before a change that rewrites rows (a type, a key, a rename, a drop) and on demand. Kept: the
// last KeepHourly hourly ones, the last of each day for KeepDays days, and the last
// KeepBeforeChange taken before a change. They stay on this machine, beside the core's
// files; copying them elsewhere is the instance's.

const (
	KeepHourly       = 48
	KeepDays         = 30
	KeepBeforeChange = 20
	snapLayout       = "20060102T150405Z"
)

// TableBackup is one snapshot.
type TableBackup struct {
	File  string `json:"file"`
	Path  string `json:"path"`
	At    string `json:"at"`
	Kind  string `json:"kind"` // hourly, manual, pre-migrate, pre-rename, pre-drop, pre-restore
	Bytes int64  `json:"bytes"`
}

// snapshot copies tables.db as it is now (callers hold t.mu or run before any reader).
func (t *Tables) snapshot(kind string) error {
	if err := os.MkdirAll(t.backups, 0o700); err != nil {
		return err
	}
	at := t.now().UTC()
	p := filepath.Join(t.backups, "tables-"+at.Format(snapLayout)+"-"+kind+".db")
	for i := 2; ; i++ {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			break
		}
		p = filepath.Join(t.backups, fmt.Sprintf("tables-%s-%s-%d.db", at.Format(snapLayout), kind, i))
	}
	if _, err := t.db.Exec(`VACUUM INTO ?`, p); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	_ = os.Chmod(p, 0o600)
	return t.pruneBackups()
}

// Snapshot takes a snapshot now (the owner's `stormo tables backup`).
func (t *Tables) Snapshot() (*TableBackup, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.snapshot("manual"); err != nil {
		return nil, err
	}
	list, err := ListTableBackups(t.backups)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// Tick takes the hourly snapshot when one is due (the core calls it every few minutes).
func (t *Tables) Tick() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh(false)
	now := t.now()
	if !t.lastSnap.IsZero() && now.Sub(t.lastSnap) < time.Hour {
		return
	}
	if t.lastSnap.IsZero() {
		// after a restart: the newest hourly one on disk says when the last was taken
		if list, err := ListTableBackups(t.backups); err == nil {
			for _, b := range list {
				if b.Kind == "hourly" {
					if at, err := time.Parse(time.RFC3339, b.At); err == nil && now.Sub(at) < time.Hour {
						t.lastSnap = at
						return
					}
					break
				}
			}
		}
	}
	if err := t.snapshot("hourly"); err != nil {
		fmt.Fprintf(os.Stderr, "tables: %v\n", err)
		return
	}
	t.lastSnap = now
}

// ListTableBackups lists the snapshots in dir, newest first.
func ListTableBackups(dir string) ([]TableBackup, error) {
	es, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []TableBackup{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []TableBackup{}
	for _, e := range es {
		n := e.Name()
		if e.IsDir() || !strings.HasPrefix(n, "tables-") || !strings.HasSuffix(n, ".db") {
			continue
		}
		rest := strings.TrimSuffix(strings.TrimPrefix(n, "tables-"), ".db")
		stamp, kind, _ := strings.Cut(rest, "-")
		at, err := time.Parse(snapLayout, stamp)
		if err != nil {
			continue
		}
		if i := strings.LastIndexByte(kind, '-'); i > 0 && strings.Trim(kind[i+1:], "0123456789") == "" {
			kind = kind[:i]
		}
		var size int64
		if info, err := e.Info(); err == nil {
			size = info.Size()
		}
		out = append(out, TableBackup{File: n, Path: filepath.Join(dir, n), At: at.Format(time.RFC3339), Kind: kind, Bytes: size})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File > out[j].File })
	return out, nil
}

// pruneBackups keeps what the retention says and removes the rest.
func (t *Tables) pruneBackups() error {
	list, err := ListTableBackups(t.backups)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	hourly, changes := 0, 0
	days := map[string]bool{}
	cutoff := t.now().UTC().AddDate(0, 0, -KeepDays)
	for _, b := range list { // newest first
		at, _ := time.Parse(time.RFC3339, b.At)
		switch {
		case strings.HasPrefix(b.Kind, "pre-"):
			if changes < KeepBeforeChange {
				keep[b.File] = true
				changes++
			}
			continue
		case b.Kind == "manual":
			keep[b.File] = true // the owner asked for it; the owner removes it
			continue
		}
		if hourly < KeepHourly {
			keep[b.File] = true
			hourly++
		}
		day := at.Format("2006-01-02")
		if !days[day] && at.After(cutoff) {
			keep[b.File] = true
			days[day] = true
		}
	}
	for _, b := range list {
		if !keep[b.File] {
			_ = os.Remove(b.Path)
		}
	}
	return nil
}

// RestoreTables puts a snapshot back as tables.db. The core must be stopped (it holds the file);
// the current file is kept first as a pre-restore snapshot. With only set, only those tables
// (<agent>.<name>, or <agent> for all of one agent's) get the snapshot's rows back; the rest of
// tables.db stays as it is.
func RestoreTables(dbPath, backupsDir, from string, only []string, now time.Time) (string, error) {
	if _, err := os.Stat(from); err != nil {
		if p := filepath.Join(backupsDir, from); fileExists(p) {
			from = p
		} else {
			return "", fmt.Errorf("no snapshot %s (stormo tables backups lists them)", from)
		}
	}
	src, err := sql.Open("sqlite", "file:"+from+"?mode=ro")
	if err != nil {
		return "", err
	}
	var ok string
	err = src.QueryRow(`PRAGMA quick_check`).Scan(&ok)
	src.Close()
	if err != nil || ok != "ok" {
		return "", fmt.Errorf("%s is not a sound SQLite file (%v %s)", from, err, ok)
	}
	if err := os.MkdirAll(backupsDir, 0o700); err != nil {
		return "", err
	}
	keep := filepath.Join(backupsDir, "tables-"+now.UTC().Format(snapLayout)+"-pre-restore.db")
	if fileExists(dbPath) {
		cur, err := sql.Open("sqlite", "file:"+dbPath)
		if err != nil {
			return "", err
		}
		_, err = cur.Exec(`VACUUM INTO ?`, keep)
		cur.Close()
		if err != nil {
			return "", fmt.Errorf("keeping the current tables.db first: %w", err)
		}
	}
	if len(only) == 0 {
		for _, suffix := range []string{"-wal", "-shm"} {
			if err := os.Remove(dbPath + suffix); err != nil && !os.IsNotExist(err) {
				return "", err
			}
		}
		if err := copyFile(from, dbPath+".restoring"); err != nil {
			return "", err
		}
		if err := os.Rename(dbPath+".restoring", dbPath); err != nil {
			return "", err
		}
		return keep, nil
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return "", err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`ATTACH DATABASE ? AS snap`, "file:"+from+"?mode=ro"); err != nil {
		return "", err
	}
	tx, err := db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT owner, name FROM snap.stormo_tables`)
	if err != nil {
		return "", err
	}
	var targets [][2]string
	for rows.Next() {
		var o, n string
		if err := rows.Scan(&o, &n); err != nil {
			rows.Close()
			return "", err
		}
		for _, w := range only {
			if w == o || w == o+"."+n {
				targets = append(targets, [2]string{o, n})
			}
		}
	}
	rows.Close()
	if len(targets) == 0 {
		return "", fmt.Errorf("the snapshot has none of %s", strings.Join(only, ", "))
	}
	for _, tg := range targets {
		name := quote(physical(tg[0], tg[1]))
		cur, err := physicalColumns(tx, physical(tg[0], tg[1]))
		if err != nil {
			return "", err
		}
		if len(cur) == 0 {
			return "", fmt.Errorf("%s.%s is not in tables.db now: restore the whole file instead", tg[0], tg[1])
		}
		old, err := tx.Query(`SELECT name FROM pragma_table_info(?, 'snap')`, physical(tg[0], tg[1]))
		if err != nil {
			return "", err
		}
		had := map[string]bool{}
		for old.Next() {
			var n string
			if err := old.Scan(&n); err != nil {
				old.Close()
				return "", err
			}
			had[n] = true
		}
		old.Close()
		cols := []string{}
		for _, c := range append(append([]string{}, systemColumns...), cur...) {
			if had[c] {
				cols = append(cols, quote(c))
			}
		}
		if _, err := tx.Exec(`DELETE FROM main.` + name); err != nil {
			return "", err
		}
		list := strings.Join(cols, ", ")
		if _, err := tx.Exec(`INSERT INTO main.` + name + `(` + list + `) SELECT ` + list + ` FROM snap.` + name); err != nil {
			return "", fmt.Errorf("%s.%s: %w", tg[0], tg[1], err)
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return keep, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
