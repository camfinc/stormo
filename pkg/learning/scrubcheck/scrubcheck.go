// Package scrubcheck holds the checks a generic scrub rule's hit must pass besides its pattern:
// what RE2 cannot spell (a checksum, what stands before the hit). pkg/learning's scrubber and the
// needletail runtime's copy of its generic rules (internal/needletail/memory, parity-tested) both
// use them, so the two cannot drift. Standard library only: the runtime's memory package imports it.
//
// Each check takes the whole text and the hit's bounds, text[start:end], and says whether the hit
// is what its rule is after. A hit a check refuses stays as it is, for the next rule to look at.
package scrubcheck

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// RandomTail: a prefixed token's part after its first "_" looks generated (letters and digits, or
// both cases), so an identifier spelled with the prefix (acme_daily_report) is not a secret.
func RandomTail(text string, start, end int) bool {
	tail := text[start:end]
	tail = tail[strings.IndexByte(tail, '_')+1:]
	lower := strings.ContainsAny(tail, "abcdefghijklmnopqrstuvwxyz")
	upper := strings.ContainsAny(tail, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	digit := strings.ContainsAny(tail, "0123456789")
	return (digit && (lower || upper)) || (lower && upper)
}

// KeyTail: a hyphenated key's part after its first "-" (sk-…, sk-or-v1-…, sk-proj-…) holds a
// generated run: 16 or more letters and digits between its hyphens and underscores that mix
// digits with letters, or both cases a quarter each. A name spelled with the prefix is words:
// short runs (sk-2026-roadmap-notes, a stylesheet's sk-spinner-double-bounce), one case
// (sk-or-v1-XXXXXXXX… as a placeholder) or a few capitals (sk-ProjectAlphaReleaseNotes).
func KeyTail(text string, start, end int) bool {
	tail := text[start:end]
	tail = tail[strings.IndexByte(tail, '-')+1:]
	for _, run := range strings.FieldsFunc(tail, func(r rune) bool { return r == '-' || r == '_' }) {
		if len(run) < 16 {
			continue
		}
		var lower, upper, digit int
		for i := 0; i < len(run); i++ {
			switch c := run[i]; {
			case c >= 'a' && c <= 'z':
				lower++
			case c >= 'A' && c <= 'Z':
				upper++
			case isDigit(c):
				digit++
			}
		}
		if (digit > 0 && lower+upper > 0) || (lower*4 >= len(run) && upper*4 >= len(run)) {
			return true
		}
	}
	return false
}

// JWT: the hit's first part is a JSON Web Token's header, base64url (unpadded, as RFC 7515 spells
// it) of a JSON object that names its "alg". Text that only starts like one (eyJ…, the encoding of
// `{"`) and a dotted name are not.
func JWT(text string, start, end int) bool {
	head, _, _ := strings.Cut(text[start:end], ".")
	raw, err := base64.RawURLEncoding.DecodeString(head)
	if err != nil {
		return false
	}
	var header map[string]json.RawMessage
	if json.Unmarshal(raw, &header) != nil {
		return false
	}
	_, ok := header["alg"]
	return ok
}

// PersonalAddress: not a chat group's id (…@g.us, which names no person) nor an address on a
// domain reserved for examples and tests (RFC 2606, RFC 6761). A person's chat id
// (…@s.whatsapp.net) names their number, and stays an address.
func PersonalAddress(text string, start, end int) bool {
	domain := strings.ToLower(text[start:end])
	domain = domain[strings.LastIndexByte(domain, '@')+1:]
	if domain == "g.us" {
		return false
	}
	for _, d := range []string{"example.com", "example.net", "example.org"} {
		if domain == d || strings.HasSuffix(domain, "."+d) {
			return false
		}
	}
	for _, tld := range []string{".example", ".test", ".invalid", ".localhost"} {
		if strings.HasSuffix(domain, tld) {
			return false
		}
	}
	return true
}

// CardNumber: 14 to 19 digits that pass the Luhn check, and not an address's local part. A 13-digit
// run is an epoch in milliseconds far more often than a card (13-digit cards are retired). A random
// run still passes Luhn once in ten, so this thins the false hits; it does not end them.
func CardNumber(text string, start, end int) bool {
	if end < len(text) && text[end] == '@' {
		return false
	}
	if start > 1 {
		c, before := text[start-1], text[start-2]
		if c == '.' && isDigit(before) {
			return false // a decimal's fraction (0.14832554468791778)
		}
		if (c == '-' || c == '/' || c == '_') && (isDigit(before) || isLetter(before)) {
			return false // an id in a slug or a path (…/video/7665871620979821844, …-Mix-6799…)
		}
	}
	// Written in groups, a card has a group of four or more (4111 1111 …, 3782 822463 10005);
	// groups of two and three digits are coordinates and tables (… 598 495 569 495).
	if strings.ContainsAny(text[start:end], " -") {
		longest := 0
		for _, g := range strings.FieldsFunc(text[start:end], func(r rune) bool { return r == ' ' || r == '-' }) {
			longest = max(longest, len(g))
		}
		if longest < 4 {
			return false
		}
	}
	digits := make([]int, 0, 19)
	for _, c := range text[start:end] {
		if c >= '0' && c <= '9' {
			digits = append(digits, int(c-'0'))
		}
	}
	if len(digits) < 14 {
		return false
	}
	sum := 0
	for i, d := range digits {
		if (len(digits)-i)%2 == 0 {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}

// PhoneNumber: not the tail of a longer run (the phone pattern has no left edge, so it bites into
// one: a hash, an id, a timestamp's time after its "T", a number another rule let go), and written
// as a phone is: with a "+" or separators, or a bare run of 11 or 12 digits (a number with its
// country code). Shorter bare runs are counts, ids and epochs; an instance that wants its own bare
// national numbers adds a rule. A number right after an escaped line break (\n in JSON) stands alone;
// one right after another number (SVG path data, a table's row) or a decimal point is not one.
func PhoneNumber(text string, start, end int) bool {
	if start > 0 {
		c := text[start-1]
		if c >= '0' && c <= '9' {
			return false
		}
		word := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
		escape := (c == 'n' || c == 't' || c == 'r') && start > 1 && text[start-2] == '\\'
		if word && !escape && text[start] != '+' && text[start] != '(' {
			return false
		}
		// a decimal's fraction (473.01), or a number after another number (path data, tables). Not
		// what follows: a number written in groups (+57 300 123 45 67) goes on past the pattern.
		if (c == '.' || c == ' ') && isDigit(text[start]) && start > 1 && isDigit(text[start-2]) {
			return false
		}
		// a coordinate after an SVG path command (… 173 C 519 173 468, d="M 722 79.95)
		if c == ' ' && start > 3 && strings.IndexByte("MLHVCSQTAZmlhvcsqtaz", text[start-2]) >= 0 &&
			(text[start-3] == '"' || text[start-3] == ' ' && isDigit(text[start-4])) {
			return false
		}
	}
	if end+1 < len(text) && text[end] == '.' && isDigit(text[end+1]) {
		return false // it ends inside a decimal (… 256.419)
	}
	m := text[start:end]
	if m[0] != '+' && m[0] != '(' && strings.Contains(m, ".") {
		// one point and nothing else is a decimal (43758.5453, -469.862381); a point among spaces is
		// a list of decimals (path data: 26.667 594). A phone in points has two (415.555.0123).
		if strings.Count(m, ".") == 1 && !strings.ContainsAny(m, " \t\n\r\f\v-") || strings.ContainsAny(m, " \t\n\r\f\v") {
			return false
		}
	}
	if strings.ContainsAny(m, "+ \t\n\r\f\v.-") || strings.Contains(m, ")") {
		return true
	}
	n := 0
	for _, c := range m {
		if c >= '0' && c <= '9' {
			n++
		}
	}
	return n >= 11
}

// Encoded: the hit is part of an encoded blob (base64: an integrity hash, a data URI, a key), not
// text a person wrote: it lies inside a run of 40 or more base64 characters that, past the hit,
// still mixes capitals, small letters and digits, with few slashes (a path has one every few
// characters: a locator in /manage/booking/L3V5JI/passengers stays a hit). For personal data
// rules; a secret is often encoded itself.
func Encoded(text string, start, end int) bool {
	for i := start; i < end; i++ {
		if !isBase64(text[i]) {
			return false
		}
	}
	lo, hi := start, end
	for lo > 0 && isBase64(text[lo-1]) {
		lo--
	}
	for hi < len(text) && isBase64(text[hi]) {
		hi++
	}
	if hi-lo < 40 {
		return false
	}
	rest := text[lo:start] + text[end:hi]
	slashes := strings.Count(rest, "/")
	return slashes*20 <= hi-lo &&
		strings.ContainsAny(rest, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") &&
		strings.ContainsAny(rest, "abcdefghijklmnopqrstuvwxyz") &&
		strings.ContainsAny(rest, "0123456789")
}

// maxDrawing bounds how far Drawing looks for the string a hit is in.
const maxDrawing = 16 << 10

// Drawing: the hit is among a drawing's coordinates, which are digits, signs and single letters as
// phones and codes are: it lies in a quoted string that is SVG path data and nothing else (it opens
// with a move, and every command has the numbers it takes), or the numbers
// of a viewBox or points attribute. For personal data rules, as Encoded.
func Drawing(text string, start, end int) bool {
	lo := start - 1
	for ; lo >= 0 && start-lo <= maxDrawing && !isQuote(text[lo]); lo-- {
		if !isDrawing(text[lo]) {
			return false
		}
	}
	if lo < 0 || !isQuote(text[lo]) {
		return false
	}
	hi := start
	for ; hi < len(text) && hi-lo <= maxDrawing && text[hi] != text[lo]; hi++ {
		if !isDrawing(text[hi]) && !(text[hi] == '\\' && hi+1 < len(text) && text[hi+1] == text[lo]) {
			return false
		}
	}
	if hi >= len(text) || text[hi] != text[lo] || hi < end {
		return false
	}
	body := strings.TrimSpace(strings.TrimSuffix(text[lo+1:hi], "\\"))
	if body != "" && isLetter(body[0]) {
		return pathData(body)
	}
	n, rest := numbers(body)
	for i := 1; i < len(body); i++ {
		if body[i] == '-' && isDigit(body[i-1]) {
			return false // 415-555-0123: a phone's separator, not a minus sign
		}
	}
	return rest == "" && n >= 4 && drawingValue(text, lo)
}

// drawingValue: the quote at text[at] opens the value of an attribute that is bare numbers: viewBox
// (a constant may keep one: AVATAR_VIEWBOX) or points.
func drawingValue(text string, at int) bool {
	s := strings.TrimRight(text[:at], "\\")
	s = strings.TrimRight(strings.TrimSuffix(strings.TrimRight(s, " "), "{"), " ")
	if s == "" || s[len(s)-1] != '=' && s[len(s)-1] != ':' {
		return false
	}
	s = strings.TrimRight(strings.TrimRight(s[:len(s)-1], " "), "\\\"'")
	i := len(s)
	for i > 0 && (isLetter(s[i-1]) || isDigit(s[i-1]) || s[i-1] == '_' || s[i-1] == '-') {
		i--
	}
	name := strings.ToLower(s[i:])
	return name == "viewbox" || strings.HasSuffix(name, "_viewbox") || name == "points"
}

// pathArgs is how many numbers each path command takes, or a multiple of it (an arc's: arcs).
var pathArgs = map[byte]int{'M': 2, 'L': 2, 'H': 1, 'V': 1, 'C': 6, 'S': 4, 'Q': 4, 'T': 2, 'A': 7, 'Z': 0}

// pathData: s is SVG path data: a move, then at least one more command, each with its numbers.
func pathData(s string) bool {
	if s[0] != 'M' && s[0] != 'm' {
		return false
	}
	commands := 0
	for s != "" {
		per, ok := pathArgs[s[0]&^0x20]
		if !ok || !isLetter(s[0]) {
			return false
		}
		n, rest := numbers(s[1:])
		if per == 7 {
			n, rest = arcs(s[1:])
		}
		if per == 0 && n != 0 || per > 0 && (n == 0 || n%per != 0) {
			return false
		}
		s = rest
		commands++
	}
	return commands > 1
}

// arcs is numbers for an arc: two radii and a turn, two flags (0 or 1, which may be written together
// with what follows them), and a point.
func arcs(s string) (int, string) {
	for n := 0; ; n += 7 {
		rest, ok := upTo(s, 3)
		for range 2 {
			rest = strings.TrimLeft(rest, " ,\t\r\n")
			if ok = ok && rest != "" && (rest[0] == '0' || rest[0] == '1'); ok {
				rest = rest[1:]
			}
		}
		if ok {
			rest, ok = upTo(rest, 2)
		}
		if !ok {
			return n, strings.TrimLeft(s, " ,\t\r\n")
		}
		s = rest
	}
}

// upTo is s past its first n numbers; false when it has not as many.
func upTo(s string, n int) (string, bool) {
	for range n {
		var ok bool
		if s, ok = number(s); !ok {
			return s, false
		}
	}
	return s, true
}

// numbers counts the numbers s starts with, spaces and commas between them, and is what follows.
func numbers(s string) (int, string) {
	for n := 0; ; n++ {
		rest, ok := number(s)
		if !ok {
			return n, rest
		}
		s = rest
	}
}

// number is s past the number it starts with, and whether it does; spaces and commas before it go.
func number(s string) (string, bool) {
	s = strings.TrimLeft(s, " ,\t\r\n")
	i, digits, point := 0, 0, false
	if i < len(s) && s[i] == '-' {
		i++
	}
	for ; i < len(s) && (isDigit(s[i]) || s[i] == '.' && !point); i++ {
		if s[i] == '.' {
			point = true
		} else {
			digits++
		}
	}
	if digits == 0 {
		return s, false
	}
	return s[i:], true
}

func isQuote(c byte) bool { return c == '"' || c == '\'' || c == '`' }

// isDrawing: c may be in path data: a command, a number, what separates them. Not a "+": a phone has
// one, a coordinate need not.
func isDrawing(c byte) bool {
	return isDigit(c) || strings.IndexByte("MLHVCSQTAZmlhvcsqtaz ,.-\t\r\n", c) >= 0
}

func isBase64(c byte) bool { return isDigit(c) || isLetter(c) || c == '+' || c == '/' || c == '=' }

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
