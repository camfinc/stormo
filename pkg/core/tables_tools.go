package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/camfinc/stormo/pkg/config"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/manifest"
	"go.yaml.in/yaml/v3"
)

// The tables' tools for agents (docs/tables.md) and the people's routes (/api/tables).

func tableCallerOf(c ToolCall) tableCaller {
	return tableCaller{agent: c.Agent, rowMarks: c.Meta.RowMarks == "1", untrusted: c.Meta.Untrusted}
}

// TableTools are the agents' table tools.
func TableTools(tb *Tables) []MCPTool {
	ref := str("the table: <agent>.<name>, or just <name> for one of yours")
	where := map[string]any{"type": "object", "description": `rows to match: {"column": value} (equal; null: no value) or {"column": {"gt"|"gte"|"lt"|"lte"|"eq"|"ne": v, "in": [..], "contains": "text", "like": "pat%", "null": true}}; conditions are ANDed; _id, _at, _created and _by work too`}
	list := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	}
	return []MCPTool{
		{
			Name: "table_list",
			Description: "The tables you can reach: yours and the ones other agents share with you, each with its columns, key, " +
				"how far you reach it (read or write), its rows, and your open table proposals. Your own private data belongs in " +
				"your state directory instead; a table here is for what others read or write too.",
			InputSchema: schema(nil, map[string]any{}),
			Run: func(c ToolCall) (any, error) {
				if err := decodeArgs(c, &struct{}{}); err != nil {
					return nil, err
				}
				ts, err := tb.List(tableCallerOf(c))
				if err != nil {
					return nil, err
				}
				ps, err := tb.Proposals(c.Agent, false, 10)
				if err != nil {
					return nil, err
				}
				return map[string]any{"tables": ts, "proposals": ps}, nil
			},
		},
		{
			Name: "table_rows",
			Description: "Read rows of a table: filter (where), sort (order: [\"col\", \"-col\"] for descending), pick columns, page " +
				"(limit up to 500, offset). Every row has _id, _created, _at (last write) and _by (who wrote it); a row written " +
				"from untrusted input says so in _untrusted, and reading it marks your run.",
			InputSchema: schema([]string{"table"}, map[string]any{"table": ref, "where": where, "order": list("columns to sort by, -col for descending"),
				"columns": list("the columns to return (default: all)"), "limit": integer("rows per page, default 50, at most 500"), "offset": integer("rows to skip")}),
			Run: func(c ToolCall) (any, error) {
				var q RowsQuery
				if err := decodeArgs(c, &q); err != nil {
					return nil, err
				}
				return tb.Rows(tableCallerOf(c), q)
			},
		},
		{
			Name:        "table_count",
			Description: "Count a table's rows (with a where filter), or count them by the values of up to 4 columns (by), largest groups first.",
			InputSchema: schema([]string{"table"}, map[string]any{"table": ref, "where": where, "by": list("columns to group by")}),
			Run: func(c ToolCall) (any, error) {
				var q CountQuery
				if err := decodeArgs(c, &q); err != nil {
					return nil, err
				}
				return tb.Count(tableCallerOf(c), q)
			},
		},
		{
			Name: "table_put",
			Description: "Add or update rows (up to 200) in a table you can write. A row with the table's key updates the row " +
				"that has it (only the columns you name change) or adds it; a row with _id updates that row; otherwise it is " +
				"added. Values follow the column types: text, integer, number, bool, time (RFC 3339 or a date), json (any value).",
			InputSchema: schema([]string{"table", "rows"}, map[string]any{"table": ref,
				"rows": map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "rows as {column: value}"}}),
			Run: func(c ToolCall) (any, error) {
				var req PutRequest
				if err := decodeArgs(c, &req); err != nil {
					return nil, err
				}
				return tb.Put(tableCallerOf(c), req)
			},
		},
		{
			Name:        "table_delete",
			Description: "Delete rows of a table you can write, by ids or by a where filter (one of them).",
			InputSchema: schema([]string{"table"}, map[string]any{"table": ref, "where": where,
				"ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "row _ids"}}),
			Run: func(c ToolCall) (any, error) {
				var req DeleteRequest
				if err := decodeArgs(c, &req); err != nil {
					return nil, err
				}
				n, err := tb.Delete(tableCallerOf(c), req)
				if err != nil {
					return nil, err
				}
				return map[string]any{"table": req.Table, "deleted": n}, nil
			},
		},
		{
			Name: "table_define",
			Description: "Propose a table of yours, a change to one, or its removal (remove: true). A person decides; once " +
				"accepted it is written into your agent.yaml and the core creates or migrates the table (new columns, " +
				"renames with was:, type changes that fit; a dropped column's values stay hidden). The definition: " +
				`{"description": "...", "columns": {"name": "text|integer|number|bool|time|json" or {"type": .., "required": true, "description": .., "was": "old_name"}}, ` +
				`"key": ["col"], "indexes": [["col"]], "access": {"unit": "none|read|write", "group": "none|read|write", "people": "none|read|write"}, "untrusted": false, "was": "old_table_name"}. ` +
				"unit is the agents of your unit, group every agent, people the persons in the owner's app; untrusted: true when the rows hold input from outside the swarm.",
			InputSchema: schema([]string{"table", "reason"}, map[string]any{"table": str("the table's name (lowercase words joined by _)"),
				"definition": map[string]any{"type": "object", "description": "the whole definition, as described"},
				"remove":     boolean("propose removing the table (its rows stay hidden until the owner drops them)"),
				"reason":     str("why, in a sentence, for the person who decides")}),
			Run: func(c ToolCall) (any, error) {
				var req struct {
					Table      string          `json:"table"`
					Definition json.RawMessage `json:"definition"`
					Remove     bool            `json:"remove"`
					Reason     string          `json:"reason"`
				}
				if err := decodeArgs(c, &req); err != nil {
					return nil, err
				}
				return tb.Propose(c.Agent, req.Table, req.Definition, req.Remove, req.Reason, c.Meta.Untrusted)
			},
		},
	}
}

