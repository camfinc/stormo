package memory

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// Hyphenated API keys and bare JSON Web Tokens (the scrub's rules: learning.HyphenKeyPattern,
// learning.JWTPattern) never reach the memory and are masked where the runtime shows old text;
// names spelled like them are kept.
func TestKeysAndTokensRefused(t *testing.T) {
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	fake := "FAKEfakeFAKEfake0000"
	jwt := enc(`{"alg":"HS256","typ":"JWT"}`) + "." + enc(`{"sub":"acme-test-user"}`) + "." + enc("FAKE signature")
	toks := []string{"sk" + "-or-v1-" + strings.Repeat("0123456789abcdef", 4), "sk" + "-proj-" + fake + "_" + fake, "sk" + "-" + fake + fake, jwt}
	s := newStore(newHome(t, "", ""))
	for _, tok := range toks {
		if _, err := s.Save(SaveOptions{Text: "The API key is " + tok}); !errors.Is(err, ErrSecret) {
			t.Errorf("save of %s…: %v", tok[:6], err)
		}
		if got := MaskSecrets("key " + tok + ", mail ana@acme-mail.co"); got != "key [SECRET], mail ana@acme-mail.co" {
			t.Errorf("MaskSecrets = %q", got)
		}
	}
	for _, plain := range []string{"The report job is sk-daily-report-job-2024-final.", "Use the sk-spinner-double-bounce class.",
		"Tokens look like " + enc(`{"typ":"JWT"}`) + ".e30.c2ln here."} {
		if _, err := s.Save(SaveOptions{Text: plain, Force: true}); err != nil {
			t.Errorf("save of %q: %v", plain, err)
		}
	}
}
