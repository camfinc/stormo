// Package scrubcheck holds the checks a generic scrub rule's hit must pass besides its pattern:
// what RE2 cannot spell (a checksum, what stands before the hit). pkg/learning's scrubber and the
// needletail runtime's copy of its generic rules (internal/needletail/memory, parity-tested) both
// use them, so the two cannot drift. Standard library only: the runtime's memory package imports it.
//
// Each check takes the whole text and the hit's bounds, text[start:end], and says whether the hit
// is what its rule is after. A hit a check refuses stays as it is, for the next rule to look at.
package scrubcheck

import "strings"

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

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
