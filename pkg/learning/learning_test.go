package learning

import (
	"slices"
	"strings"
	"testing"

	"github.com/camfinc/stormo/pkg/engine"
	"github.com/camfinc/stormo/pkg/instance"
)

// sect is a delimited memory format, as Hermes' (budgets count the delimiters).
const sect = engine.Delimited("\n§\n")

func TestParseAndPack(t *testing.T) {
	if got := ParseEntries(sect, "a\n§\n b \n§\n\n§\n"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("ParseEntries = %v", got)
	}
	kept, dropped := Pack(sect, []string{"aaaa", "bbbb", "cc"}, 9)
	if !slices.Equal(kept, []string{"aaaa", "cc"}) || !slices.Equal(dropped, []string{"bbbb"}) {
		t.Errorf("Pack = %v %v", kept, dropped)
	}
}

func TestBudgetsCountUTF16Units(t *testing.T) {
	// Budgets count UTF-16 code units: an emoji is two.
	if UTF16Len("🚨a") != 3 || UTF16Len("ñ") != 1 {
		t.Errorf("UTF16Len = %d, %d", UTF16Len("🚨a"), UTF16Len("ñ"))
	}
}

func TestMergeHot(t *testing.T) {
	entries, purged, deferred := MergeHot(sect, []string{"live one", "bad entry"}, []string{"seed one", "seed two that is long"},
		map[string]bool{Normalize("Bad   Entry"): true}, 40, 0.5)
	if !slices.Equal(purged, []string{"bad entry"}) || !slices.Equal(entries, []string{"live one", "seed one"}) || !slices.Equal(deferred, []string{"seed two that is long"}) {
		t.Errorf("entries=%v purged=%v deferred=%v", entries, purged, deferred)
	}
}

func TestNormalizeFoldsUnicodeWhitespace(t *testing.T) {
	if got := Normalize("  Hello  Mundo\n "); got != "hello mundo" {
		t.Errorf("Normalize = %q", got)
	}
}

func TestScrub(t *testing.T) {
	inst, err := instance.Load("../../examples/minimal")
	if err != nil {
		t.Fatal(err)
	}
	s := NewScrubber(inst)
	text, findings := s.Scrub("Call +1 415 555 0123, order AB12CD34, mail ann@acme-mail.co, token acme_testFAKEtoken0000")
	for _, leak := range []string{"555", "AB12CD34", "ann@", "testFAKE"} {
		if strings.Contains(text, leak) {
			t.Errorf("%q left in %q", leak, text)
		}
	}
	if !slices.Equal(findings, []string{"email", "order-id", "phone", "secret"}) {
		t.Errorf("findings = %v", findings)
	}
	hidden := s.Hidden("Call +1 415 555 0123, order AB12CD34, mail ann@acme-mail.co, token acme_testFAKEtoken0000; again ann@acme-mail.co")
	want := []Hidden{{"secret", "acme_testFAKEtoken0000"}, {"email", "ann@acme-mail.co"}, {"phone", "+1 415 555 0123"}, {"order-id", "AB12CD34"}}
	if !slices.Equal(hidden, want) {
		t.Errorf("hidden = %v, want %v (in rule order, each once)", hidden, want)
	}
	plain := "Deals for the next 2 days, grouped by close date; bump after 2 hours."
	if got, f := s.Scrub(plain); got != plain || len(f) != 0 {
		t.Errorf("ordinary text changed: %q %v", got, f)
	}
	// require: eight capitals without a digit are a word, not an order id.
	if got, f := s.Scrub("URGENT: call ABSOLUTE"); got != "URGENT: call ABSOLUTE" || len(f) != 0 {
		t.Errorf("false positive: %q %v", got, f)
	}
}

