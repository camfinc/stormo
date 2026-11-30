package core

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/camfinc/stormo/pkg/manifest"
)

// Values: what a caller sends (JSON) becomes what tables.db keeps, checked against the column's
// type, and back. text is a string, integer and number numbers, bool true or false (kept 0 or 1),
// time an RFC 3339 time or a date (kept as Unix milliseconds; an integer is taken as
// milliseconds), json any JSON value (kept as its text).

// encodeValue is v (decoded JSON, a json.Number for numbers) as the column type keeps it.
func encodeValue(typ string, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		var x any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&x); err != nil {
			return nil, fmt.Errorf("not JSON")
		}
		if typ == "json" {
			return compactJSON(raw)
		}
		return encodeValue(typ, x)
	}
	switch typ {
	case "text":
		var s string
		switch x := v.(type) {
		case string:
			s = x
		case []byte:
			s = string(x)
		case json.Number:
			s = x.String()
		case int64:
			s = strconv.FormatInt(x, 10)
		case float64:
			s = strconv.FormatFloat(x, 'f', -1, 64)
		case bool:
			s = strconv.FormatBool(x)
		default:
			return nil, fmt.Errorf("a text value is a string")
		}
		if len(s) > MaxValueBytes {
			return nil, fmt.Errorf("text longer than %d KiB", MaxValueBytes>>10)
		}
		if !utf8.ValidString(s) {
			return nil, fmt.Errorf("text is not UTF-8")
		}
		return s, nil
	case "integer":
		switch x := v.(type) {
		case json.Number:
			if i, err := x.Int64(); err == nil {
				return i, nil
			}
			if f, err := x.Float64(); err == nil && f == math.Trunc(f) && math.Abs(f) < 1<<53 {
				return int64(f), nil
			}
		case int64:
			return x, nil
		case float64:
			if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
				return int64(x), nil
			}
		case string:
			if i, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
				return i, nil
			}
		case []byte:
			return encodeValue(typ, string(x))
		}
		return nil, fmt.Errorf("not an integer")
	case "number":
		switch x := v.(type) {
		case json.Number:
			if f, err := x.Float64(); err == nil {
				return f, nil
			}
		case int64:
			return float64(x), nil
		case float64:
			return x, nil
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
				return f, nil
			}
		case []byte:
			return encodeValue(typ, string(x))
		}
		return nil, fmt.Errorf("not a number")
	case "bool":
		switch x := v.(type) {
		case bool:
			if x {
				return int64(1), nil
			}
			return int64(0), nil
		case json.Number:
			if x.String() == "0" || x.String() == "1" {
				i, _ := x.Int64()
				return i, nil
			}
		case int64:
			if x == 0 || x == 1 {
				return x, nil
			}
		case string:
			switch strings.ToLower(strings.TrimSpace(x)) {
			case "true", "1":
				return int64(1), nil
			case "false", "0":
				return int64(0), nil
			}
		case []byte:
			return encodeValue(typ, string(x))
		}
		return nil, fmt.Errorf("not true or false")
	case "time":
		switch x := v.(type) {
		case json.Number:
			if i, err := x.Int64(); err == nil {
				return i, nil
			}
		case int64:
			return x, nil
		case float64:
			if x == math.Trunc(x) {
				return int64(x), nil
			}
		case string:
			s := strings.TrimSpace(x)
			for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
				if tm, err := time.Parse(layout, s); err == nil {
					return tm.UnixMilli(), nil
				}
			}
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i, nil
			}
		case []byte:
			return encodeValue(typ, string(x))
		}
		return nil, fmt.Errorf("not a time (RFC 3339, e.g. 2026-01-31T09:30:00Z, or a date)")
	case "json":
		switch x := v.(type) {
		case []byte:
			if json.Valid(x) {
				return compactJSON(x)
			}
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("not JSON")
		}
		if len(b) > MaxValueBytes {
			return nil, fmt.Errorf("JSON longer than %d KiB", MaxValueBytes>>10)
		}
		return string(b), nil
	}
	return nil, fmt.Errorf("unknown type %s", typ)
}

