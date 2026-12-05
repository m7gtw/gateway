package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// CronSchedule is a parsed five-field cron expression (minute, hour, day of
// month, month, day of week), evaluated in UTC. Each field takes *, a
// number, a range a-b, a list a,b,c and a step */n or a-b/n. Day of week is
// 0-6 with 0 as Sunday (7 is accepted as Sunday). When both day fields are
// restricted a time matches if either does, as in classic cron.
type CronSchedule struct {
	minute, hour, dom, month, dow uint64
	domAny, dowAny                bool
}

var errCron = errors.New("a cron schedule has five fields: minute hour day-of-month month day-of-week")

// ParseCron parses a five-field expression.
func ParseCron(expr string) (CronSchedule, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 || len(expr) > 100 {
		return CronSchedule{}, errCron
	}
	var c CronSchedule
	var err error
	if c.minute, _, err = cronField(fields[0], 0, 59); err != nil {
		return c, fmt.Errorf("minute: %w", err)
	}
	if c.hour, _, err = cronField(fields[1], 0, 23); err != nil {
		return c, fmt.Errorf("hour: %w", err)
	}
	if c.dom, c.domAny, err = cronField(fields[2], 1, 31); err != nil {
		return c, fmt.Errorf("day of month: %w", err)
	}
	if c.month, _, err = cronField(fields[3], 1, 12); err != nil {
		return c, fmt.Errorf("month: %w", err)
	}
	if c.dow, c.dowAny, err = cronField(fields[4], 0, 7); err != nil {
		return c, fmt.Errorf("day of week: %w", err)
	}
	if c.dow&(1<<7) != 0 {
		c.dow = c.dow&^(1<<7) | 1
	}
	return c, nil
}

func cronField(field string, lo, hi int) (uint64, bool, error) {
	var bits uint64
	any := false
	for _, part := range strings.Split(field, ",") {
		step := 1
		if base, raw, ok := strings.Cut(part, "/"); ok {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > hi {
				return 0, false, fmt.Errorf("invalid step in %q", part)
			}
			part, step = base, n
		}
		from, to := lo, hi
		switch {
		case part == "*":
			any = any || step == 1
		case strings.Contains(part, "-"):
			a, b, _ := strings.Cut(part, "-")
			x, errA := strconv.Atoi(a)
			y, errB := strconv.Atoi(b)
			if errA != nil || errB != nil || x < lo || y > hi || x > y {
				return 0, false, fmt.Errorf("invalid range %q", part)
			}
			from, to = x, y
		default:
			x, err := strconv.Atoi(part)
			if err != nil || x < lo || x > hi {
				return 0, false, fmt.Errorf("invalid value %q", part)
			}
			from, to = x, x
			if step != 1 {
				to = hi
			}
		}
		for v := from; v <= to; v += step {
			bits |= 1 << uint(v) // #nosec G115 -- v is within 0-59
		}
	}
	return bits, any, nil
}

func (c CronSchedule) dayMatches(t time.Time) bool {
	if c.month&(1<<uint(t.Month())) == 0 { // #nosec G115 -- calendar field
		return false
	}
	dom := c.dom&(1<<uint(t.Day())) != 0     // #nosec G115 -- calendar field
	dow := c.dow&(1<<uint(t.Weekday())) != 0 // #nosec G115 -- calendar field
	if c.domAny || c.dowAny {
		return dom && dow
	}
	return dom || dow
}

// Next returns the first matching minute strictly after t, in UTC. ok is
// false when none exists in the next four years (for example February 30).
func (c CronSchedule) Next(t time.Time) (time.Time, bool) {
	next := t.UTC().Truncate(time.Minute).Add(time.Minute)
	limit := next.AddDate(4, 0, 1)
	for next.Before(limit) {
		switch {
		case c.month&(1<<uint(next.Month())) == 0: // #nosec G115 -- calendar field
			next = time.Date(next.Year(), next.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		case !c.dayMatches(next):
			next = time.Date(next.Year(), next.Month(), next.Day()+1, 0, 0, 0, 0, time.UTC)
		case c.hour&(1<<uint(next.Hour())) == 0: // #nosec G115 -- calendar field
			next = next.Truncate(time.Hour).Add(time.Hour)
		case c.minute&(1<<uint(next.Minute())) != 0: // #nosec G115 -- calendar field
			return next, true
		default:
			next = next.Add(time.Minute)
		}
	}
	return time.Time{}, false
}
