package out

import (
	"testing"
	"time"
)

func TestDuration(t *testing.T) {
	cases := map[time.Duration]string{
		40 * time.Millisecond:          "0.04s",
		2310 * time.Millisecond:        "2.31s",
		4*time.Minute + 12*time.Second: "4m 12s",
		65 * time.Minute:               "1h 5m",
	}
	for d, want := range cases {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestInterval(t *testing.T) {
	cases := map[time.Duration]string{
		30 * time.Second: "30s",
		5 * time.Minute:  "5m",
		time.Hour:        "1h",
		90 * time.Minute: "1h30m",
	}
	for d, want := range cases {
		if got := Interval(d); got != want {
			t.Errorf("Interval(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestTime(t *testing.T) {
	local := time.Local
	time.Local = time.UTC
	defer func() { time.Local = local }()
	if got := Time(time.Date(2026, 11, 30, 9, 1, 2, 5e8, time.UTC)); got != "2026-11-30 09:01:02" {
		t.Errorf("Time = %q", got)
	}
}
