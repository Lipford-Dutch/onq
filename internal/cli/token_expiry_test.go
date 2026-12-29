package cli

import (
	"testing"
	"time"
)

func TestTokenExpiry(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for raw, want := range map[string]time.Time{
		"30d":                  now.AddDate(0, 0, 30),
		"24h":                  now.Add(24 * time.Hour),
		"2027-01-02T03:04:05Z": time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC),
	} {
		if got, err := parseTokenExpiry(raw, now); err != nil || !got.Equal(want) {
			t.Errorf("%s: %v, %v; want %v", raw, got, err, want)
		}
	}
	// 200000d overflows a duration into the past; the others used to be cut
	// at the first character that is not a digit.
	for _, raw := range []string{"1.5d", "7xd", "1h30d", "200000d", "0d", "-1d", "d", "soon"} {
		if got, err := parseTokenExpiry(raw, now); err == nil {
			t.Errorf("%s is taken as %v", raw, got)
		}
	}
}