// Shapes that are not PII stay as they are, through every rule in turn (a hit one rule lets go is
// the next rule's text): epochs in milliseconds and seconds, integer limits, ids, hashes, colours,
// identifiers spelled with a token prefix, chat group ids, and addresses on reserved domains.
func TestScrubLeavesLookalikes(t *testing.T) {
	inst, err := instance.Load("../../examples/minimal")
	if err != nil {
		t.Fatal(err)
	}
	s := NewScrubber(inst)
	for _, plain := range []string{
		"due: 1790000000000", "created_ms=1796775315000", "since 1700000000",
		"MAX = 2147483647; MOD = 4294967296", "h0 = 67452301", "ratio 7272727272727273",
		"post_id 7705854012591049998", "out/20261209T002906.960.md", `<path d="M 722 79.95 C 519 173 468 173 417 173 C 402.6 515.72 473.01 561 473.43"/>`, `d="M196.745,103.125 256.419,201.2"`, "id ap_1a1ea4c5123456789", "sha b3134772217ab0c", "colour #F8FAFC on #061D41",
		"job acme_daily_report_v_two", "group 120000000000000001@g.us", "write to staff@example.com",
		"mail pat@agency.example or old@gone.test", "user 675791900 joined",
		// decimals: a noise constant, a gradient matrix, path data
		"x = Math.sin(n * 12.9898 + 78.233) * 43758.5453;", `gradientTransform="matrix(-469.862381,-396.772677,396.772677,560.815714)"`,
		"c0,0 396,26.667 594,10c196.008,-16.499 614,-130 614,-130",
		// ids in slugs, paths and fractions; coordinates in groups of three
		"tiktok.com/music/Some-Tune-Remix-6799426662028036097", "tiktok.com/@someone/video/7665871620979821844",
		`"rate": 0.14832554468791778`, "C 629.99 490.84 598 495 569 495 C 518.33", "483 598 C 509 598 535 598 561 598 C 573.76",
		// an integrity hash
		`"sha512-DvnJiIbUpnoBlBJCpnsK0yRoR5X8iCumCFvmwVfk+ijSM6mX3W4DRa8xyg3m5B9EQi/4155550123+bH2hGQV43eOw=="`,
	} {
		if got, f := s.Scrub(plain); got != plain || len(f) != 0 {
			t.Errorf("%q scrubbed to %q %v", plain, got, f)
		}
	}
}

// Real shapes are still caught, including where the old rules caught them by accident.
func TestScrubKeepsRealShapes(t *testing.T) {
	inst, err := instance.Load("../../examples/minimal")
	if err != nil {
		t.Fatal(err)
	}
	s := NewScrubber(inst)
	for in, kind := range map[string]string{
		"card 4111 1111 1111 1111 on file":                   "card",
		"card 4111111111111111":                              "card",
		"amex 378282246310005":                               "card",
		"call +1 415 555 0123":                               "phone",
		`"text":"hi\n+1 415 555 0123"`:                       "phone", // after a JSON escape: the "n" is not a word
		"call 415-555-0123":                                  "phone",
		"call 415.555.0123.":                                 "phone", // the sentence's full stop
		"tel 415-555-0123, 415-555-0199":                     "phone", // a list of phones is phones
		"tel 415-555-0123,415-555-0199":                      "phone",
		"to +14155550123,+14155550199":                       "phone",
		"WhatsApp: +57 300 123 4567":                         "phone", // in groups, past what the pattern covers
		"Contacto: +57 604 444 55 66":                        "phone",
		`"text":"hi\n415-555-0123"`:                          "phone",
		"call (415) 555-0123":                                "phone",
		"whatsapp 14155550123":                               "phone", // bare, with its country code
		"token acme_testFAKEtoken0000":                       "secret",
		"token sk_live0FAKE00000000":                         "secret",
		"mail ann@acme-mail.co":                              "email",
		"chat 14155550123@s.whatsapp.net":                    "email", // a person's chat id names their number
		"card 4111-1111-1111-1111":                           "card",
		"amex 3782 822463 10005":                             "card",
		"card no. 4111111111111111":                          "card",
		"call 415.555.0123":                                  "phone",
		"call 415-555.0123":                                  "phone",
		"see /manage/booking/AbcDef/+14155550123/passengers": "phone", // a path is not a blob
	} {
		if got, f := s.Scrub(in); !slices.Equal(f, []string{kind}) {
			t.Errorf("%q: %q %v, want %s", in, got, f, kind)
		}
	}
}

