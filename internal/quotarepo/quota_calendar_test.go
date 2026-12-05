package quotarepo

import (
	"testing"
	"time"
)

func TestQuotaCalendarUTCExactBoundaries(t *testing.T) {
	for _, tc := range []struct{ at, period, start, end string }{
		{"2026-01-01T00:00:00Z", "week", "2025-12-29T00:00:00Z", "2026-01-05T00:00:00Z"},
		{"2026-01-05T00:00:00Z", "week", "2026-01-05T00:00:00Z", "2026-01-12T00:00:00Z"},
		{"2024-03-01T08:00:00+05:30", "day", "2024-03-01T00:00:00Z", "2024-03-02T00:00:00Z"},
		{"2024-02-29T12:00:00Z", "year", "2024-01-01T00:00:00Z", "2025-01-01T00:00:00Z"},
		{"2026-09-30T23:59:59Z", "quarter", "2026-07-01T00:00:00Z", "2026-10-01T00:00:00Z"},
		{"2026-10-01T00:00:00Z", "quarter", "2026-10-01T00:00:00Z", "2027-01-01T00:00:00Z"},
		{"2026-12-31T23:59:59Z", "year", "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z"},
	} {
		now, _ := time.Parse(time.RFC3339, tc.at)
		start, end := Window(now, tc.period)
		if start.Format(time.RFC3339) != tc.start || end.Format(time.RFC3339) != tc.end {
			t.Fatalf("%s %s: %s %s", tc.period, tc.at, start, end)
		}
	}
	if start, end := Window(time.Now(), "invalid"); !start.IsZero() || !end.IsZero() {
		t.Fatal("unknown dimension silently became a monthly bucket")
	}
}