func compactJSON(b []byte) (any, error) {
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		return nil, fmt.Errorf("not JSON")
	}
	if out.Len() > MaxValueBytes {
		return nil, fmt.Errorf("JSON longer than %d KiB", MaxValueBytes>>10)
	}
	return out.String(), nil
}

// decodeValue is a kept value as a caller reads it.
func decodeValue(typ string, v any) any {
	if v == nil {
		return nil
	}
	if b, ok := v.([]byte); ok {
		v = string(b)
	}
	switch typ {
	case "bool":
		switch x := v.(type) {
		case int64:
			return x != 0
		}
	case "time":
		switch x := v.(type) {
		case int64:
			return msTime(x)
		}
	case "json":
		if s, ok := v.(string); ok && json.Valid([]byte(s)) {
			return json.RawMessage(s)
		}
	}
	return v
}

// colType is a column's type, the core's own columns included.
func colType(d manifest.Table, name string) (string, bool) {
	switch name {
	case "_id":
		return "integer", true
	case "_created", "_at":
		return "time", true
	case "_by":
		return "text", true
	}
	c, ok := d.Column(name)
	return c.Type, ok
}

// Filter: {"col": value} is equality (null: no value); {"col": {"op": value}} with eq, ne, gt,
// gte, lt, lte, in (a list), like (an SQL LIKE pattern), contains (a substring, any case) or null
// (true: no value, false: a value). Conditions are joined with AND.
type Filter map[string]json.RawMessage

var filterOps = []string{"eq", "ne", "gt", "gte", "lt", "lte", "in", "like", "contains", "null"}

func (f Filter) sql(d manifest.Table) (string, []any, error) {
	if len(f) == 0 {
		return "", nil, nil
	}
	cols := make([]string, 0, len(f))
	for c := range f {
		cols = append(cols, c)
	}
	sort.Strings(cols)
	parts, args := []string{}, []any{}
	for _, c := range cols {
		typ, ok := colType(d, c)
		if !ok {
			return "", nil, toolErr("where: %s is not a column of %s", c, d.Name)
		}
		raw := bytes.TrimSpace(f[c])
		ops := map[string]json.RawMessage{}
		if len(raw) > 0 && raw[0] == '{' && typ != "json" {
			if err := json.Unmarshal(raw, &ops); err != nil {
				return "", nil, toolErr("where.%s: %v", c, err)
			}
		} else {
			ops["eq"] = raw
		}
		q := quote(c)
		opNames := make([]string, 0, len(ops))
		for op := range ops {
			opNames = append(opNames, op)
		}
		sort.Strings(opNames)
		for _, op := range opNames {
			v := ops[op]
			val := func() (any, error) {
				x, err := encodeValue(typ, v)
				if err != nil {
					return nil, toolErr("where.%s.%s: %v", c, op, err)
				}
				return x, nil
			}
			switch op {
			case "eq", "ne":
				x, err := val()
				if err != nil {
					return "", nil, err
				}
				switch {
				case x == nil && op == "eq":
					parts = append(parts, q+" IS NULL")
				case x == nil:
					parts = append(parts, q+" IS NOT NULL")
				case op == "eq":
					parts, args = append(parts, q+" = ?"), append(args, x)
				default:
					parts, args = append(parts, "("+q+" IS NULL OR "+q+" != ?)"), append(args, x)
				}
			case "gt", "gte", "lt", "lte":
				x, err := val()
				if err != nil || x == nil {
					return "", nil, toolErr("where.%s.%s: a value to compare with", c, op)
				}
				sym := map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}[op]
				parts, args = append(parts, q+" "+sym+" ?"), append(args, x)
			case "in":
				var list []json.RawMessage
				if err := json.Unmarshal(v, &list); err != nil || len(list) == 0 || len(list) > 500 {
					return "", nil, toolErr("where.%s.in: a list of 1 to 500 values", c)
				}
				marks := []string{}
				for _, it := range list {
					x, err := encodeValue(typ, it)
					if err != nil || x == nil {
						return "", nil, toolErr("where.%s.in: %v", c, err)
					}
					marks, args = append(marks, "?"), append(args, x)
				}
				parts = append(parts, q+" IN ("+strings.Join(marks, ",")+")")
			case "like", "contains":
				var s string
				if err := json.Unmarshal(v, &s); err != nil || typ != "text" && typ != "json" {
					return "", nil, toolErr("where.%s.%s: a string, on a text column", c, op)
				}
				if op == "contains" {
					parts, args = append(parts, "instr(lower("+q+"), lower(?)) > 0"), append(args, s)
				} else {
					parts, args = append(parts, q+" LIKE ?"), append(args, s)
				}
			case "null":
				var b bool
				if err := json.Unmarshal(v, &b); err != nil {
					return "", nil, toolErr("where.%s.null: true or false", c)
				}
				if b {
					parts = append(parts, q+" IS NULL")
				} else {
					parts = append(parts, q+" IS NOT NULL")
				}
			default:
				return "", nil, toolErr("where.%s: unknown operator %q (%s)", c, op, strings.Join(filterOps, ", "))
			}
		}
	}
	return " WHERE " + strings.Join(parts, " AND "), args, nil
}