// slackShaped are fake tokens in the shapes Slack issues (bot, user, app-level, workspace, refresh,
// rotating, browser session, legacy) and the old underscore spelling. Each is built from parts so
// no whole token sits in the source.
func slackShaped() []string {
	digits, fake := "123456789012-1234567890123", "FAKEfakeFAKEfakeFAKEfake"
	return []string{
		"xox" + "b-" + digits + "-" + fake,
		"xox" + "p-" + digits + "-123456789012-" + fake + "0000",
		"xox" + "a-2-" + digits + "-" + fake,
		"xox" + "r-" + digits + "-" + fake,
		"xox" + "e-1-" + digits + "-" + fake,
		"xox" + "e.xoxp-1-" + digits + "-" + fake,
		"xox" + "c-" + digits + "-" + fake,
		"xox" + "s-" + digits + "-" + fake,
		"xap" + "p-1-A0123456789-" + digits + "-" + fake,
		"xox" + "b_" + fake, // the old underscore form still matches
	}
}

// Slack tokens as Slack spells them (xoxb-…, xoxe.xoxp-…, xapp-…) are secrets to the scrub, whole:
// nothing of the token is left, and its digits are not taken for a phone or a card.
func TestScrubSlackTokens(t *testing.T) {
	inst, err := instance.Load("../../examples/minimal")
	if err != nil {
		t.Fatal(err)
	}
	s := NewScrubber(inst)
	for _, tok := range slackShaped() {
		text, findings := s.Scrub("the bot uses " + tok + " today")
		if text != "the bot uses [SECRET] today" || !slices.Equal(findings, []string{"secret"}) {
			t.Errorf("%s: %q %v", tok[:5], text, findings)
		}
	}
	for _, plain := range []string{"xoxo-from-the-team", "the xoxb- prefix names a bot token", "xapp-", "maxoxb-abcdefghijklmnop"} {
		if got, f := s.Scrub(plain); got != plain || len(f) != 0 {
			t.Errorf("false positive: %q %v", got, f)
		}
	}
}