// TableProposal is an agent's proposed table definition.
type TableProposal struct {
	ID      int64           `json:"id"`
	Owner   string          `json:"owner"`
	Table   string          `json:"table"`
	Def     *manifest.Table `json:"definition,omitempty"`
	Remove  bool            `json:"remove,omitempty"`
	Reason  string          `json:"reason"`
	Changes []string        `json:"changes"`
	// Widens: it lets more agents or people reach the table than now.
	Widens    bool   `json:"widens,omitempty"`
	Untrusted string `json:"untrusted,omitempty"`
	Created   string `json:"created"`
	Status    string `json:"status"` // open, accepted, rejected, superseded, failed
	Decided   string `json:"decided,omitempty"`
	DecidedBy string `json:"decided_by,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Propose records an agent's proposal for one of its tables; an open one for the same table is
// superseded.
func (t *Tables) Propose(owner, name string, def json.RawMessage, remove bool, reason, untrusted string) (*TableProposal, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh(false)
	o := t.agents[owner]
	if o == nil || o.unit == "" {
		return nil, toolErr("the core does not know agent %s", owner)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, toolErr("reason: say why, for the person who decides")
	}
	where := fmt.Sprintf("agents/%s/agent.yaml (proposed)", owner)
	cur := slices.IndexFunc(o.tables, func(x manifest.Table) bool { return x.Name == name })
	var d *manifest.Table
	stored := ""
	if remove {
		if cur < 0 {
			return nil, toolErr("you have no table %s to remove", name)
		}
		if len(def) > 0 && string(def) != "null" {
			return nil, toolErr("remove takes no definition")
		}
	} else {
		if len(def) == 0 || string(def) == "null" {
			return nil, toolErr("definition: the table's whole definition (or remove: true)")
		}
		parsed, err := manifest.ParseTable(name, def, where)
		if err != nil {
			return nil, toolErr("%v", err)
		}
		next := []manifest.Table{}
		for _, x := range o.tables {
			if x.Name != name {
				next = append(next, x)
			}
		}
		next = append(next, parsed)
		if len(next) > manifest.MaxTables {
			return nil, toolErr("at most %d tables per agent", manifest.MaxTables)
		}
		if parsed.Was != "" && slices.ContainsFunc(next, func(x manifest.Table) bool { return x.Name == parsed.Was }) {
			return nil, toolErr("was: %s is still one of your tables", parsed.Was)
		}
		if cur >= 0 && o.tables[cur].Hash() == parsed.Hash() {
			return nil, toolErr("%s already has exactly that definition", name)
		}
		d = &parsed
		b, _ := json.Marshal(parsed)
		stored = string(b)
	}
	var old *manifest.Table
	if cur >= 0 {
		old = &o.tables[cur]
	}
	tx, err := t.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE stormo_table_proposals SET status = 'superseded', decided = ? WHERE owner = ? AND name = ? AND status = 'open'`,
		t.now().UnixMilli(), owner, name); err != nil {
		return nil, err
	}
	res, err := tx.Exec(`INSERT INTO stormo_table_proposals(owner, name, def, remove, reason, untrusted, created) VALUES(?,?,?,?,?,?,?)`,
		owner, name, stored, remove, clip(reason, 500), clip(untrusted, 300), t.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	changes, widens := describeChange(old, d, remove)
	return &TableProposal{ID: id, Owner: owner, Table: name, Def: d, Remove: remove, Reason: reason, Changes: changes, Widens: widens,
		Untrusted: untrusted, Created: msTime(t.now().UnixMilli()), Status: "open"}, nil
}

