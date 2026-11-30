package out

import (
	"fmt"
	"strings"
	"time"
)

// Time formats t as text output and the web UI show it (DESIGN §2): local
// time, to the second, 2026-11-30 09:01:02.
func Time(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05") }

// Duration formats d short, as DESIGN §2 sets: 0.04s, 2.31s, 4m 12s, 1h 5m.
func Duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%.2fs", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
}

// Interval formats a configured interval the way it is written: 30s, 5m, 1h.
func Interval(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}
