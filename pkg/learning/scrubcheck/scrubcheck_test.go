package scrubcheck

import (
	"strings"
	"testing"
)

// Encoded: a code inside an integrity hash is part of the hash; the same code in a path, however
// long the path, or in a sentence is text a person wrote.
func TestEncoded(t *testing.T) {
	for _, c := range []struct {
		text, hit string
		want      bool
	}{
		{`"sha512-DvnJiIbUpnoBlBJCpnsK0yRoR5X8iCumCFvmwVfk+ijSM6mX3W4DRa8xyg3m5B9EQi/K7MZ2P+bH2hGQV43eOw=="`, "K7MZ2P", true},
		{"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mK7MZ2PwAAAgMBAQ", "K7MZ2P", true},
		{"https://air.example/reservations/manage/booking/K7MZ2P/passengers/details", "K7MZ2P", false},
		{"https://air.example/manage?locator=K7MZ2P&lastname=doe", "K7MZ2P", false},
		{"your code is K7MZ2P, see you on board", "K7MZ2P", false},
		{"ALLCAPSRUNWITHOUTANYSMALLLETTERSATALLK7MZ2PANDMORE", "K7MZ2P", false}, // no small letters past the hit
	} {
		start := strings.Index(c.text, c.hit)
		if got := Encoded(c.text, start, start+len(c.hit)); got != c.want {
			t.Errorf("Encoded(%q in %q) = %v, want %v", c.hit, c.text, got, c.want)
		}
	}
}
