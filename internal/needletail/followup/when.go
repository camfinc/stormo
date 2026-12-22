package followup

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	wallclock "github.com/camfinc/stormo/pkg/clock"
)

// ParseIn reads a delay as follow_up's `in` takes it: one or more <number><unit> parts ("10s",
// "90m", "2h", "3d", "1h30m", "10 seconds", "2 hours and 5 minutes"), units s, m, h and d (also
// sec(ond)s, min(ute)s, hour(s), day(s)), an optional leading "in". Days are 24 hours of elapsed
// time. Whether it is within the bounds is the caller's (MinDelay, MaxAhead).
func ParseIn(s string) (time.Duration, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	t = strings.TrimSpace(strings.TrimPrefix(t, "in "))
	if !inWholeRe.MatchString(t) {
		return 0, fmt.Errorf(`%q is not a delay: use "10s", "90m", "2h", "3d" (or "1h30m")`, s)
	}
	secs := 0.0
	for _, p := range inRe.FindAllStringSubmatch(t, -1) {
		n, err := strconv.ParseFloat(p[1], 64)
		if err != nil {
			return 0, fmt.Errorf("%q is not a delay", s)
		}
		secs += n * units[p[2]].Seconds()
	}
	if secs > 2*MaxAhead.Seconds() {
		return 0, fmt.Errorf("%q is more than %d days ahead", s, int(MaxAhead/(24*time.Hour)))
	}
	return time.Duration(secs * float64(time.Second)), nil
}

const unitAlt = `seconds|second|secs|sec|s|minutes|minute|mins|min|m|hours|hour|hrs|hr|h|days|day|d`

