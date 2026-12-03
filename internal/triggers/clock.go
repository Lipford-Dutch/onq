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

func (realClock) Now() time.Time { return time.Now() }

// After waits by the wall clock, in steps of at most a minute. A plain timer
// does not count the time a machine spends asleep, so a schedule on a laptop
// would otherwise fire that much late after it wakes.
func (realClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	due := time.Now().Round(0).Add(d) // Round(0): compare by the wall clock
	go func() {
		for {
			left := due.Sub(time.Now().Round(0))
			if left <= 0 {
				ch <- time.Now()
				return
			}
			time.Sleep(min(left, time.Minute))
		}
	}()
	return ch
}
