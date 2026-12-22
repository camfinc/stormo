package followup_test

import (
	"strings"
	"testing"
	"time"

	"github.com/camfinc/stormo/internal/needletail/followup"
	"github.com/camfinc/stormo/internal/needletail/sched"
)

// A one-time job's shown time ("once at 2027-03-13 15:00 CET") is one its time parser takes back,
// to the same instant: an agent copies what it was shown. Every quarter hour around each of a
// year's clock changes, in zones with letters, with numbers, with half-hour changes and without.
func TestOnceDisplayRoundTrip(t *testing.T) {
	zones := []*time.Location{time.UTC, time.FixedZone("", 5*3600+1800)}
	for _, name := range []string{"Europe/Madrid", "America/New_York", "America/Sao_Paulo", "Asia/Kolkata", "Asia/Kathmandu", "Australia/Lord_Howe"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		zones = append(zones, loc)
	}
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, loc := range zones {
		times := []time.Time{time.Date(2027, 3, 13, 15, 0, 0, 0, loc)}
		changes := 0
		for h := 1; h < 366*24; h++ {
			at := start.Add(time.Duration(h) * time.Hour)
			_, before := at.Add(-time.Hour).In(loc).Zone()
			if _, after := at.In(loc).Zone(); before == after {
				continue
			}
			changes++
			for q := -16; q <= 16; q++ {
				times = append(times, at.Add(time.Duration(q)*15*time.Minute))
			}
		}
		if dst := map[string]bool{"Europe/Madrid": true, "America/New_York": true, "Australia/Lord_Howe": true}; dst[loc.String()] && changes < 2 {
			t.Fatalf("%s: %d clock changes in 2027", loc, changes)
		}
		for _, want := range times {
			display := sched.OnceAt(want.In(loc)).Display
			shown := strings.TrimPrefix(display, "once at ")
			now := want.Add(-24 * time.Hour)
			got, err := followup.ParseAt(shown, now, loc)
			if err != nil || !got.Equal(want) {
				t.Errorf("%s: ParseAt(%q) = %s %v, want %s", loc, shown, got.UTC().Format(time.RFC3339), err, want.UTC().Format(time.RFC3339))
				continue
			}
			s, err := sched.ParseOnce(display, now, loc)
			if err != nil || s.RunAt != want.In(loc).Format(time.RFC3339) || s.Display != display {
				t.Errorf("%s: ParseOnce(%q) = %+v %v", loc, display, s, err)
			}
		}
	}
}