// The Slack rule redacts only what no earlier rule took, so text that scrubbed one way before the
// rule existed scrubs the same way now: its ledger id holds, and so does a reviewer's rejection of
// it (rehydrate purges by the id of the scrubbed text). A Slack token after "Bearer " stays one
// [SECRET] with its header, as the Bearer rule always made it. Two shapes changed on purpose (no
// live ledger held either when the rule came): a bare Slack token, whose digits the phone or card
// rule took and whose letters stayed, is one [SECRET] now; and a Slack token used as an email's
// local part is [SECRET]@domain, no longer [EMAIL].
func TestScrubSlackKeepsEarlierIDs(t *testing.T) {
	inst, err := instance.Load("../../examples/minimal")
	if err != nil {
		t.Fatal(err)
	}
	after := NewScrubber(inst)
	before := &Scrubber{}
	for _, r := range after.rules {
		if r.re.String() != SlackTokenPattern {
			before.rules = append(before.rules, r)
		}
	}
	if len(before.rules) != len(after.rules)-1 {
		t.Fatalf("the Slack rule is not one of the scrubber's rules")
	}
	toks := slackShaped()
	hyphen, underscore := toks[:len(toks)-1], toks[len(toks)-1]
	fake := "FAKEfakeFAKEfakeFAKEfake0000"
	earlier := []string{
		"token sk_" + fake, "token acme_" + fake, "old " + underscore, "tg 123456789:AA" + fake + fake,
		"Bearer " + fake, "Authorization: Bearer abc.def-" + fake, "mail ann@acme-mail.co", "card 4111 1111 1111 1111",
		"Call +1 415 555 0123", "order AB12CD34", "xoxo-from-the-team", "the xoxb- prefix names a bot token",
	}
	same := append([]string{}, earlier...)
	for _, tok := range hyphen {
		same = append(same, "Bearer "+tok, "Authorization: Bearer "+tok+" works",
			"curl -H 'Authorization:  Bearer\t"+tok+"' https://slack.com/api/x")
		for _, e := range earlier {
			same = append(same, e+" with Bearer "+tok, "Bearer "+tok+" then "+e, e+"\nBearer "+tok+"\n"+e)
		}
	}
	for _, in := range same {
		b, bk := before.Scrub(in)
		a, ak := after.Scrub(in)
		if a != b || !slices.Equal(ak, bk) {
			t.Errorf("%q: scrubbed %q %v before the Slack rule, %q %v now", in, b, bk, a, ak)
		}
		for _, kind := range []Kind{KindMemory, KindUser} {
			if LearningID(kind, a) != LearningID(kind, b) {
				t.Errorf("%q: %s ledger id moved", in, kind)
			}
		}
	}
	// The shapes that changed, pinned.
	bot := hyphen[0]
	for in, want := range map[string]string{
		"the bot uses " + bot + " today":                 "the bot uses [SECRET] today",
		"the bot uses " + bot + ", call +1 415 555 0123": "the bot uses [SECRET], call [PHONE]",
		"write to " + bot + "@example.com":               "write to [SECRET]@example.com",
	} {
		b, _ := before.Scrub(in)
		if a, _ := after.Scrub(in); a != want || a == b {
			t.Errorf("%q: %q now (want %q), %q before", in, a, want, b)
		}
	}
}

// Where kinds are let through masked, what holds a lesson still does when one of them masked part of
// it: a secret, masked whole, and a kind left at its default.
func TestHeldUnderMaskedKinds(t *testing.T) {
	inst := &instance.Instance{ScrubRules: []instance.ScrubRule{{Kind: "secret", Pattern: `PIN-[0-9]{4,11}`}, {Kind: "secret", Pattern: `https://meet\.test/[0-9]+\?pwd=[A-Za-z0-9]+`}},
		ScrubKinds: map[string]instance.ScrubKind{"phone": {MaskLessons: true}, "email": {MaskLessons: true}}}
	for in, want := range map[string]string{
		"PIN-15551234567": "[SECRET]", "mail alice.smith+PIN-1234@company.co": "mail [SECRET]", "PIN-1234": "[SECRET]",
		"Bearer abcdefghijklmnop https://meet.test/12345678901?pwd=AbCdEf123456":      "[SECRET] [SECRET]",
		"join https://meet.test/12345678901?pwd=AbCdEf123456 or call +1 415 555 0123": "join [SECRET] or call [PHONE]",
	} {
		if text, kinds := NewScrubber(inst).Scrub(in); text != want || !slices.Equal(inst.Holds(kinds), []string{"secret"}) {
			t.Errorf("%q: %q %v", in, text, kinds)
		}
	}
	inst.ScrubKinds = map[string]instance.ScrubKind{"email": {MaskLessons: true}}
	if text, kinds := NewScrubber(inst).Scrub("Contact 15551234567@s.whatsapp.net"); text != "Contact [EMAIL]" || !slices.Equal(inst.Holds(kinds), []string{"phone"}) {
		t.Errorf("a phone in an address: %q %v", text, kinds)
	}
	if text, kinds := NewScrubber(inst).Scrub("Write to ana@acme-mail.co"); text != "Write to [EMAIL]" || len(inst.Holds(kinds)) != 0 {
		t.Errorf("an address alone: %q %v", text, kinds)
	}
}
