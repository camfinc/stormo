package learning

import (
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/learning/scrubcheck"
)

// PII scrubber for anything that crosses from runtime (S3) into git. Deliberately over-eager: a
// redacted learning can be rewritten by a human, a leaked identity number cannot be un-committed.
// Over-eager is not blind, though: a hit must look like what its rule is after (scrubcheck), or
// colours, epochs, ids and identifiers flag what holds no personal data and hold it for a person.

type scrubRule struct {
	kind    string
	re      *regexp.Regexp
	require []*regexp.Regexp // every one must also match the hit (RE2 has no lookaheads)
	// valid, when set, must also hold for the hit at text[start:end]: the checks RE2 cannot spell
	// (a checksum, what stands before the hit). A hit it refuses stays as it is for the next rule.
	valid func(text string, start, end int) bool
}

// Scrubber redacts with the engine's generic rules plus the instance's token prefixes and rules.
type Scrubber struct {
	rules []scrubRule
	// open are the kinds the instance lets through masked (scrub.kinds, lessons: mask).
	open map[string]bool
}

var nonAlnum = regexp.MustCompile(`[^a-zA-Z0-9]`)

// SlackTokenPattern is the generic secret rule for Slack's hyphenated tokens (xoxb-…, xoxp-…,
// xoxa-…, xoxr-…, xoxe-…, xoxe.xoxp-…, xoxc-…, xoxd-…, xoxs-…, xapp-…). The older underscore
// spelling (xoxb_…) stays in the prefix rule.
const SlackTokenPattern = `\b(?:(?:xoxe\.)?xox[abcdeprs]|xapp)-[A-Za-z0-9-]{10,}`

// HyphenKeyPattern is the generic secret rule for API keys spelled with a hyphen after "sk": a
// bare sk-<random>, and those with a kind before the random part (sk-or-v1-…, sk-proj-…,
// sk-ant-api03-…, sk-svcacct-…). The underscore spelling (sk_…) stays in the prefix rule. Its hit
// must have a generated run (scrubcheck.KeyTail), so a name spelled with the prefix is no key.
const HyphenKeyPattern = `\bsk-[A-Za-z0-9_-]{20,}`

// JWTPattern is the generic secret rule for a JSON Web Token in its compact form,
// header.payload.signature, each part base64url; the header of a JSON object opens with eyJ. Its
// hit's header must decode to JSON naming an "alg" (scrubcheck.JWT).
const JWTPattern = `\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`

// NewScrubber builds the rules for an instance (stormo.yaml scrub: token_prefixes, rules). The
// instance's patterns were validated when it loaded.
func NewScrubber(inst *instance.Instance) *Scrubber {
	prefixes := []string{}
	for _, p := range inst.ScrubTokenPrefixes {
		prefixes = append(prefixes, nonAlnum.ReplaceAllString(p, ""))
	}
	prefixes = append(prefixes, "sk", "pk", "rk", "ghp", "gho", "xox[abpr]")
	rules := []scrubRule{
		{kind: "secret", re: regexp.MustCompile(`\b(?:` + strings.Join(prefixes, "|") + `)_[A-Za-z0-9_-]{10,}\b`), valid: scrubcheck.RandomTail},
		{kind: "secret", re: regexp.MustCompile(`\b\d{8,10}:AA[A-Za-z0-9_-]{30,}\b`)}, // Telegram bot token
		{kind: "secret", re: regexp.MustCompile(`\bBearer\s+[A-Za-z0-9._-]{16,}`)},
		// Slack tokens as Slack spells them: bot, user, workspace, refresh, rotating (xoxe-, xoxe.xoxp-),
		// browser and legacy session tokens, and app-level tokens (xapp-). Not xoxo- (a word). After
		// the rules that came before it, so text they redacted keeps its scrub and its ledger id
		// ("Bearer xoxb-…" stays one [SECRET]); before email, card and phone, which would take parts.
		{kind: "secret", re: regexp.MustCompile(SlackTokenPattern)},
		// Hyphenated API keys (sk-or-v1-…, sk-proj-…, sk-…) and bare JSON Web Tokens, as the Slack
		// rule: after the rules before them, so what they redacted keeps its scrub and its ledger id
		// ("Bearer eyJ…" and "Bearer sk-…" stay one [SECRET]); before email, card and phone, which
		// would take parts.
		{kind: "secret", re: regexp.MustCompile(HyphenKeyPattern), valid: scrubcheck.KeyTail},
		{kind: "secret", re: regexp.MustCompile(JWTPattern), valid: scrubcheck.JWT},
		{kind: "email", re: regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`), valid: scrubcheck.PersonalAddress},
		{kind: "card", re: regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`), valid: scrubcheck.CardNumber},
		{kind: "phone", re: regexp.MustCompile(`(?:\+\d{1,3}[\s.-]?)?\(?\d{2,4}\)?[\s.-]?\d{3,4}[\s.-]?\d{3,4}\b`), valid: scrubcheck.PhoneNumber},
	}
	for _, r := range inst.ScrubRules {
		rule := scrubRule{kind: r.Kind, re: regexp.MustCompile(r.Pattern)}
		for _, q := range r.Require {
			rule.require = append(rule.require, regexp.MustCompile(q))
		}
		rules = append(rules, rule)
	}
	// a kind the instance says is no personal data of its (scrub.kinds: off); never a secret
	rules = slices.DeleteFunc(rules, func(r scrubRule) bool { return r.kind != "secret" && inst.ScrubKinds[r.kind].Off })
	open := map[string]bool{}
	for k, c := range inst.ScrubKinds {
		if c.MaskLessons {
			open[k] = true
		}
	}
	return &Scrubber{rules: rules, open: open}
}

