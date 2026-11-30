package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Tables (agent.yaml tables:, docs/tables.md) are the agent's shared tables: rows the core keeps
// for it, which other agents and people reach as the table's access says. The core creates each
// one as <agent>__<name> and migrates it when its definition changes. An agent's internal data
// (its own SQLite under the state dir) is not declared here: nobody else sees it.

// Level is how far one audience reaches a table.
type Level string

const (
	LevelNone  Level = "none"
	LevelRead  Level = "read"
	LevelWrite Level = "write"
)

// Rank orders levels: none < read < write.
func (l Level) Rank() int {
	switch l {
	case LevelRead:
		return 1
	case LevelWrite:
		return 2
	}
	return 0
}

// Max is the higher of two levels.
func (l Level) Max(o Level) Level {
	if o.Rank() > l.Rank() {
		return o
	}
	return l
}

// TableAccess is who reaches a table besides its agent: the agents of its unit, every agent of
// the swarm (group), and people (the owner's app and other token holders). The agent itself
// always reads and writes. Never one agent of another unit: cross-unit goes through group, as
// the shared documents do.
type TableAccess struct {
	Unit   Level `json:"unit"`
	Group  Level `json:"group"`
	People Level `json:"people"`
}

// Column types the core keeps and checks.
var ColumnTypes = []string{"text", "integer", "number", "bool", "time", "json"}

// Column is one column of a table.
type Column struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	// Was is the column's previous name: the core renames it, keeping its values.
	Was string `json:"was,omitempty"`
}

// Table is one table's definition.
type Table struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Columns     []Column `json:"columns"`
	// Key is the columns that identify a row (a put with an existing key updates it); none: every
	// put adds a row.
	Key     []string    `json:"key,omitempty"`
	Indexes [][]string  `json:"indexes,omitempty"`
	Access  TableAccess `json:"access"`
	// Untrusted: the rows hold input from outside the swarm (a client's messages, a web page), so
	// reading any of them marks the reader's run, whoever wrote it.
	Untrusted bool `json:"untrusted,omitempty"`
	// Was is the table's previous name: the core renames it, keeping its rows.
	Was string `json:"was,omitempty"`
}

// Bounds of a table definition.
const (
	MaxTables      = 32
	MaxColumns     = 64
	MaxKeyColumns  = 4
	MaxIndexes     = 8
	MaxDescription = 500
)

// TableName is a table's or a column's name: lowercase words joined by single underscores. A
// leading underscore is the core's (_id, _at, …), and a double one would blur <agent>__<name>.
var TableName = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

// Column returns the named column.
func (t Table) Column(name string) (Column, bool) {
	for _, c := range t.Columns {
		if c.Name == name {
			return c, true
		}
	}
	return Column{}, false
}

