package scrubcheck

import (
	"strings"
	"testing"
)

// Drawing: digits in a drawing's coordinates are a phone or a code to the patterns; the same digits
// anywhere else, a drawing beside them included, stay what they look like.
func TestDrawing(t *testing.T) {
	for _, c := range []struct {
		text, hit string
		want      bool
	}{
		{`<path d="M140 210 300 1200L99 12Z" />`, "210 300 1200", true},
		{`d={'M12 5L7 9H22V40Z'}`, "L7", true},
		{"const p = `M 10 20 C 415 555 0123 40 50 60`", "415 555 0123", true},
		{`"<path d=\"M140 210 300 1200L99 12Z\"/>"`, "210 300 1200", true}, // inside JSON
		{`d="m-4.5 210 300 1200z"`, "210 300 1200", true},
		{`<svg viewBox="-760 415 555 0123">`, "415 555 0123", true},
		{`<polygon points="10,20 415 555 0123">`, "415 555 0123", true},
		{`<svg viewBox={"-760 415 555 0123"}>`, "415 555 0123", true},
		{`"<svg viewBox=\"-760 415 555 0123\">"`, "415 555 0123", true},
		{`const AVATAR_VIEWBOX = "-760 415 555 0123";`, "415 555 0123", true},
		// another attribute near one
		{`<svg viewBox="0 0 1 1" cc="4111 1111 1111 1111">`, "4111 1111 1111 1111", false},
		{`rewardPoints="415 555 0123 40"`, "415 555 0123", false},
		{`the points "10 415 555 0123"`, "415 555 0123", false},
		{`{"contact-points":"415 555 0123, 212 555 0142"}`, "415 555 0123", false},
		{`{"points":"415-555-0123, 212-555-0142"}`, "415-555-0123", false},
		{`<input paymentReviewBox="4111 1111 1111 1111">`, "4111 1111 1111 1111", false},
		{`rewardPoints=                 "4111 1111 1111 1111"`, "4111 1111 1111 1111", false},
		{`note="M 10 20 A 4111 1111 1111 1111"`, "4111 1111 1111 1111", false}, // no arc takes four
		{`d="M10 20A300 1200 0 0130 415"`, "300 1200", true},                   // an arc's flags glued to its point
		// one command, none, or a letter that opens no path
		{`d="M415 555 0123"`, "415 555 0123", false},
		{`tel="415 555 0123"`, "415 555 0123", false},
		{`"Z415 555 0123 L4"`, "415 555 0123", false},
		// a word, a "+", a code with another letter, an open quote
		{`"M10 20 L30 40 call 415 555 0123"`, "415 555 0123", false},
		{`"M10 20 L +1 415 555 0123 Z"`, "+1 415 555 0123", false},
		{`"M10 20 L30 40 K7MZ2P"`, "K7MZ2P", false},
		{`"MACHL7"`, "MACHL7", false},
		{`"M10 20 L 415 555 0123 40`, "415 555 0123", false},
		{`"M10 20 L 415 555 0123 Z"`, "415 555 0123", false}, // a line takes pairs
		{`"mall 415 555 0123"`, "415 555 0123", false},
		// beside a drawing, and with a quote only on one side
		{`<path d="M1 2L3 4Z"/> 415 555 0123 <path d="M1 2L3 4Z"/>`, "415 555 0123", false},
		{`it's M10 20 L 415 555 0123 z`, "415 555 0123", false},
		{"415 555 0123", "415 555 0123", false},
	} {
		start := strings.Index(c.text, c.hit)
		if got := Drawing(c.text, start, start+len(c.hit)); got != c.want {
			t.Errorf("Drawing(%q in %q) = %v, want %v", c.hit, c.text, got, c.want)
		}
	}
}