// Scrub returns the redacted text and the sorted finding kinds.
func (s *Scrubber) Scrub(input string) (string, []string) {
	found := map[string]bool{}
	text := s.scrub(input, func(kind, _ string) { found[kind] = true })
	if len(s.open) > 0 {
		// The rules look one after another, so an open kind may have masked part of something that must
		// hold what carries it (a phone number in an address): that is still reported, and a secret is
		// masked whole.
		for _, h := range s.held(input) {
			if h == "secret" {
				text = s.whole(input)
			}
			found[h] = true
		}
	}
	kinds := make([]string, 0, len(found))
	for k := range found {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return text, kinds
}

// held are the kinds that hold what carries them which input has as it was written.
func (s *Scrubber) held(input string) []string {
	var out []string
	for _, r := range s.rules {
		if !s.open[r.kind] && !slices.Contains(out, r.kind) && len(r.spans(input)) > 0 {
			out = append(out, r.kind)
		}
	}
	return out
}

// whole is input with everything any rule finds in it as written masked, what overlaps as one: a
// secret when part of it is.
func (s *Scrubber) whole(input string) string {
	type span struct {
		lo, hi int
		kind   string
	}
	var all []span
	for _, r := range s.rules {
		for _, loc := range r.spans(input) {
			all = append(all, span{loc[0], loc[1], r.kind})
		}
	}
	slices.SortStableFunc(all, func(a, b span) int { return a.lo - b.lo })
	var b strings.Builder
	last := 0
	for i := 0; i < len(all); {
		cur := all[i]
		for i++; i < len(all) && all[i].lo < cur.hi; i++ {
			cur.hi = max(cur.hi, all[i].hi)
			if all[i].kind == "secret" {
				cur.kind = "secret"
			}
		}
		b.WriteString(input[last:cur.lo] + "[" + strings.ToUpper(cur.kind) + "]")
		last = cur.hi
	}
	return b.String() + input[last:]
}

// spans are where the rule finds something in text.
func (r scrubRule) spans(text string) [][]int {
	var out [][]int
	for _, loc := range r.re.FindAllStringIndex(text, -1) {
		if r.hit(text, loc[0], loc[1]) {
			out = append(out, loc)
		}
	}
	return out
}

// Hidden is a text Scrub replaces, and the kind it was found as.
type Hidden struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// Hidden lists what Scrub would replace in input, in the order the rules find it, each once: for a
// person deciding whether the agent's own text may go where the scrubbed copy would.
func (s *Scrubber) Hidden(input string) []Hidden {
	out := []Hidden{}
	seen := map[Hidden]bool{}
	s.scrub(input, func(kind, m string) {
		if h := (Hidden{Kind: kind, Text: m}); !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	})
	return out
}

func (s *Scrubber) scrub(input string, found func(kind, match string)) string {
	text := input
	for _, r := range s.rules {
		var b strings.Builder
		last, replaced := 0, false
		for _, loc := range r.re.FindAllStringIndex(text, -1) {
			if r.hit(text, loc[0], loc[1]) {
				found(r.kind, text[loc[0]:loc[1]])
				b.WriteString(text[last:loc[0]])
				b.WriteString("[" + strings.ToUpper(r.kind) + "]")
				last, replaced = loc[1], true
			}
		}
		if replaced {
			b.WriteString(text[last:])
			text = b.String()
		}
	}
	return text
}

func (r scrubRule) hit(text string, start, end int) bool {
	m := text[start:end]
	for _, q := range r.require {
		if !q.MatchString(m) {
			return false
		}
	}
	if r.kind != "secret" && (scrubcheck.Encoded(text, start, end) || scrubcheck.Drawing(text, start, end)) {
		return false // inside an integrity hash, a data URI or a drawing, not something a person wrote
	}
	return r.valid == nil || r.valid(text, start, end)
}