// describeChange says what a proposal changes, and whether it lets more agents or people in.
func describeChange(old, d *manifest.Table, remove bool) ([]string, bool) {
	if remove {
		return []string{"removes the table (its rows stay hidden until the owner drops them)"}, false
	}
	acc := func(a manifest.TableAccess) string {
		return fmt.Sprintf("unit %s, group %s, people %s", a.Unit, a.Group, a.People)
	}
	if old == nil {
		out := []string{"a new table: " + acc(d.Access)}
		if d.Was != "" {
			out = []string{fmt.Sprintf("renames %s to %s: %s", d.Was, d.Name, acc(d.Access))}
		}
		widens := d.Access.Unit != manifest.LevelNone || d.Access.Group != manifest.LevelNone || d.Access.People != manifest.LevelNone
		return out, widens
	}
	out := []string{}
	for _, c := range d.Columns {
		oc, ok := old.Column(c.Name)
		switch {
		case !ok && c.Was != "":
			out = append(out, fmt.Sprintf("renames column %s to %s", c.Was, c.Name))
		case !ok:
			out = append(out, fmt.Sprintf("adds column %s (%s)", c.Name, c.Type))
		case oc.Type != c.Type:
			out = append(out, fmt.Sprintf("column %s: %s becomes %s (refused if a value does not fit)", c.Name, oc.Type, c.Type))
		case oc.Required != c.Required:
			out = append(out, fmt.Sprintf("column %s: required %v", c.Name, c.Required))
		}
	}
	for _, c := range old.Columns {
		if _, ok := d.Column(c.Name); !ok && !slices.ContainsFunc(d.Columns, func(x manifest.Column) bool { return x.Was == c.Name }) {
			out = append(out, fmt.Sprintf("drops column %s (its values stay hidden)", c.Name))
		}
	}
	if !slices.Equal(old.Key, d.Key) {
		out = append(out, fmt.Sprintf("key: [%s] becomes [%s]", strings.Join(old.Key, ", "), strings.Join(d.Key, ", ")))
	}
	if fmt.Sprint(old.Indexes) != fmt.Sprint(d.Indexes) {
		out = append(out, "changes the indexes")
	}
	if old.Description != d.Description {
		out = append(out, "changes the description")
	}
	if old.Untrusted != d.Untrusted {
		out = append(out, fmt.Sprintf("untrusted: %v", d.Untrusted))
	}
	widens := d.Access.Unit.Rank() > old.Access.Unit.Rank() || d.Access.Group.Rank() > old.Access.Group.Rank() ||
		d.Access.People.Rank() > old.Access.People.Rank()
	if old.Access != d.Access {
		out = append(out, "access: "+acc(old.Access)+" becomes "+acc(d.Access))
	}
	if len(out) == 0 {
		out = append(out, "no change")
	}
	return out, widens
}

// Proposals lists proposals (owner "" for every agent's), newest first; open: only the open ones.
func (t *Tables) Proposals(owner string, open bool, limit int) ([]TableProposal, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.proposals(owner, open, limit)
}