// orderSQL is ORDER BY for ["col", "-col"] (default: oldest first).
func orderSQL(d manifest.Table, order []string) (string, error) {
	if len(order) == 0 {
		return " ORDER BY _id", nil
	}
	parts := []string{}
	for _, o := range order {
		dir := " ASC"
		name := strings.TrimSpace(o)
		if strings.HasPrefix(name, "-") {
			dir, name = " DESC", name[1:]
		}
		if _, ok := colType(d, name); !ok {
			return "", toolErr("order: %s is not a column of %s", name, d.Name)
		}
		parts = append(parts, quote(name)+dir)
	}
	return " ORDER BY " + strings.Join(parts, ", ") + ", _id", nil
}

// RowsQuery is a read of a table's rows.
type RowsQuery struct {
	Table   string   `json:"table"`
	Where   Filter   `json:"where,omitempty"`
	Order   []string `json:"order,omitempty"`
	Columns []string `json:"columns,omitempty"`
	Limit   int      `json:"limit,omitempty"`
	Offset  int      `json:"offset,omitempty"`
}

// RowsAnswer is a page of rows. Untrusted is why the rows carry input from outside the swarm
// ("" when they do not): an agent's runtime marks the run that reads them. Withheld counts marked
// rows left out because the calling runtime cannot be marked by them.
type RowsAnswer struct {
	Table      string           `json:"table"`
	Rows       []map[string]any `json:"rows"`
	More       bool             `json:"more"`
	NextOffset int              `json:"next_offset,omitempty"`
	Untrusted  string           `json:"untrusted,omitempty"`
	Withheld   int              `json:"withheld,omitempty"`
	Note       string           `json:"note,omitempty"`
}

const withheldNote = "rows written from untrusted input are left out: this runtime cannot be marked by them yet"