var (
	inRe      = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(` + unitAlt + `)`)
	inWholeRe = regexp.MustCompile(`^(?:\s*(?:and\s+|,\s*)?\d+(?:\.\d+)?\s*(?:` + unitAlt + `))+\s*$`)
	units     = map[string]time.Duration{
		"s": time.Second, "sec": time.Second, "secs": time.Second, "second": time.Second, "seconds": time.Second,
		"m": time.Minute, "min": time.Minute, "mins": time.Minute, "minute": time.Minute, "minutes": time.Minute,
		"h": time.Hour, "hr": time.Hour, "hrs": time.Hour, "hour": time.Hour, "hours": time.Hour,
		"d": 24 * time.Hour, "day": 24 * time.Hour, "days": 24 * time.Hour,
	}
)

// ParseAt reads a time as follow_up's `at` takes it, on the agent's wall clock loc: RFC 3339
// ("2026-10-25T09:00:00+02:00", its own offset), a date and time with none ("2026-10-25 09:00",
// read in loc), or a day and a clock: "today 18:00", "tomorrow 9am", "monday 14:00" (the next
// Monday, today when it is Monday and the time is still ahead), "next monday 9:30am" (never
// today), or a clock alone ("14:00", "9pm": today, or tomorrow once it has passed). Clocks are
// 9am, 9:30pm, 14:00, 14:00:30, noon and midnight. A wall time a daylight-saving change skips
// moves forward by the change in every zone (02:30 on the day clocks go from 02:00 to 03:00 is
// 03:30), and one it repeats is the first of the two, unless the first has passed and the second
// has not (now). A date and time may carry a zone after it, as a one-time job shows its time
// ("2027-03-13 15:00 CET", or an offset: "2027-03-13 15:00 +01:00"): it must be the zone loc shows
// at that wall time, and it says which of a repeated hour's two times is meant; any other zone is
// refused (an abbreviation names no zone for sure), as is a time loc's clocks skip.
func ParseAt(s string, now time.Time, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	raw := strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	if t, ok := dateTime(raw); ok {
		return wall(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), loc, now), nil
	}
	if t, ok, err := zoned(raw, now, loc); ok {
		return t, err
	}
	words := strings.Fields(strings.ToLower(raw))
	local := now.In(loc)
	day := local
	roll := 1 // days added when the time has passed today: a clock alone is tomorrow's
	i := 0
	next := len(words) > 0 && words[0] == "next"
	if next {
		i++
	}
	if i < len(words) {
		w := words[i]
		wd, isDay := weekdays[w]
		switch {
		case (w == "today" || w == "tomorrow") && !next:
			if w == "tomorrow" {
				day = local.AddDate(0, 0, 1)
			}
			roll = 0 // the day was named: a time gone is in the past, not moved
			i++
		case isDay:
			ahead := (int(wd) - int(local.Weekday()) + 7) % 7
			if next && ahead == 0 {
				ahead = 7
			}
			day = local.AddDate(0, 0, ahead)
			roll = 7 // that weekday is today and its time has gone: next week's
			if next {
				roll = 0
			}
			i++
		case next:
			return time.Time{}, atError(s)
		}
	}
	if i < len(words) && words[i] == "at" {
		i++
	}
	if i >= len(words) {
		return time.Time{}, atError(s)
	}
	h, m, sec, ok := clock(strings.Join(words[i:], ""))
	if !ok {
		return time.Time{}, atError(s)
	}
	t := wall(day.Year(), day.Month(), day.Day(), h, m, sec, loc, now)
	if !t.After(now) && roll > 0 {
		t = wall(day.Year(), day.Month(), day.Day()+roll, h, m, sec, loc, now)
	}
	return t, nil
}

// dateTime is a date and time with no zone, its components as written (in UTC: no zone of its own).
func dateTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// zonedRe is a date and time and a zone: an abbreviation ("CET") or an offset ("+01:00", "+0100",
// "-03", as a zone with no abbreviation shows it).
var zonedRe = regexp.MustCompile(`^(\S+(?:\s+\S+)?)\s+([A-Za-z]{1,6}|[+-]\d{2}(?::?\d{2})?)$`)

// zoned reads a date and time with a zone after it ("2027-03-13 15:00 CET"): the time loc shows
// so, with that abbreviation or that offset. ok is whether s has that form (else it is another).
func zoned(s string, now time.Time, loc *time.Location) (t time.Time, ok bool, err error) {
	g := zonedRe.FindStringSubmatch(s)
	if g == nil || strings.EqualFold(g[2], "am") || strings.EqualFold(g[2], "pm") {
		return time.Time{}, false, nil
	}
	c, isDate := dateTime(g[1])
	if !isDate {
		return time.Time{}, false, nil
	}
	shown := shownAs(c, loc)
	var names []string
	for _, at := range shown {
		name, off := at.Zone()
		if strings.EqualFold(g[2], name) || offsetIs(g[2], off) {
			return at, true, nil
		}
		names = append(names, name)
	}
	when := c.Format("2006-01-02 15:04")
	if len(shown) == 0 {
		moved := wall(c.Year(), c.Month(), c.Day(), c.Hour(), c.Minute(), c.Second(), loc, now)
		return time.Time{}, true, fmt.Errorf(`%q: your clock (%s) skips %s (a daylight-saving change): write the time without a zone (it is read as %s) or one your clock shows`, s, loc, when, moved.Format("2006-01-02 15:04 MST"))
	}
	if len(names) == 1 {
		return time.Time{}, true, fmt.Errorf(`%q: your clock (%s) shows %s as %s, not %s: write "%s %s" or the time without a zone (for another zone's time, RFC 3339 with its offset)`, s, loc, when, names[0], g[2], g[1], names[0])
	}
	return time.Time{}, true, fmt.Errorf(`%q: your clock (%s) shows %s twice (a daylight-saving change), as %s, not %s: write the one you mean`, s, loc, when, strings.Join(names, " or "), g[2])
}

