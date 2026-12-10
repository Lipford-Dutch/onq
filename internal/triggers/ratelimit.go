package triggers

import (
	"sync"
	"time"
)

// Defaults for how fast one webhook path may fire: hookBurst requests at
// once, then hookRate a second. Both are far past what a form or a service
// sends; they keep one sender in a loop from filling the history.
const (
	hookBurst = 300
	hookRate  = 10.0
)

// rateLimit is a token bucket per key. Its keys are webhook paths that
// workflow files name, so there are only ever as many as the owner wrote.
type rateLimit struct {
	burst, rate float64 // tokens a full bucket holds; tokens added a second

	mu sync.Mutex
	by map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time // when tokens was right
	empty  bool      // the last take was refused
}

func newRateLimit(burst, rate float64) *rateLimit {
	return &rateLimit{burst: burst, rate: rate, by: map[string]*bucket{}}
}

// take takes a token from key's bucket. When there is none it returns how
// long until there is one, and whether this is the first refusal in a row.
func (l *rateLimit) take(key string, now time.Time) (wait time.Duration, first bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.by[key]
	if b == nil {
		b = &bucket{tokens: l.burst, at: now}
		l.by[key] = b
	}
	if d := now.Sub(b.at); d > 0 {
		b.tokens = min(l.burst, b.tokens+d.Seconds()*l.rate)
		b.at = now
	} else if d < 0 {
		b.at = now // the clock was set back
	}
	if b.tokens >= 1 {
		b.tokens--
		b.empty = false
		return 0, false
	}
	first = !b.empty
	b.empty = true
	return time.Duration((1 - b.tokens) / l.rate * float64(time.Second)), first
}
