package quotarepo

import (
	"testing"
	"time"
)

// A month, quarter or year budget keeps one window across every
// midnight inside it. The counter of a budget is keyed by its window start,
// so a start that moved at midnight would be a budget that resets nightly.
func TestLongBudgetWindowsSurviveEveryMidnight(t *testing.T) {
	boundaries := map[string]func(time.Time) bool{
		"month":   func(d time.Time) bool { return d.Day() == 1 },
		"quarter": func(d time.Time) bool { return d.Day() == 1 && (int(d.Month())-1)%3 == 0 },
		"year":    func(d time.Time) bool { return d.YearDay() == 1 },
		"week":    func(d time.Time) bool { return d.Weekday() == time.Monday },
	}
	for period, opens := range boundaries {
		resets := 0
		// Two whole years, one of them a leap year.
		for day := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC); day.Year() < 2029; day = day.AddDate(0, 0, 1) {
			before, _ := Window(day.Add(-time.Second), period)
			after, end := Window(day, period)
			if !after.Equal(before) {
				resets++
				if !opens(day) {
					t.Fatalf("%s budget reset at %s, inside its period", period, day.Format(time.DateOnly))
				}
			} else if opens(day) {
				t.Fatalf("%s budget did not open a window at %s", period, day.Format(time.DateOnly))
			}
			if !end.After(day) || end.Sub(after) < 7*24*time.Hour {
				t.Fatalf("%s window at %s is %s to %s", period, day.Format(time.DateOnly), after, end)
			}
		}
		if want := map[string]int{"month": 24, "quarter": 8, "year": 2, "week": 104}[period]; resets != want {
			t.Fatalf("%s budget opened %d windows in two years, want %d", period, resets, want)
		}
	}
	// A lifetime budget never resets, and a duration string has no window at
	// all: it cannot be charged, so it cannot be charged to a daily bucket.
	now := time.Date(2027, 6, 15, 12, 0, 0, 0, time.UTC)
	if start, end := Window(now, "lifetime"); !start.Equal(time.Unix(0, 0)) || !end.IsZero() {
		t.Fatalf("lifetime window %s %s", start, end)
	}
	for _, period := range []string{"12months", "1month", "1mo", "1y", "30d", "1d"} {
		if start, end := Window(now, period); !start.IsZero() || !end.IsZero() {
			t.Fatalf("%q became the window %s to %s", period, start, end)
		}
	}
}