// shownAs is the times loc's clock shows as c's components, soonest first: none for a time a
// daylight-saving change skips, two for one it repeats.
func shownAs(c time.Time, loc *time.Location) []time.Time {
	u := time.Date(c.Year(), c.Month(), c.Day(), c.Hour(), c.Minute(), c.Second(), 0, time.UTC)
	var shown []time.Time
	for h := -30; h <= 30; h += 6 { // every offset loc has near then (a zone is at most 14 hours off)
		_, off := u.Add(time.Duration(h) * time.Hour).In(loc).Zone()
		at := u.Add(-time.Duration(off) * time.Second).In(loc)
		if _, o := at.Zone(); o == off && !slices.ContainsFunc(shown, at.Equal) {
			shown = append(shown, at)
		}
	}
	slices.SortFunc(shown, func(a, b time.Time) int { return a.Compare(b) })
	return shown
}

// offsetIs is whether z is an offset ("+01:00", "+0100", "+01", "Z") of off seconds east of UTC.
func offsetIs(z string, off int) bool {
	if strings.EqualFold(z, "z") {
		return off == 0
	}
	g := offsetRe.FindStringSubmatch(z)
	if g == nil {
		return false
	}
	h, _ := strconv.Atoi(g[2])
	m, _ := strconv.Atoi(g[3])
	secs := (h*60 + m) * 60
	if g[1] == "-" {
		secs = -secs
	}
	return m < 60 && secs == off
}

var offsetRe = regexp.MustCompile(`^([+-])(\d{2})(?::?(\d{2}))?$`)

// wall is wallclock.Wall (pkg/clock): a wall time a daylight-saving change skips moves forward, one it repeats is
// the first unless now is between the two.
func wall(y int, mo time.Month, d, h, m, s int, loc *time.Location, now time.Time) time.Time {
	return wallclock.Wall(y, mo, d, h, m, s, loc, now)
}

func atError(s string) error {
	return fmt.Errorf(`%q is not a time: use RFC 3339 ("2026-10-25T09:00:00+02:00"), "2026-10-25 09:00", "tomorrow 9am", "monday 14:00", "today 18:30" or "21:00" (your time zone)`, s)
}

var weekdays = map[string]time.Weekday{
	"sunday": time.Sunday, "sun": time.Sunday, "monday": time.Monday, "mon": time.Monday, "tuesday": time.Tuesday, "tue": time.Tuesday,
	"tues": time.Tuesday, "wednesday": time.Wednesday, "wed": time.Wednesday, "thursday": time.Thursday, "thu": time.Thursday,
	"thurs": time.Thursday, "friday": time.Friday, "fri": time.Friday, "saturday": time.Saturday, "sat": time.Saturday,
}

var clockRe = regexp.MustCompile(`^(\d{1,2})(?::(\d{2}))?(?::(\d{2}))?(am|pm|a\.m\.|p\.m\.)?$`)

// clock is a time of day: 9am, 9:30pm, 14:00, 14:00:30, noon, midnight.
func clock(t string) (h, m, s int, ok bool) {
	switch t {
	case "noon", "midday":
		return 12, 0, 0, true
	case "midnight":
		return 0, 0, 0, true
	}
	g := clockRe.FindStringSubmatch(t)
	if g == nil {
		return 0, 0, 0, false
	}
	h, _ = strconv.Atoi(g[1])
	if g[2] != "" {
		m, _ = strconv.Atoi(g[2])
	}
	if g[3] != "" {
		s, _ = strconv.Atoi(g[3])
	}
	switch ampm := strings.ReplaceAll(g[4], ".", ""); ampm {
	case "am", "pm":
		if h < 1 || h > 12 {
			return 0, 0, 0, false
		}
		h %= 12
		if ampm == "pm" {
			h += 12
		}
	case "":
		if g[2] == "" { // a bare number is not a clock ("9" could be anything)
			return 0, 0, 0, false
		}
	}
	if h > 23 || m > 59 || s > 59 {
		return 0, 0, 0, false
	}
	return h, m, s, true
}

// Local is t as the agent reads it: "Sat 24 Oct 2026 14:00:10 CEST (Europe/Madrid)".
func Local(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format("Mon 2 Jan 2006 15:04:05 MST") + " (" + loc.String() + ")"
}
