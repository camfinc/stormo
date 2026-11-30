package manifest

import (
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const leadsYAML = `
leads:
  description: Companies worth a call.
  columns:
    email: {type: text, required: true}
    name: text
    score: number
    seen: time
    extra: json
  key: [email]
  indexes: [[score], [seen, name]]
  access: {group: read, people: write}
notes:
  columns:
    body: {type: text, description: what was said, was: text}
  untrusted: true
  was: old_notes
`

func tablesFrom(t *testing.T, body string) ([]Table, error) {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(body), &n); err != nil {
		t.Fatal(err)
	}
	return TablesOf(n.Content[0], "agents/atlas/agent.yaml")
}

func TestTablesParse(t *testing.T) {
	ts, err := tablesFrom(t, leadsYAML)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 || ts[0].Name != "leads" || ts[1].Name != "notes" {
		t.Fatalf("tables = %+v", ts)
	}
	l := ts[0]
	names := []string{}
	for _, c := range l.Columns {
		names = append(names, c.Name)
	}
	if !reflect.DeepEqual(names, []string{"email", "name", "score", "seen", "extra"}) {
		t.Errorf("columns keep the file's order: %v", names)
	}
	if c, _ := l.Column("email"); !c.Required || c.Type != "text" {
		t.Errorf("email = %+v", c)
	}
	// group: read lifts the unit to read; people as written; nothing said is none
	if l.Access != (TableAccess{Unit: LevelRead, Group: LevelRead, People: LevelWrite}) {
		t.Errorf("access = %+v", l.Access)
	}
	n := ts[1]
	if n.Access != (TableAccess{LevelNone, LevelNone, LevelNone}) || !n.Untrusted || n.Was != "old_notes" || n.Columns[0].Was != "text" {
		t.Errorf("notes = %+v", n)
	}
	if l.Hash() == n.Hash() || l.Hash() != ts[0].Hash() {
		t.Error("hash")
	}
}

func TestTablesRefuse(t *testing.T) {
	cases := map[string]string{
		"x:\n  columns: {a: text}\n  access: {unit: admin}":            "none, read or write",
		"x:\n  columns: {a: text}\n  access: {scout: read}":            "use group",
		"x:\n  columns: {a: blob}":                                     "type is one of",
		"x:\n  columns: {_a: text}":                                    "leading _",
		"x:\n  columns: {a__b: text}":                                  "single underscores",
		"x__y:\n  columns: {a: text}":                                  "single underscores",
		"X:\n  columns: {a: text}":                                     "lowercase",
		"x:\n  description: hi":                                        "columns is a map",
		"x:\n  columns: {a: text}\n  key: [b]":                         "not a column",
		"x:\n  columns: {a: json}\n  key: [a]":                         "json column cannot be a key",
		"x:\n  columns: {a: text}\n  indexes: [[c]]":                   "not a column",
		"x:\n  columns: {a: text}\n  colour: red":                      "unknown key",
		"x:\n  columns: {a: {type: text, size: 3}}":                    "unknown key",
		"x:\n  columns: {a: text, b: {type: text, was: a}}":            "still a column",
		"x:\n  columns: {a: text}\ny:\n  columns: {a: text}\n  was: x": "still a table",
	}
	for body, want := range cases {
		if _, err := tablesFrom(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", body, err, want)
		}
	}
}

// TableYAML writes what TableOf reads back to the same definition.
func TestTableYAMLRoundTrip(t *testing.T) {
	ts, err := tablesFrom(t, leadsYAML)
	if err != nil {
		t.Fatal(err)
	}
	for _, tb := range ts {
		b, err := yaml.Marshal(TableYAML(tb))
		if err != nil {
			t.Fatal(err)
		}
		back, err := ParseTable(tb.Name, b, "here")
		if err != nil {
			t.Fatalf("%s: %v\n%s", tb.Name, err, b)
		}
		if !reflect.DeepEqual(back, tb) {
			t.Errorf("%s:\n%+v\n%+v\n%s", tb.Name, back, tb, b)
		}
	}
	// a proposal comes as JSON
	tb, err := ParseTable("pings", []byte(`{"columns": {"at": "time", "host": {"type": "text", "required": true}}, "key": ["host"], "access": {"unit": "read"}}`), "here")
	if err != nil || len(tb.Columns) != 2 || tb.Columns[0].Name != "at" || tb.Access.Unit != LevelRead {
		t.Errorf("%+v %v", tb, err)
	}
}

func TestAgentTables(t *testing.T) {
	a := atlas(t)
	if a.Tables != nil {
		t.Errorf("atlas declares no tables: %+v", a.Tables)
	}
}
