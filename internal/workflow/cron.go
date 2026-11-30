package workflow

import (
	"fmt"
	"strconv"
	"strings"
)

// cronFields are the five fields of a cron line, with their ranges.
var cronFields = []struct {
	name     string
	min, max int
}{
	{"minute", 0, 59}, {"hour", 0, 23}, {"day of month", 1, 31}, {"month", 1, 12}, {"day of week", 0, 7},
}

// checkCron returns a message when s is not a five-field cron line using
// numbers, *, ranges (1-5), lists (1,15) and steps (*/10).
func checkCron(s string) string {
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return fmt.Sprintf("%q has %d fields; cron needs five: minute hour day-of-month month day-of-week, like \"0 9 * * 1-5\"", s, len(fields))
	}
	for i, f := range fields {
		spec := cronFields[i]
		for _, item := range strings.Split(f, ",") {
			if msg := cronItem(item, spec.min, spec.max); msg != "" {
				return fmt.Sprintf("%s field %q: %s", spec.name, f, msg)
			}
		}
	}
	return ""
}

func cronItem(item string, min, max int) string {
	rng, step, hasStep := strings.Cut(item, "/")
	if hasStep {
		n, err := strconv.Atoi(step)
		if err != nil || n < 1 {
			return fmt.Sprintf("step %q must be a whole number from 1", step)
		}
	}
	if rng == "*" {
		return ""
	}
	lo, hi, isRange := strings.Cut(rng, "-")
	a, err := cronNumber(lo, min, max)
	if err != "" {
		return err
	}
	if !isRange {
		return ""
	}
	b, err := cronNumber(hi, min, max)
	if err != "" {
		return err
	}
	if b < a {
		return fmt.Sprintf("range %s runs backwards", rng)
	}
	return ""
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
