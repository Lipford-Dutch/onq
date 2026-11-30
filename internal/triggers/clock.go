// Package triggers fires workflows on their own: on a schedule, on a
// webhook, or when a polled source has new items. Service runs them for
// `onq serve`; Runner hands each firing to the engine.
package triggers

import "time"

// Clock gives the time and waits, so tests drive schedules and polls with
// a fake clock and spend no real time.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
