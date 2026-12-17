package cmd

import (
	"testing"
	"time"
)

// `--since=-5d` used to land five days in the FUTURE and report nothing, with
// exit status 0. A range that cannot be meant is an error.
func TestParseSince_RejectsRangesThatCannotBeMeant(t *testing.T) {
	for _, s := range []string{"-5d", "-1d", "99999999999d"} {
		if u, err := parseSince(s, time.UTC); err == nil {
			t.Errorf("parseSince(%q) = %d (%s), want an error", s, u, time.Unix(u, 0).UTC())
		}
	}
	for _, s := range []string{"0d", "7d", "3650d"} {
		if _, err := parseSince(s, time.UTC); err != nil {
			t.Errorf("parseSince(%q): %v", s, err)
		}
	}
}

// A bare --until date ends at that calendar day's last second in the zone. The
// day is 23 or 25 hours long when daylight saving starts or ends, so adding 24
// hours overshoots into the next day or stops an hour short.
func TestParseUntil_EndOfDayAcrossDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	for _, day := range []string{"2026-03-08", "2026-11-01", "2026-07-01"} {
		u, err := parseUntil(day, ny)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := time.Unix(u, 0).In(ny).Format("2006-01-02T15:04:05"), day+"T23:59:59"; got != want {
			t.Errorf("parseUntil(%q) = %s, want %s", day, got, want)
		}
	}
}
