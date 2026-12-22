package learning

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/camfinc/stormo/pkg/instance"
)

// b64 is base64url without padding, as API keys and JSON Web Tokens spell it.
func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// hyphenKeys are fake API keys in the hyphenated shapes providers issue (a router's sk-or-v1-<64
// hex>, project and service keys sk-proj-…, sk-ant-api03-…, a bare sk-<48>). Each is built from
// parts so no whole key sits in the source.
func hyphenKeys() []string {
	hex := strings.Repeat("0123456789abcdef", 4)
	fake := "FAKEfakeFAKEfake0000"
	return []string{
		"sk" + "-or-v1-" + hex,
		"sk" + "-proj-" + fake + "_" + fake + "-" + fake + "fake",
		"sk" + "-ant-api03-" + fake + "-" + fake + "_" + fake + "AA",
		"sk" + "-" + fake + fake + "FAKEfake",
		"sk" + "-svcacct-" + fake + fake,
	}
}

// fakeJWT is a JSON Web Token in its compact form (header.payload.signature) whose signature is
// no signature at all.
func fakeJWT(header string) string {
	return b64(header) + "." + b64(`{"sub":"acme-test-user","iat":1700000000}`) + "." + b64("FAKE signature, not a real one")
}

// Hyphenated API keys and bare JSON Web Tokens are secrets, whole: nothing of them is left, and
// their digits are not taken for a phone or a card.
func TestScrubKeysAndTokens(t *testing.T) {
	inst, err := instance.Load("../../examples/minimal")
	if err != nil {
		t.Fatal(err)
	}
	s := NewScrubber(inst)
	toks := append(hyphenKeys(), fakeJWT(`{"alg":"HS256","typ":"JWT"}`), fakeJWT(`{"typ":"JWT","alg":"RS256","kid":"k1"}`))
	for _, tok := range toks {
		for _, in := range []string{"the key is " + tok + " today", "API_KEY=" + tok, `{"token": "` + tok + `"}`, "?token=" + tok + "&x=1"} {
			want := strings.Replace(in, tok, "[SECRET]", 1)
			if text, f := s.Scrub(in); text != want || !slices.Equal(f, []string{"secret"}) {
				t.Errorf("%s…: %q %v, want %q", tok[:6], text, f, want)
			}
		}
	}
	// near misses: names spelled with the prefix, placeholders, a header that names no algorithm,
	// dotted names that start like a token
	for _, plain := range []string{
		"sk-daily-report-job-2024-final", "sk-spinner-double-bounce", "class=\"sk-folding-cube sk-cube1\"",
		"sk-or-v1-XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX", "set it to sk-proj-… or sk-ant-…", "risk-0123456789abcdefFAKEfake",
		"sk-2026-roadmap-review-notes-v2", "sk-ProjectAlphaReleaseNotes",
		fakeJWT(`{"typ":"JWT","kid":"k1"}`), "eyJustAName.config.yaml", b64(`{"alg":"HS256"}`) + "-not-a-token",
	} {
		if got, f := s.Scrub(plain); got != plain || len(f) != 0 {
			t.Errorf("false positive: %q scrubbed to %q %v", plain, got, f)
		}
	}
}

// The key and token rules redact only what no earlier rule took, so text that scrubbed one way
// before they existed scrubs the same way now: its ledger id holds, and so does a reviewer's
// rejection of it (rehydrate purges by the id of the scrubbed text). A key or token after
// "Bearer " stays one [SECRET] with its header, as the Bearer rule always made it. What changed on
// purpose: a bare key or token, of which the phone or card rule took digits before and the rest
// stayed, is one [SECRET] now; one used as an email's local part is [SECRET]@domain.
func TestScrubKeysKeepEarlierIDs(t *testing.T) {
	inst, err := instance.Load("../../examples/minimal")
	if err != nil {
		t.Fatal(err)
	}
	after := NewScrubber(inst)
	before := &Scrubber{}
	for _, r := range after.rules {
		if p := r.re.String(); p != HyphenKeyPattern && p != JWTPattern {
			before.rules = append(before.rules, r)
		}
	}
	if len(before.rules) != len(after.rules)-2 {
		t.Fatalf("the key and token rules are not the scrubber's rules")
	}
	toks := append(hyphenKeys(), fakeJWT(`{"alg":"HS256","typ":"JWT"}`))
	fake := "FAKEfakeFAKEfakeFAKEfake0000"
	earlier := []string{
		"token sk_" + fake, "token acme_" + fake, "tg 123456789:AA" + fake + fake, "Bearer " + fake,
		"mail ann@acme-mail.co", "card 4111 1111 1111 1111", "Call +1 415 555 0123", "order AB12CD34",
		"bot " + slackShaped()[0], "sk-daily-report-job-2024-final", "eyJustAName.config.yaml",
	}
	same := append([]string{}, earlier...)
	for _, tok := range toks {
		same = append(same, "Bearer "+tok, "Authorization: Bearer "+tok+" works",
			"curl -H 'Authorization:  Bearer\t"+tok+"' https://api.acme.test/v1")
		for _, e := range earlier {
			same = append(same, e+" with Bearer "+tok, "Bearer "+tok+" then "+e)
		}
	}
	for _, in := range same {
		b, bk := before.Scrub(in)
		a, ak := after.Scrub(in)
		if a != b || !slices.Equal(ak, bk) {
			t.Errorf("%q: scrubbed %q %v before the key rules, %q %v now", in, b, bk, a, ak)
		}
		for _, kind := range []Kind{KindMemory, KindUser} {
			if LearningID(kind, a) != LearningID(kind, b) {
				t.Errorf("%q: %s ledger id moved", in, kind)
			}
		}
	}
	// The shapes that changed, pinned.
	key, jwt := toks[0], toks[len(toks)-1]
	for in, want := range map[string]string{
		"the router uses " + key + " today":                 "the router uses [SECRET] today",
		"the router uses " + key + ", call +1 415 555 0123": "the router uses [SECRET], call [PHONE]",
		"write to " + key + "@acme-mail.co":                 "write to [SECRET]@acme-mail.co",
		"the session is " + jwt:                             "the session is [SECRET]",
	} {
		b, _ := before.Scrub(in)
		if a, _ := after.Scrub(in); a != want || a == b {
			t.Errorf("%q: %q now (want %q), %q before", in, a, want, b)
		}
	}
}
