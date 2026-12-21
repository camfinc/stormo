package contacts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const salesID = "120363012345678901@g.us"

func TestParse(t *testing.T) {
	b, err := Parse([]byte("# the team\nanna: \"+15550001111\"\nbob: 15550002222\nsales: \"" + salesID + "\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if b.Address("anna") != "+15550001111" || b.Address("bob") != "+15550002222" || b.Address("sales") != salesID || b.Address("carl") != "" {
		t.Errorf("addresses: %+v", b.All())
	}
	for _, spelled := range []string{"+15550001111", "15550001111", " +15550001111 "} {
		if b.Key(spelled) != "anna" {
			t.Errorf("Key(%q) = %q", spelled, b.Key(spelled))
		}
	}
	if b.Key(salesID) != "sales" || b.Key("+15550009999") != "" || b.Key("anna") != "" {
		t.Error("keys")
	}
	var none *Book
	if none.Key("+15550001111") != "" || none.Address("anna") != "" || len(none.All()) != 0 {
		t.Error("a nil book has entries")
	}
	for name, bad := range map[string]string{
		"twice":          "anna: \"+15550001111\"\nanna: \"+15550002222\"",
		"same number":    "anna: \"+15550001111\"\nbob: \"15550001111\"",
		"a number key":   "\"15550001111\": \"+15550001111\"",
		"capitals":       "Anna: \"+15550001111\"",
		"guest":          "guest-anna: \"+15550001111\"",
		"reserved":       "you: \"+15550001111\"",
		"not a number":   "anna: hello",
		"a list":         "- anna",
		"nested":         "anna: {number: 1}",
		"group id short": "sales: 12@s.whatsapp.net",
		"double dash":    "ann--ops: \"+15550001111\"",
		"trailing dash":  "ann-: \"+15550001111\"",
		"broken":         "anna: \"+1555",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "15550") {
			t.Errorf("%s: the reason holds a number: %v", name, err)
		}
	}
	if b, err := Parse([]byte("# nothing yet\n")); err != nil || len(b.All()) != 0 {
		t.Errorf("only comments: %v", err)
	}
}

func TestLive(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, File)
	at := time.Now().Add(-time.Hour)
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	var bad []string
	l := Watch(root, func(err error) { bad = append(bad, err.Error()) })
	if _, on := l.Book(); on {
		t.Fatal("on without a file")
	}
	// a first version that cannot be read: on, with nobody in it (guests, never numbers)
	write("anna: nope")
	if b, on := l.Book(); !on || b.Address("anna") != "" || len(bad) != 1 {
		t.Fatalf("bad first file: on=%v bad=%v", on, bad)
	}
	write("anna: \"+15550001111\"\nsales: \"" + salesID + "\"")
	if b, on := l.Book(); !on || b.Address("anna") != "+15550001111" {
		t.Fatal("not taken")
	}
	// a bad edit keeps the last good list, and is told once
	write("anna: \"+15550001111\"\nanna: \"+15550002222\"")
	for range 3 {
		if b, on := l.Book(); !on || b.Address("anna") != "+15550001111" {
			t.Fatal("the last good list was dropped")
		}
	}
	if len(bad) != 2 {
		t.Fatalf("told %d times: %v", len(bad), bad)
	}
	// a person's new number is taken: the key means the person
	write("anna: \"+15550003333\"\nsales: \"" + salesID + "\"")
	if b, _ := l.Book(); b.Address("anna") != "+15550003333" {
		t.Error("a new number was not taken")
	}
	// a group's key never moves to another group, nor a person's to a group
	for _, moved := range []string{"sales: \"120363099999999999@g.us\"", "sales: \"+15550004444\"", "anna: \"120363099999999999@g.us\""} {
		write(moved)
		if b, _ := l.Book(); b.Address("sales") != salesID || b.Address("anna") != "+15550003333" {
			t.Errorf("%s was taken", moved)
		}
	}
	if !strings.Contains(bad[len(bad)-1], "named another group") {
		t.Errorf("told %q", bad[len(bad)-1])
	}
	// nor after the key was gone for a while, or the file was
	write("anna: \"+15550003333\"")
	if b, _ := l.Book(); b.Address("sales") != "" {
		t.Error("a removed key stayed")
	}
	write("sales: \"120363099999999999@g.us\"")
	if b, _ := l.Book(); b.Address("sales") != "" {
		t.Error("a removed group's key came back as another group")
	}
	write("sales: \"" + salesID + "\"")
	if b, _ := l.Book(); b.Address("sales") != salesID {
		t.Error("the same group was refused")
	}
	// the same size and time, other bytes
	write("anna: \"+15550003333\"")
	l.Book()
	at = at.Add(-time.Second)
	write("anna: \"+15550004444\"")
	if b, _ := l.Book(); b.Address("anna") != "+15550004444" {
		t.Error("a change that kept the file's size and time was missed")
	}
	// a file that cannot be read for a moment
	write("anna: \"+15550005555\"")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if b, on := l.Book(); !on || b.Address("anna") != "+15550004444" {
		t.Error("the last good list was dropped")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := l.Book(); b.Address("anna") != "+15550005555" {
		t.Error("not read again")
	}
	// the first list counts from the start, asked for or not
	early := Watch(root, nil)
	write("anna: \"" + salesID + "\"")
	if b, _ := early.Book(); b.Address("anna") != "+15550005555" {
		t.Error("a key changed what it names before the first question")
	}
	// taken away: no contact keys
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if b, on := l.Book(); on || b != nil {
		t.Error("still on without its file")
	}
}

func TestSecret(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core", "contacts.secret")
	a, err := Secret(path)
	if err != nil || len(a) != 32 {
		t.Fatal(err)
	}
	if b, _ := Secret(path); string(a) != string(b) {
		t.Error("made again")
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
}