func (t *Tables) proposals(owner string, open bool, limit int) ([]TableProposal, error) {
	q, args := `SELECT id, owner, name, def, remove, reason, untrusted, created, status, decided, decided_by, note FROM stormo_table_proposals WHERE 1 = 1`, []any{}
	if owner != "" {
		q, args = q+` AND owner = ?`, append(args, owner)
	}
	if open {
		q += ` AND status = 'open'`
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := t.db.Query(q+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TableProposal{}
	for rows.Next() {
		var p TableProposal
		var def string
		var created, decided int64
		if err := rows.Scan(&p.ID, &p.Owner, &p.Table, &def, &p.Remove, &p.Reason, &p.Untrusted, &created, &p.Status, &decided, &p.DecidedBy, &p.Note); err != nil {
			return nil, err
		}
		if def != "" {
			var d manifest.Table
			if json.Unmarshal([]byte(def), &d) == nil {
				p.Def = &d
			}
		}
		p.Created = msTime(created)
		if decided != 0 {
			p.Decided = msTime(decided)
		}
		var old *manifest.Table
		if o := t.agents[p.Owner]; o != nil {
			if i := slices.IndexFunc(o.tables, func(x manifest.Table) bool { return x.Name == p.Table }); i >= 0 {
				old = &o.tables[i]
			}
		}
		if p.Status == "open" || p.Def != nil || p.Remove {
			p.Changes, p.Widens = describeChange(old, p.Def, p.Remove)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Decide accepts or rejects an open proposal (a person). Accepting writes the definition into the
// agent's agent.yaml and brings the table to it at once.
func (t *Tables) Decide(id int64, accept bool, by, note string) (*TableProposal, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ps, err := t.proposalByID(id)
	if err != nil {
		return nil, err
	}
	p := ps
	if p.Status != "open" {
		return nil, toolErr("proposal %d is %s, not open", id, p.Status)
	}
	status := "rejected"
	if accept {
		if t.apply == nil {
			return nil, errors.New("this core cannot write agent.yaml")
		}
		var d *manifest.Table
		if !p.Remove {
			d = p.Def
		}
		if err := t.apply(p.Owner, p.Table, d); err != nil {
			_, _ = t.db.Exec(`UPDATE stormo_table_proposals SET status = 'failed', decided = ?, decided_by = ?, note = ? WHERE id = ?`,
				t.now().UnixMilli(), by, clip("agent.yaml refused it: "+err.Error(), 500), id)
			return nil, toolErr("agent.yaml refused it: %v", err)
		}
		status = "accepted"
		delete(t.agents, p.Owner) // read it again now
		t.refresh(false)
	}
	if _, err := t.db.Exec(`UPDATE stormo_table_proposals SET status = ?, decided = ?, decided_by = ?, note = ? WHERE id = ?`,
		status, t.now().UnixMilli(), by, clip(strings.TrimSpace(note), 500), id); err != nil {
		return nil, err
	}
	out, err := t.proposalByID(id)
	if err != nil {
		return nil, err
	}
	if t.notify != nil {
		body := fmt.Sprintf("Your table proposal %d for %s was %s.", id, p.Table, status)
		if note != "" {
			body += " Note: " + clip(note, 500)
		}
		if accept {
			if a, ok := t.appliedOne(p.Owner, p.Table); ok && a.Error != "" {
				body += " The table keeps its earlier definition for now: " + a.Error
			} else if !p.Remove {
				body += " table_list shows it."
			}
		}
		t.notify(p.Owner, "Table proposal "+status+": "+p.Table, body)
	}
	return out, nil
}

func (t *Tables) proposalByID(id int64) (*TableProposal, error) {
	all, err := t.proposals("", false, 200)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i], nil
		}
	}
	var n int
	if err := t.db.QueryRow(`SELECT COUNT(*) FROM stormo_table_proposals WHERE id = ?`, id).Scan(&n); err == nil && n > 0 {
		return nil, toolErr("proposal %d is too old to decide here", id)
	}
	return nil, toolErr("no table proposal %d", id)
}

func (t *Tables) appliedOne(owner, name string) (appliedTable, bool) {
	rows, err := t.db.Query(`SELECT `+appliedCols+` FROM stormo_tables WHERE owner = ? AND name = ?`, owner, name)
	if err != nil {
		return appliedTable{}, false
	}
	list, err := scanApplied(rows)
	if err != nil || len(list) == 0 {
		return appliedTable{}, false
	}
	return list[0], true
}

// ApplyToAgentYAML writes a table's definition (nil: removes it) into agents/<owner>/agent.yaml by
// a merge patch, so the file's comments and order stay.
func ApplyToAgentYAML(inst *instance.Instance) func(owner, name string, d *manifest.Table) error {
	return func(owner, name string, d *manifest.Table) error {
		rel := "agents/" + owner + "/agent.yaml"
		f, err := config.Show(inst, rel)
		if err != nil {
			return err
		}
		val := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
		if d != nil {
			val = manifest.TableYAML(*d)
		}
		patch := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "tables"},
			{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: name}, val}},
		}}
		b, err := yaml.Marshal(patch)
		if err != nil {
			return err
		}
		_, err = config.Apply(inst, rel, b, f.Hash)
		return err
	}
}