// Rows reads a page of a table's rows.
func (t *Tables) Rows(c tableCaller, q RowsQuery) (*RowsAnswer, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh(false)
	a, _, err := t.tableRef(c, q.Table)
	if err != nil {
		return nil, err
	}
	d := a.Def
	cols := q.Columns
	if len(cols) == 0 {
		for _, col := range d.Columns {
			cols = append(cols, col.Name)
		}
	}
	for _, col := range cols {
		if _, ok := colType(d, col); !ok || strings.HasPrefix(col, "_") {
			if !ok {
				return nil, toolErr("columns: %s is not a column of %s", col, a.Owner+"."+a.Name)
			}
		}
	}
	where, args, err := q.Where.sql(d)
	if err != nil {
		return nil, err
	}
	order, err := orderSQL(d, q.Order)
	if err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, MaxRowsAnswer)
	offset := max(q.Offset, 0)
	sel := []string{"_id", "_created", "_at", "_by", "_untrusted"}
	for _, col := range cols {
		if !strings.HasPrefix(col, "_") {
			sel = append(sel, quote(col))
		}
	}
	rows, err := t.db.Query(`SELECT `+strings.Join(sel, ", ")+` FROM `+quote(physical(a.Owner, a.Name))+where+order+` LIMIT ? OFFSET ?`,
		append(args, limit+1, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ans := &RowsAnswer{Table: a.Owner + "." + a.Name, Rows: []map[string]any{}}
	tableMark := ""
	if d.Untrusted {
		tableMark = "the table holds input from outside the swarm"
	}
	size, n := 0, 0
	for rows.Next() {
		vals := make([]any, len(sel))
		ptrs := make([]any, len(sel))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		n++
		if n > limit {
			ans.More, ans.NextOffset = true, offset+limit
			break
		}
		r := map[string]any{"_id": vals[0], "_created": decodeValue("time", vals[1]), "_at": decodeValue("time", vals[2]), "_by": decodeValue("text", vals[3])}
		mark, _ := decodeValue("text", vals[4]).(string)
		if mark == "" {
			mark = tableMark
		}
		if mark != "" {
			if c.agent != "" && !c.rowMarks {
				ans.Withheld++
				continue
			}
			r["_untrusted"] = mark
			if ans.Untrusted == "" {
				ans.Untrusted = mark
			}
		}
		i := 5
		for _, col := range cols {
			if strings.HasPrefix(col, "_") {
				continue
			}
			typ, _ := colType(d, col)
			r[col] = decodeValue(typ, vals[i])
			i++
		}
		b, _ := json.Marshal(r)
		size += len(b)
		if size > maxAnswerBytes && len(ans.Rows) > 0 {
			ans.More, ans.NextOffset = true, offset+n-1
			break
		}
		ans.Rows = append(ans.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if ans.Withheld > 0 {
		ans.Note = withheldNote
	}
	return ans, nil
}

// CountQuery counts a table's rows, optionally grouped by columns.
type CountQuery struct {
	Table string   `json:"table"`
	Where Filter   `json:"where,omitempty"`
	By    []string `json:"by,omitempty"`
}

// CountAnswer is a count, or counts by group (largest first, at most 200 groups).
type CountAnswer struct {
	Table     string           `json:"table"`
	Count     int64            `json:"count"`
	Groups    []map[string]any `json:"groups,omitempty"`
	More      bool             `json:"more,omitempty"`
	Untrusted string           `json:"untrusted,omitempty"`
}

// Count counts rows. A plain count carries no words, so it is never marked; groups show values,
// so groups over marked rows are marked (and refused to a runtime that cannot be marked).
func (t *Tables) Count(c tableCaller, q CountQuery) (*CountAnswer, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh(false)
	a, _, err := t.tableRef(c, q.Table)
	if err != nil {
		return nil, err
	}
	d := a.Def
	where, args, err := q.Where.sql(d)
	if err != nil {
		return nil, err
	}
	name := quote(physical(a.Owner, a.Name))
	ans := &CountAnswer{Table: a.Owner + "." + a.Name}
	if err := t.db.QueryRow(`SELECT COUNT(*) FROM `+name+where, args...).Scan(&ans.Count); err != nil {
		return nil, err
	}
	if len(q.By) == 0 {
		return ans, nil
	}
	if len(q.By) > manifest.MaxKeyColumns {
		return nil, toolErr("by: at most %d columns", manifest.MaxKeyColumns)
	}
	cols := []string{}
	for _, b := range q.By {
		if _, ok := colType(d, b); !ok {
			return nil, toolErr("by: %s is not a column of %s", b, ans.Table)
		}
		cols = append(cols, quote(b))
	}
	rows, err := t.db.Query(`SELECT `+strings.Join(cols, ", ")+`, COUNT(*), MAX(_untrusted != '') FROM `+name+where+
		` GROUP BY `+strings.Join(cols, ", ")+` ORDER BY COUNT(*) DESC LIMIT 201`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	marked := d.Untrusted
	for rows.Next() {
		vals := make([]any, len(cols)+2)
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		if len(ans.Groups) == 200 {
			ans.More = true
			break
		}
		g := map[string]any{}
		for i, b := range q.By {
			typ, _ := colType(d, b)
			g[b] = decodeValue(typ, vals[i])
		}
		g["count"] = vals[len(cols)]
		if m, _ := vals[len(cols)+1].(int64); m != 0 {
			marked = true
		}
		ans.Groups = append(ans.Groups, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if marked {
		if c.agent != "" && !c.rowMarks {
			return nil, toolErr("the groups show values written from untrusted input, and this runtime cannot be marked by them yet: count without by")
		}
		ans.Untrusted = "the groups show values written from untrusted input"
	}
	return ans, nil
}

// PutRequest adds or updates rows. A row with the table's key updates the row that has it (only
// the columns it names change) or adds one; a row with _id updates that row; any other row is
// added.
type PutRequest struct {
	Table string                       `json:"table"`
	Rows  []map[string]json.RawMessage `json:"rows"`
}

// PutAnswer is what a put did.
type PutAnswer struct {
	Table    string  `json:"table"`
	Inserted int     `json:"inserted"`
	Updated  int     `json:"updated"`
	IDs      []int64 `json:"ids"`
}

// Put writes rows. The caller's mark (its run held untrusted input) stays on every row it
// writes; an update by an unmarked caller keeps a mark the row had.
func (t *Tables) Put(c tableCaller, req PutRequest) (*PutAnswer, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh(false)
	a, lvl, err := t.tableRef(c, req.Table)
	if err != nil {
		return nil, err
	}
	ref := a.Owner + "." + a.Name
	if lvl != manifest.LevelWrite {
		return nil, toolErr("you can read %s but not write it (its access says who writes)", ref)
	}
	if len(req.Rows) == 0 || len(req.Rows) > MaxPutRows {
		return nil, toolErr("rows: 1 to %d rows per put", MaxPutRows)
	}
	d := a.Def
	name := quote(physical(a.Owner, a.Name))
	tx, err := t.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var count int64
	if err := tx.QueryRow(`SELECT COUNT(*) FROM ` + name).Scan(&count); err != nil {
		return nil, err
	}
	ans := &PutAnswer{Table: ref, IDs: []int64{}}
	now := t.now().UnixMilli()
	mark := clip(strings.TrimSpace(c.untrusted), 300)
	for i, row := range req.Rows {
		fail := func(format string, args ...any) error {
			return toolErr("rows[%d]: %s", i, fmt.Sprintf(format, args...))
		}
		vals := map[string]any{}
		var id int64
		names := make([]string, 0, len(row))
		for k := range row {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if k == "_id" {
				if err := json.Unmarshal(row[k], &id); err != nil || id <= 0 {
					return nil, fail("_id is a row's id")
				}
				continue
			}
			col, ok := d.Column(k)
			if !ok {
				return nil, fail("%s is not a column of %s", k, ref)
			}
			v, err := encodeValue(col.Type, row[k])
			if err != nil {
				return nil, fail("%s: %v", k, err)
			}
			if v == nil && col.Required {
				return nil, fail("%s is required", k)
			}
			vals[k] = v
		}
		if id == 0 && len(d.Key) > 0 {
			conds, args := []string{}, []any{}
			for _, k := range d.Key {
				v, ok := vals[k]
				if !ok || v == nil {
					return nil, fail("the key (%s) is required", strings.Join(d.Key, ", "))
				}
				conds, args = append(conds, quote(k)+" = ?"), append(args, v)
			}
			err := tx.QueryRow(`SELECT _id FROM `+name+` WHERE `+strings.Join(conds, " AND "), args...).Scan(&id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		if id != 0 {
			sets := []string{"_at = ?", "_by = ?", "_untrusted = CASE WHEN ? != '' THEN ? ELSE _untrusted END"}
			args := []any{now, c.by(), mark, mark}
			for _, k := range sortedKeys(vals) {
				sets, args = append(sets, quote(k)+" = ?"), append(args, vals[k])
			}
			res, err := tx.Exec(`UPDATE `+name+` SET `+strings.Join(sets, ", ")+` WHERE _id = ?`, append(args, id)...)
			if err != nil {
				return nil, fail("%v", writeErr(err, d))
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return nil, fail("no row %d in %s", id, ref)
			}
			ans.Updated++
			ans.IDs = append(ans.IDs, id)
			continue
		}
		for _, col := range d.Columns {
			if _, ok := vals[col.Name]; !ok && col.Required {
				return nil, fail("%s is required", col.Name)
			}
		}
		if count >= MaxRowsPerTable {
			return nil, fail("%s is full (%d rows): delete rows it no longer needs", ref, MaxRowsPerTable)
		}
		cols, marks, args := []string{"_created", "_at", "_by", "_untrusted"}, []string{"?", "?", "?", "?"}, []any{now, now, c.by(), mark}
		for _, k := range sortedKeys(vals) {
			cols, marks, args = append(cols, quote(k)), append(marks, "?"), append(args, vals[k])
		}
		res, err := tx.Exec(`INSERT INTO `+name+`(`+strings.Join(cols, ", ")+`) VALUES(`+strings.Join(marks, ", ")+`)`, args...)
		if err != nil {
			return nil, fail("%v", writeErr(err, d))
		}
		nid, _ := res.LastInsertId()
		count++
		ans.Inserted++
		ans.IDs = append(ans.IDs, nid)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ans, nil
}

func writeErr(err error, d manifest.Table) error {
	if strings.Contains(err.Error(), "UNIQUE") {
		return toolErr("another row already has that key (%s)", strings.Join(d.Key, ", "))
	}
	return err
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// DeleteRequest removes rows by id or by a filter (one of them, never neither).
type DeleteRequest struct {
	Table string  `json:"table"`
	IDs   []int64 `json:"ids,omitempty"`
	Where Filter  `json:"where,omitempty"`
}

// Delete removes rows; it answers how many.
func (t *Tables) Delete(c tableCaller, req DeleteRequest) (int64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh(false)
	a, lvl, err := t.tableRef(c, req.Table)
	if err != nil {
		return 0, err
	}
	ref := a.Owner + "." + a.Name
	if lvl != manifest.LevelWrite {
		return 0, toolErr("you can read %s but not write it (its access says who writes)", ref)
	}
	if (len(req.IDs) == 0) == (len(req.Where) == 0) {
		return 0, toolErr("name the rows: ids or where (one of them)")
	}
	name := quote(physical(a.Owner, a.Name))
	var where string
	var args []any
	if len(req.IDs) > 0 {
		if len(req.IDs) > 1000 {
			return 0, toolErr("ids: at most 1000")
		}
		marks := []string{}
		for _, id := range req.IDs {
			marks, args = append(marks, "?"), append(args, id)
		}
		where = " WHERE _id IN (" + strings.Join(marks, ",") + ")"
	} else if where, args, err = req.Where.sql(a.Def); err != nil {
		return 0, err
	}
	res, err := t.db.Exec(`DELETE FROM `+name+where, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