// Hash identifies the definition: the core migrates a table when it changes.
func (t Table) Hash() string {
	b, _ := json.Marshal(t)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// TablesOf reads a tables: node (a map of name to definition), in the file's order.
func TablesOf(n *yaml.Node, where string) ([]Table, error) {
	if n == nil || n.Kind == 0 || n.Tag == "!!null" {
		return nil, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, &Error{where + ": tables must be a map of name: definition"}
	}
	out := []Table{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		t, err := TableOf(n.Content[i].Value, n.Content[i+1], where)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if len(out) > MaxTables {
		return nil, &Error{fmt.Sprintf("%s: at most %d tables", where, MaxTables)}
	}
	names := map[string]bool{}
	for _, t := range out {
		names[t.Name] = true
	}
	for _, t := range out {
		if t.Was != "" && names[t.Was] {
			return nil, &Error{fmt.Sprintf("%s: tables.%s: was: %s is still a table here", where, t.Name, t.Was)}
		}
	}
	return out, nil
}

// TableOf reads one table's definition (a YAML or JSON object).
func TableOf(name string, n *yaml.Node, where string) (Table, error) {
	at := fmt.Sprintf("%s: tables.%s", where, name)
	fail := func(format string, a ...any) (Table, error) {
		return Table{}, &Error{at + ": " + fmt.Sprintf(format, a...)}
	}
	if !TableName.MatchString(name) || len(name) > 48 {
		return fail("a table name is lowercase words joined by single underscores, at most 48 characters")
	}
	if n.Kind != yaml.MappingNode {
		return fail("a table is a map (description, columns, key, indexes, access, untrusted, was)")
	}
	t := Table{Name: name, Access: TableAccess{Unit: LevelNone, Group: LevelNone, People: LevelNone}}
	var columns *yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, n.Content[i+1]
		switch k {
		case "description":
			t.Description = strings.TrimSpace(v.Value)
		case "columns":
			columns = v
		case "key":
			var key []string
			if err := v.Decode(&key); err != nil {
				return fail("key is a list of column names")
			}
			t.Key = key
		case "indexes":
			var ix [][]string
			if err := v.Decode(&ix); err != nil {
				return fail("indexes is a list of column-name lists, e.g. [[created], [status, due]]")
			}
			t.Indexes = ix
		case "access":
			if v.Kind != yaml.MappingNode {
				return fail("access is {unit, group, people}, each none, read or write")
			}
			for j := 0; j+1 < len(v.Content); j += 2 {
				lvl := Level(v.Content[j+1].Value)
				if lvl != LevelNone && lvl != LevelRead && lvl != LevelWrite {
					return fail("access.%s is none, read or write", v.Content[j].Value)
				}
				switch v.Content[j].Value {
				case "unit":
					t.Access.Unit = lvl
				case "group":
					t.Access.Group = lvl
				case "people":
					t.Access.People = lvl
				default:
					return fail("access has unit, group and people (one agent of another unit is never granted: use group)")
				}
			}
		case "untrusted":
			var b bool
			if err := v.Decode(&b); err != nil {
				return fail("untrusted is true or false")
			}
			t.Untrusted = b
		case "was":
			t.Was = v.Value
		default:
			return fail("unknown key %q (description, columns, key, indexes, access, untrusted, was)", k)
		}
	}
	// the unit always reaches what the whole swarm does
	t.Access.Unit = t.Access.Unit.Max(t.Access.Group)
	if len([]rune(t.Description)) > MaxDescription {
		return fail("description: at most %d characters", MaxDescription)
	}
	if t.Was != "" && (!TableName.MatchString(t.Was) || t.Was == name) {
		return fail("was: is the table's previous name")
	}
	if columns == nil || columns.Kind != yaml.MappingNode || len(columns.Content) == 0 {
		return fail("columns is a map of name: type (or name: {type, required, description, was})")
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(columns.Content); i += 2 {
		cn, cv := columns.Content[i].Value, columns.Content[i+1]
		if !TableName.MatchString(cn) || len(cn) > 48 {
			return fail("column %q: lowercase words joined by single underscores, at most 48 characters (a leading _ is the core's)", cn)
		}
		c := Column{Name: cn}
		switch cv.Kind {
		case yaml.ScalarNode:
			c.Type = cv.Value
		case yaml.MappingNode:
			for j := 0; j+1 < len(cv.Content); j += 2 {
				ck, cval := cv.Content[j].Value, cv.Content[j+1]
				switch ck {
				case "type":
					c.Type = cval.Value
				case "required":
					if err := cval.Decode(&c.Required); err != nil {
						return fail("column %s: required is true or false", cn)
					}
				case "description":
					c.Description = strings.TrimSpace(cval.Value)
				case "was":
					c.Was = cval.Value
				default:
					return fail("column %s: unknown key %q (type, required, description, was)", cn, ck)
				}
			}
		default:
			return fail("column %s: a type (%s) or {type, required, description, was}", cn, strings.Join(ColumnTypes, ", "))
		}
		if !slices.Contains(ColumnTypes, c.Type) {
			return fail("column %s: type is one of %s", cn, strings.Join(ColumnTypes, ", "))
		}
		if len([]rune(c.Description)) > MaxDescription {
			return fail("column %s: description: at most %d characters", cn, MaxDescription)
		}
		if c.Was != "" && (!TableName.MatchString(c.Was) || c.Was == cn) {
			return fail("column %s: was: is the column's previous name", cn)
		}
		seen[cn] = true
		t.Columns = append(t.Columns, c)
	}
	if len(t.Columns) > MaxColumns {
		return fail("at most %d columns", MaxColumns)
	}
	for _, c := range t.Columns {
		if c.Was != "" && seen[c.Was] {
			return fail("column %s: was: %s is still a column", c.Name, c.Was)
		}
	}
	if len(t.Key) > MaxKeyColumns {
		return fail("key: at most %d columns", MaxKeyColumns)
	}
	for i, k := range t.Key {
		c, ok := t.Column(k)
		if !ok {
			return fail("key column %q is not a column", k)
		}
		if c.Type == "json" {
			return fail("key column %s: a json column cannot be a key", k)
		}
		if slices.Contains(t.Key[:i], k) {
			return fail("key column %s is listed twice", k)
		}
	}
	if len(t.Indexes) > MaxIndexes {
		return fail("indexes: at most %d", MaxIndexes)
	}
	for _, ix := range t.Indexes {
		if len(ix) == 0 || len(ix) > MaxKeyColumns {
			return fail("an index has 1 to %d columns", MaxKeyColumns)
		}
		for _, k := range ix {
			if _, ok := t.Column(k); !ok {
				return fail("index column %q is not a column", k)
			}
		}
	}
	return t, nil
}

// ParseTable reads one table definition from YAML or JSON text (an agent's proposal).
func ParseTable(name string, body []byte, where string) (Table, error) {
	var n yaml.Node
	if err := yaml.Unmarshal(body, &n); err != nil || len(n.Content) != 1 {
		return Table{}, &Error{fmt.Sprintf("%s: tables.%s: the definition must be one object", where, name)}
	}
	return TableOf(name, n.Content[0], where)
}

// TableYAML is the definition as agent.yaml writes it under tables.<name> (for a merge patch):
// columns keep their order.
func TableYAML(t Table) *yaml.Node {
	str := func(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: s} }
	boolean := func(b bool) *yaml.Node {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(b)}
	}
	flow := func(items []string) *yaml.Node {
		s := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
		for _, it := range items {
			s.Content = append(s.Content, str(it))
		}
		return s
	}
	m := &yaml.Node{Kind: yaml.MappingNode}
	add := func(k string, v *yaml.Node) { m.Content = append(m.Content, str(k), v) }
	if t.Description != "" {
		add("description", str(t.Description))
	}
	cols := &yaml.Node{Kind: yaml.MappingNode}
	for _, c := range t.Columns {
		var v *yaml.Node
		if !c.Required && c.Description == "" && c.Was == "" {
			v = str(c.Type)
		} else {
			v = &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
			v.Content = append(v.Content, str("type"), str(c.Type))
			if c.Required {
				v.Content = append(v.Content, str("required"), boolean(true))
			}
			if c.Description != "" {
				v.Content = append(v.Content, str("description"), str(c.Description))
			}
			if c.Was != "" {
				v.Content = append(v.Content, str("was"), str(c.Was))
			}
		}
		cols.Content = append(cols.Content, str(c.Name), v)
	}
	add("columns", cols)
	if len(t.Key) > 0 {
		add("key", flow(t.Key))
	}
	if len(t.Indexes) > 0 {
		ix := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
		for _, i := range t.Indexes {
			ix.Content = append(ix.Content, flow(i))
		}
		add("indexes", ix)
	}
	acc := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
	acc.Content = append(acc.Content, str("unit"), str(string(t.Access.Unit)), str("group"), str(string(t.Access.Group)),
		str("people"), str(string(t.Access.People)))
	add("access", acc)
	if t.Untrusted {
		add("untrusted", boolean(true))
	}
	if t.Was != "" {
		add("was", str(t.Was))
	}
	return m
}
