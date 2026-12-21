// Package contacts is the owner's list of names for phone numbers and WhatsApp groups
// (contacts.yaml, docs/whatsapp.md "Contact keys"): what an agent is shown, and writes, instead of a
// number. A key is only a way to spell an address: it is turned into the address first, and every
// check of who may do what is on the address.
package contacts

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

// File is the list's name at the instance's root. Only the core and the CLI read it: it is never
// part of what an agent's containers are given.
const File = "contacts.yaml"

// GuestPrefix opens the names of people the list does not have (whatsapp.Names): no key may.
const GuestPrefix = "guest-"

var (
	keyRe    = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)
	numberRe = regexp.MustCompile(`^\+?[1-9][0-9]{6,14}$`)
	groupRe  = regexp.MustCompile(`^[0-9]+(-[0-9]+)?@g\.us$`)
	// reserved are words the core's own lines use for someone else.
	reserved = map[string]bool{"you": true, "me": true, "someone": true, "all": true, "everyone": true, "here": true}
)

// Contact is one entry: a key and its address (+digits, or a group's id).
type Contact struct {
	Key     string `json:"key"`
	Address string `json:"address"`
	Group   bool   `json:"group,omitempty"`
}

// Book is a list as read, never changed after. A nil Book has no entries.
type Book struct {
	byKey map[string]string
	byAdr map[string]string
}

// Canonical is addr as the list keeps it: + and digits for a number, a group's id as it is; "" for
// neither.
func Canonical(addr string) string {
	addr = strings.TrimSpace(addr)
	switch {
	case groupRe.MatchString(addr):
		return addr
	case numberRe.MatchString(addr):
		return "+" + strings.TrimPrefix(addr, "+")
	}
	return ""
}

// Parse reads a list: `key: address` lines. One address a key, one key an address.
func Parse(b []byte) (*Book, error) {
	var doc yaml.Node
	if err := yaml.NewDecoder(bytes.NewReader(b)).Decode(&doc); err != nil {
		if len(bytes.TrimSpace(stripComments(b))) == 0 {
			return &Book{byKey: map[string]string{}, byAdr: map[string]string{}}, nil
		}
		return nil, fmt.Errorf("%s: %v", File, err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: it must be `key: \"+number\"` lines", File)
	}
	book := &Book{byKey: map[string]string{}, byAdr: map[string]string{}}
	pairs := doc.Content[0].Content
	for i := 0; i+1 < len(pairs); i += 2 {
		k, v := pairs[i], pairs[i+1]
		switch {
		case len(k.Value) < 2 || len(k.Value) > 31 || !keyRe.MatchString(k.Value):
			return nil, fmt.Errorf("%s:%d: a key must be lowercase words of letters and digits joined by single dashes, 2 to 31 characters", File, k.Line)
		case strings.HasPrefix(k.Value, GuestPrefix) || reserved[k.Value]:
			return nil, fmt.Errorf("%s:%d: key %q is reserved", File, k.Line, k.Value)
		case book.byKey[k.Value] != "":
			return nil, fmt.Errorf("%s:%d: key %q is there twice", File, k.Line, k.Value)
		}
		addr := ""
		if v.Kind == yaml.ScalarNode {
			addr = Canonical(v.Value)
		}
		if addr == "" {
			return nil, fmt.Errorf("%s:%d: %s needs an international phone number (\"+15551234567\", quoted) or a group's id (…@g.us)", File, v.Line, k.Value)
		}
		if other := book.byAdr[addr]; other != "" {
			return nil, fmt.Errorf("%s:%d: %s and %s are the same address", File, v.Line, other, k.Value)
		}
		book.byKey[k.Value], book.byAdr[addr] = addr, k.Value
	}
	return book, nil
}

func stripComments(b []byte) []byte {
	var out [][]byte
	for _, l := range bytes.Split(b, []byte("\n")) {
		if t := bytes.TrimSpace(l); len(t) > 0 && t[0] != '#' {
			out = append(out, t)
		}
	}
	return bytes.Join(out, []byte("\n"))
}

// Load reads root's list; nil when it has none.
func Load(root string) (*Book, error) {
	b, err := os.ReadFile(filepath.Join(root, File))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Address is key's address, "" for a key the list does not have.
func (b *Book) Address(key string) string {
	if b == nil {
		return ""
	}
	return b.byKey[key]
}

// Key is addr's key, "" for an address the list does not have.
func (b *Book) Key(addr string) string {
	if b == nil {
		return ""
	}
	return b.byAdr[Canonical(addr)]
}

// All is every entry, by key.
func (b *Book) All() []Contact {
	out := []Contact{}
	if b == nil {
		return out
	}
	for k, a := range b.byKey {
		out = append(out, Contact{Key: k, Address: a, Group: groupRe.MatchString(a)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Live is root's list kept as the file changes: read again each time it is asked for (it is a small
// file), and the last good one kept while the file cannot be read as one. Safe for concurrent use.
type Live struct {
	root string
	// bad is told each distinct reason the file was not taken.
	bad func(error)

	mu   sync.Mutex
	raw  []byte
	book *Book
	on   bool
	told string
	// was is what each key has named since the core started, kept when a key or the file goes away:
	// a group's address, or person. What a person approved for one group must not go to another's
	// members, so a group's key never names another. A person's may get their new number.
	was map[string]string
}

const person = "person"

// Watch opens root's list; bad is told why a version of the file was not taken (nil: nobody).
func Watch(root string, bad func(error)) *Live {
	l := &Live{root: root, bad: bad, was: map[string]string{}}
	l.Book() // what each key names from the start, before anyone asks
	return l
}

// names is what a contact's key names, as Live.was keeps it.
func (c Contact) names() string {
	if c.Group {
		return c.Address
	}
	return person
}

// Book is the list now; on is whether the instance has one at all. A file that never read well is
// an empty list, still on: people show as guests, never as numbers.
func (l *Live) Book() (book *Book, on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	raw, err := os.ReadFile(filepath.Join(l.root, File))
	if errors.Is(err, fs.ErrNotExist) {
		l.raw, l.book, l.on = nil, nil, false // taken away: no contact keys
		return nil, false
	}
	if err == nil && l.on && l.raw != nil && bytes.Equal(raw, l.raw) {
		return l.book, true
	}
	l.on = true
	var next *Book
	if err != nil {
		l.raw = nil // read again next time
		err = fmt.Errorf("%s could not be read: %w", File, err)
	} else {
		l.raw = raw
		next, err = Parse(raw)
	}
	if err == nil {
		for _, c := range next.All() {
			if w := l.was[c.Key]; w != "" && w != c.names() {
				err = fmt.Errorf("%s: %s named another group, or a person, since the core started: give this one a key of its own (or restart the core to take it as it is)", File, c.Key)
				break
			}
		}
	}
	if err != nil {
		if l.bad != nil && err.Error() != l.told {
			l.bad(err)
		}
		l.told = err.Error()
		return l.book, true
	}
	for _, c := range next.All() {
		l.was[c.Key] = c.names()
	}
	l.book, l.told = next, ""
	return l.book, true
}

// Secret is the 32 random bytes kept at path (0600), made the first time: what guest names are
// hashed with. Losing it only changes the guest names.
func Secret(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil && len(b) == 32 {
		return b, nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return b, os.WriteFile(path, b, 0o600)
}