// handleTables serves /api/tables (people: owner and personal tokens; GET reads, POST operates).
func (c *Core) handleTables(w http.ResponseWriter, r *http.Request, who Caller) {
	tb := c.Tables
	if tb == nil || !who.Owner {
		writeJSONBody(w, 401, errBody("unauthorized", "a person's token is required"))
		return
	}
	caller := tableCaller{person: who.Name}
	if caller.person == "" {
		caller.person = "owner"
	}
	get, post := r.Method == http.MethodGet, r.Method == http.MethodPost
	q := r.URL.Query()
	reply := func(v any, err error) {
		var te ToolError
		switch {
		case errors.As(err, &te):
			writeJSONBody(w, 400, errBody("bad_request", te.Error()))
		case err != nil:
			writeJSONBody(w, 500, errBody("core_internal", "the tables could not do that; see the core log"))
		default:
			writeJSONBody(w, 200, v)
		}
	}
	body := func(v any) bool {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(v); err != nil {
			writeJSONBody(w, 400, errBody("bad_request", "the body must be JSON as documented: "+err.Error()))
			return false
		}
		return true
	}
	switch path := r.URL.Path; {
	case get && path == "/api/tables":
		ts, err := tb.List(caller)
		if err != nil {
			reply(nil, err)
			return
		}
		ps, err := tb.Proposals("", q.Get("all") != "1", 50)
		reply(map[string]any{"tables": ts, "proposals": ps}, err)
	case get && path == "/api/tables/rows":
		rq := RowsQuery{Table: q.Get("table"), Order: splitList(q.Get("order")), Columns: splitList(q.Get("columns"))}
		rq.Limit, _ = strconv.Atoi(q.Get("limit"))
		rq.Offset, _ = strconv.Atoi(q.Get("offset"))
		if w := q.Get("where"); w != "" {
			if err := json.Unmarshal([]byte(w), &rq.Where); err != nil {
				reply(nil, toolErr("where: a JSON object"))
				return
			}
		}
		reply(tb.Rows(caller, rq))
	case get && path == "/api/tables/count":
		cq := CountQuery{Table: q.Get("table"), By: splitList(q.Get("by"))}
		if w := q.Get("where"); w != "" {
			if err := json.Unmarshal([]byte(w), &cq.Where); err != nil {
				reply(nil, toolErr("where: a JSON object"))
				return
			}
		}
		reply(tb.Count(caller, cq))
	case post && path == "/api/tables/rows":
		var req PutRequest
		if body(&req) {
			reply(tb.Put(caller, req))
		}
	case post && path == "/api/tables/delete":
		var req DeleteRequest
		if body(&req) {
			n, err := tb.Delete(caller, req)
			reply(map[string]any{"table": req.Table, "deleted": n}, err)
		}
	case strings.HasPrefix(path, "/api/tables/proposals/") && post:
		id, err := strconv.ParseInt(strings.TrimPrefix(path, "/api/tables/proposals/"), 10, 64)
		if err != nil {
			reply(nil, toolErr("no such proposal"))
			return
		}
		var req struct {
			Decision string `json:"decision"`
			Note     string `json:"note"`
		}
		if !body(&req) {
			return
		}
		if req.Decision != "accept" && req.Decision != "reject" {
			reply(nil, toolErr("decision: accept or reject"))
			return
		}
		p, err := tb.Decide(id, req.Decision == "accept", caller.person, req.Note)
		if err == nil {
			c.DB.Audit(caller.person, "tables.proposal."+req.Decision, fmt.Sprintf("%s.%s #%d", p.Owner, p.Table, id), req.Note)
		}
		reply(p, err)
	case get && path == "/api/tables/retired":
		ts, err := tb.Retired()
		reply(map[string]any{"tables": ts}, err)
	case get && path == "/api/tables/backups":
		list, err := ListTableBackups(tb.backups)
		reply(map[string]any{"dir": tb.backups, "backups": list}, err)
	case post && path == "/api/tables/backups":
		b, err := tb.Snapshot()
		reply(b, err)
	case post && path == "/api/tables/drop":
		var req struct {
			Table string `json:"table"`
		}
		if body(&req) {
			err := tb.Drop(req.Table)
			if err == nil {
				c.DB.Audit(caller.person, "tables.drop", req.Table, "")
			}
			reply(map[string]any{"dropped": req.Table}, err)
		}
	default:
		writeJSONBody(w, 404, errBody("not_found", "no such tables route (docs/api.md)"))
	}
}

func splitList(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
