package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/out"
)

// `stormo tables …`: the owner's view of the agents' shared tables, through the core's
// /api/tables (docs/tables.md); restore works on the file itself, with the core stopped.

// TablesFlags are the command's options.
type TablesFlags struct {
	Where, Order, Columns, By, IDs, Note, Only string
	Limit, Offset                              int
	All                                        bool
	Stdin                                      io.Reader
}

// TablesCommand runs `stormo tables <sub>`.
func TablesCommand(inst *instance.Instance, sub string, args []string, f TablesFlags, o *out.Writer) error {
	activePort = inst.CorePort()
	if o == nil {
		o = &out.Writer{W: os.Stdout}
	}
	table := func() (string, error) {
		if len(args) == 0 || !strings.Contains(args[0], ".") {
			return "", fmt.Errorf("usage: stormo tables %s <agent>.<table>", sub)
		}
		return args[0], nil
	}
	post := func(path string, body, v any) error {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		return ownerJSON(inst.Root, http.MethodPost, path, bytes.NewReader(b), v)
	}
	switch sub {
	case "", "list":
		var v struct {
			Tables    []TableInfo     `json:"tables"`
			Proposals []TableProposal `json:"proposals"`
		}
		q := "/api/tables"
		if f.All {
			q += "?all=1"
		}
		if err := ownerJSON(inst.Root, http.MethodGet, q, nil, &v); err != nil {
			return err
		}
		o.Result(v, func(w io.Writer) {
			if len(v.Tables) == 0 {
				fmt.Fprintln(w, "no tables shared with people (agents declare them under tables: in agent.yaml)")
			}
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			if len(v.Tables) > 0 {
				fmt.Fprintln(tw, "TABLE\tYOU\tROWS\tUPDATED\tACCESS (unit/group/people)\tNOTE")
			}
			for _, t := range v.Tables {
				note := t.Description
				if t.Error != "" {
					note = "not migrated: " + t.Error
				}
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s/%s/%s\t%s\n", t.Table, t.Level, t.Rows, t.Updated, t.Access.Unit, t.Access.Group, t.Access.People, clip(note, 80))
			}
			tw.Flush()
			for _, p := range v.Proposals {
				widens := ""
				if p.Widens {
					widens = " (widens access)"
				}
				fmt.Fprintf(w, "proposal %d by %s, %s.%s, %s%s: %s — %s\n", p.ID, p.Owner, p.Owner, p.Table, p.Status, widens, strings.Join(p.Changes, "; "), p.Reason)
			}
		})
		return nil
	case "proposals":
		var v struct {
			Proposals []TableProposal `json:"proposals"`
		}
		q := "/api/tables"
		if f.All {
			q += "?all=1"
		}
		if err := ownerJSON(inst.Root, http.MethodGet, q, nil, &v); err != nil {
			return err
		}
		o.Result(map[string]any{"proposals": v.Proposals}, func(w io.Writer) {
			if len(v.Proposals) == 0 {
				fmt.Fprintln(w, "no open table proposals")
			}
			for _, p := range v.Proposals {
				fmt.Fprintf(w, "%d  %s.%s  %s  %s\n    why: %s\n", p.ID, p.Owner, p.Table, p.Status, p.Created, p.Reason)
				for _, c := range p.Changes {
					fmt.Fprintf(w, "    - %s\n", c)
				}
			}
		})
		return nil
	case "accept", "reject":
		if len(args) == 0 {
			return fmt.Errorf("usage: stormo tables %s <proposal id> [--note …]", sub)
		}
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			return fmt.Errorf("%q is not a proposal id", args[0])
		}
		var p TableProposal
		if err := post(fmt.Sprintf("/api/tables/proposals/%d", id), map[string]string{"decision": sub, "note": f.Note}, &p); err != nil {
			return err
		}
		o.Result(p, func(w io.Writer) { fmt.Fprintf(w, "proposal %d (%s.%s): %s\n", p.ID, p.Owner, p.Table, p.Status) })
		return nil
	case "rows":
		ref, err := table()
		if err != nil {
			return err
		}
		q := url.Values{"table": {ref}}
		for k, v := range map[string]string{"where": f.Where, "order": f.Order, "columns": f.Columns} {
			if v != "" {
				q.Set(k, v)
			}
		}
		if f.Limit > 0 {
			q.Set("limit", strconv.Itoa(f.Limit))
		}
		if f.Offset > 0 {
			q.Set("offset", strconv.Itoa(f.Offset))
		}
		var v RowsAnswer
		if err := ownerJSON(inst.Root, http.MethodGet, "/api/tables/rows?"+q.Encode(), nil, &v); err != nil {
			return err
		}
		o.Result(v, func(w io.Writer) {
			for _, r := range v.Rows {
				b, _ := json.Marshal(r)
				fmt.Fprintln(w, string(b))
			}
			if v.More {
				fmt.Fprintf(w, "(more: --offset %d)\n", v.NextOffset)
			}
		})
		return nil
	case "count":
		ref, err := table()
		if err != nil {
			return err
		}
		q := url.Values{"table": {ref}}
		if f.Where != "" {
			q.Set("where", f.Where)
		}
		if f.By != "" {
			q.Set("by", f.By)
		}
		var v CountAnswer
		if err := ownerJSON(inst.Root, http.MethodGet, "/api/tables/count?"+q.Encode(), nil, &v); err != nil {
			return err
		}
		o.Result(v, func(w io.Writer) {
			fmt.Fprintf(w, "%d rows\n", v.Count)
			for _, g := range v.Groups {
				b, _ := json.Marshal(g)
				fmt.Fprintln(w, "  "+string(b))
			}
		})
		return nil
	case "put":
		ref, err := table()
		if err != nil {
			return err
		}
		in := f.Stdin
		if in == nil {
			in = os.Stdin
		}
		body, err := io.ReadAll(io.LimitReader(in, 1<<20))
		if err != nil {
			return err
		}
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(body, &rows); err != nil {
			return errors.New("put reads a JSON array of rows on stdin, e.g. [{\"email\": \"a@example.com\"}]")
		}
		var v PutAnswer
		if err := post("/api/tables/rows", PutRequest{Table: ref, Rows: rows}, &v); err != nil {
			return err
		}
		o.Result(v, func(w io.Writer) { fmt.Fprintf(w, "%s: %d added, %d updated\n", v.Table, v.Inserted, v.Updated) })
		return nil
	case "delete":
		ref, err := table()
		if err != nil {
			return err
		}
		req := DeleteRequest{Table: ref}
		if f.IDs != "" {
			for _, s := range splitList(f.IDs) {
				id, err := strconv.ParseInt(s, 10, 64)
				if err != nil {
					return fmt.Errorf("--ids: %q is not a row id", s)
				}
				req.IDs = append(req.IDs, id)
			}
		}
		if f.Where != "" {
			if err := json.Unmarshal([]byte(f.Where), &req.Where); err != nil {
				return errors.New("--where is a JSON object")
			}
		}
		var v struct {
			Deleted int64 `json:"deleted"`
		}
		if err := post("/api/tables/delete", req, &v); err != nil {
			return err
		}
		o.Result(v, func(w io.Writer) { fmt.Fprintf(w, "%s: %d rows deleted\n", ref, v.Deleted) })
		return nil
	case "retired":
		var v struct {
			Tables []TableInfo `json:"tables"`
		}
		if err := ownerJSON(inst.Root, http.MethodGet, "/api/tables/retired", nil, &v); err != nil {
			return err
		}
		o.Result(v, func(w io.Writer) {
			if len(v.Tables) == 0 {
				fmt.Fprintln(w, "no retired tables")
			}
			for _, t := range v.Tables {
				fmt.Fprintf(w, "%s  %d rows, retired %s (stormo tables drop %s removes them)\n", t.Table, t.Rows, t.Updated, t.Table)
			}
		})
		return nil
	case "drop":
		ref, err := table()
		if err != nil {
			return err
		}
		var v map[string]string
		if err := post("/api/tables/drop", map[string]string{"table": ref}, &v); err != nil {
			return err
		}
		o.Result(v, func(w io.Writer) { fmt.Fprintf(w, "dropped %s (a pre-drop snapshot was taken)\n", ref) })
		return nil
	case "backups":
		var v struct {
			Dir     string        `json:"dir"`
			Backups []TableBackup `json:"backups"`
		}
		if health() != nil {
			if err := ownerJSON(inst.Root, http.MethodGet, "/api/tables/backups", nil, &v); err != nil {
				return err
			}
		} else {
			v.Dir = tablesBackupsDir(inst.Root)
			list, err := ListTableBackups(v.Dir)
			if err != nil {
				return err
			}
			v.Backups = list
		}
		o.Result(v, func(w io.Writer) {
			fmt.Fprintln(w, v.Dir)
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			for _, b := range v.Backups {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d KiB\n", b.File, b.At, b.Kind, b.Bytes>>10)
			}
			tw.Flush()
		})
		return nil
	case "backup":
		var v TableBackup
		if err := post("/api/tables/backups", nil, &v); err != nil {
			return err
		}
		o.Result(v, func(w io.Writer) { fmt.Fprintln(w, "snapshot:", v.Path) })
		return nil
	case "restore":
		if len(args) == 0 {
			return errors.New("usage: stormo tables restore <snapshot file> [--only <agent>.<table>,<agent>] (with the core stopped)")
		}
		if health() != nil {
			return errors.New("the core is running and holds tables.db: `stormo core down`, restore, then `stormo core up`")
		}
		keep, err := RestoreTables(TablesPath(inst.Root), tablesBackupsDir(inst.Root), args[0], splitList(f.Only), time.Now())
		if err != nil {
			return err
		}
		res := map[string]any{"restored": args[0], "only": splitList(f.Only), "kept": keep}
		o.Result(res, func(w io.Writer) {
			what := "tables.db"
			if f.Only != "" {
				what = f.Only
			}
			fmt.Fprintf(w, "restored %s from %s; the file before it is kept as %s\n", what, args[0], keep)
		})
		return nil
	}
	return fmt.Errorf("usage: stormo tables [list|proposals|accept|reject|rows|count|put|delete|retired|drop|backups|backup|restore]")
}

func tablesBackupsDir(root string) string { return filepath.Join(CoreDir(root), "backups", "tables") }
