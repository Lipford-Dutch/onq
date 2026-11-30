package workflow

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cronFields are the five fields of a cron line, with their ranges.
var cronFields = []struct {
	name     string
	min, max int
}{
	{"minute", 0, 59}, {"hour", 0, 23}, {"day of month", 1, 31}, {"month", 1, 12}, {"day of week", 0, 7},
}

// Cron is a parsed five-field cron line: one bit per allowed value.
type Cron struct {
	minute, hour, dom, month, dow uint64
	// A day field is restricted when it does not start with *. When both
	// are, a day matches either one, as cron does.
	domRestricted, dowRestricted bool
}

// checkCron returns a message when s is not a five-field cron line using
// numbers, *, ranges (1-5), lists (1,15) and steps (*/10).
func checkCron(s string) string {
	_, msg := parseCron(s)
	return msg
}

// ParseCron parses a cron line that validation has accepted.
func ParseCron(s string) (*Cron, error) {
	c, msg := parseCron(s)
	if msg != "" {
		return nil, fmt.Errorf("%s", msg)
	}
	return c, nil
}

func parseCron(s string) (*Cron, string) {
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return nil, fmt.Sprintf("%q has %d fields; cron needs five: minute hour day-of-month month day-of-week, like \"0 9 * * 1-5\"", s, len(fields))
	}
	var bits [5]uint64
	for i, f := range fields {
		spec := cronFields[i]
		for _, item := range strings.Split(f, ",") {
			b, msg := cronItem(item, spec.min, spec.max)
			if msg != "" {
				return nil, fmt.Sprintf("%s field %q: %s", spec.name, f, msg)
			}
			bits[i] |= b
		}
	}
	c := &Cron{minute: bits[0], hour: bits[1], dom: bits[2], month: bits[3], dow: bits[4],
		domRestricted: !strings.HasPrefix(fields[2], "*"), dowRestricted: !strings.HasPrefix(fields[4], "*")}
	if c.dow&(1<<7) != 0 { // Sunday is 0 or 7
		c.dow |= 1
	}
	if !c.dowRestricted && !c.someDayExists() {
		return nil, fmt.Sprintf("%q never happens: no month in it has that day", s)
	}
	return c, ""
}

// cronItem returns the bits one list item allows, or a message.
func cronItem(item string, min, max int) (uint64, string) {
	rng, step, hasStep := strings.Cut(item, "/")
	every := 1
	if hasStep {
		n, err := strconv.Atoi(step)
		if err != nil || n < 1 {
			return 0, fmt.Sprintf("step %q must be a whole number from 1", step)
		}
		every = n
	}
	lo, hi := min, max
	if rng != "*" {
		a, b, isRange := strings.Cut(rng, "-")
		var msg string
		if lo, msg = cronNumber(a, min, max); msg != "" {
			return 0, msg
		}
		hi = lo
		if isRange {
			if hi, msg = cronNumber(b, min, max); msg != "" {
				return 0, msg
			}
			if hi < lo {
				return 0, fmt.Sprintf("range %s runs backwards", rng)
			}
		} else if hasStep {
			hi = max // 5/15 means 5, 20, 35, 50, as cron reads it
		}
	}
	var bits uint64
	for v := lo; v <= hi; v += every {
		bits |= 1 << v
	}
	return bits, ""
}

func cronNumber(s string, min, max int) (int, string) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Sprintf("%q is not a number; use numbers, *, ranges like 1-5, lists like 1,15 and steps like */10", s)
	}
	if n < min || n > max {
		return 0, fmt.Sprintf("%d is outside %d-%d", n, min, max)
	}
	return n, ""
}

// someDayExists reports whether some allowed month has an allowed day of
// the month, counting February as 29 days.
func (c *Cron) someDayExists() bool {
	days := [13]int{0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	for m := 1; m <= 12; m++ {
		if c.month&(1<<m) == 0 {
			continue
		}
		for d := 1; d <= days[m]; d++ {
			if c.dom&(1<<d) != 0 {
				return true
			}
		}
	}
	return false
}

// dayMatches reports whether the date fits the month and day fields.
func (c *Cron) dayMatches(t time.Time) bool {
	if c.month&(1<<int(t.Month())) == 0 {
		return false
	}
	dom := c.dom&(1<<t.Day()) != 0
	dow := c.dow&(1<<int(t.Weekday())) != 0
	if c.domRestricted && c.dowRestricted {
		return dom || dow
	}
	return dom && dow
}

// maxCronYears bounds the search for a next time; a line that matches no
// date in that long (29 February on a Monday, say, needs up to 28) is
// treated as never firing.
const maxCronYears = 30

// Next returns the first time after t, as a wall clock in loc reads, that
// the line matches; the zero time if there is none within maxCronYears.
// A wall time that a daylight-saving change skips does not happen, and
// one that happens twice fires only the first time.
func (c *Cron) Next(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	end := day.AddDate(maxCronYears, 0, 0)
	for ; day.Before(end); day = day.AddDate(0, 0, 1) {
		if !c.dayMatches(day) {
			continue
		}
		for h := 0; h < 24; h++ {
			if c.hour&(1<<h) == 0 {
				continue
			}
			for m := 0; m < 60; m++ {
				if c.minute&(1<<m) == 0 {
					continue
				}
				at, ok := wallTime(day.Year(), day.Month(), day.Day(), h, m, loc)
				if ok && at.After(t) {
					return at
				}
			}
		}
	}
	return time.Time{}
}

// wallTime returns the first instant a clock in loc reads this date, hour
// and minute, and false when it never does (a daylight-saving gap).
func wallTime(y int, mo time.Month, d, h, mi int, loc *time.Location) (time.Time, bool) {
	at := time.Date(y, mo, d, h, mi, 0, 0, loc)
	reads := func(x time.Time) bool {
		x = x.In(loc)
		return x.Day() == d && x.Hour() == h && x.Minute() == mi
	}
	if !reads(at) {
		return time.Time{}, false
	}
	// When the clock went back, the same reading came earlier too.
	_, before := at.Add(-3 * time.Hour).Zone()
	_, after := at.Add(3 * time.Hour).Zone()
	if shift := time.Duration(before-after) * time.Second; shift > 0 && reads(at.Add(-shift)) {
		at = at.Add(-shift)
	}
	return at, true
}
