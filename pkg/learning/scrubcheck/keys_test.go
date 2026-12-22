package scrubcheck

import (
	"encoding/base64"
	"strings"
	"testing"
)

// KeyTail: a key has a generated run past its prefix; a name spelled with the prefix has words.
func TestKeyTail(t *testing.T) {
	hex := strings.Repeat("0123456789abcdef", 4)
	for _, c := range []struct {
		hit  string
		want bool
	}{
		{"sk" + "-or-v1-" + hex, true},
		{"sk" + "-proj-FAKEfake_FAKEfakeFAKEfake0000", true}, // the run after the underscore
		{"sk" + "-FAKEfakeFAKEfakeFAKEfake", true},           // both cases, a quarter each
		{"sk" + "-ab12cd34ef56gh78", true},                   // 16, digits and letters
		{"sk" + "-ab12cd34ef56gh7", false},                   // 15
		{"sk-daily-report-job-2024-final", false},
		{"sk-2026-roadmap-review-notes-v2", false},
		{"sk-spinner-double-bounce", false},
		{"sk-or-v1-XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX", false},
		{"sk-ProjectAlphaReleaseNotes", false}, // capitals for words only
		{"sk-0000000000000000000000", false},   // digits alone
	} {
		text := "key " + c.hit + " here"
		if got := KeyTail(text, 4, 4+len(c.hit)); got != c.want {
			t.Errorf("KeyTail(%q) = %v, want %v", c.hit, got, c.want)
		}
	}
}

// JWT: the header decodes to JSON naming its algorithm.
func TestJWT(t *testing.T) {
	enc := base64.RawURLEncoding.EncodeToString
	for _, c := range []struct {
		hit  string
		want bool
	}{
		{enc([]byte(`{"alg":"HS256","typ":"JWT"}`)) + ".e30.c2ln", true},
		{enc([]byte(`{"typ":"JWT","alg":"none"}`)) + ".e30.c2ln", true},
		{enc([]byte(`{"typ":"JWT","kid":"k1"}`)) + ".e30.c2ln", false},      // no alg
		{enc([]byte(`{"alg" "HS256"}`)) + ".e30.c2ln", false},               // not JSON
		{enc([]byte(`["alg","HS256"]`)) + ".e30.c2ln", false},               // not an object
		{enc([]byte(`{"alg":"HS256"}`)) + "x.e30.c2ln", false},              // not base64url
		{base64.URLEncoding.EncodeToString([]byte(`{"alg":"HS2"}`)), false}, // padded
	} {
		if got := JWT(c.hit, 0, len(c.hit)); got != c.want {
			t.Errorf("JWT(%q) = %v, want %v", c.hit, got, c.want)
		}
	}
}
