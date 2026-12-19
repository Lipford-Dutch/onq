package cli

import (
	"context"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
)

// TestClockEnv is test-only, kept out of help and the docs: a variable that
// only the tests and scripts/accept.sh set, holding
// an RFC 3339 time that runs start from. Every read of the clock then moves
// it 10ms and a retry's wait moves it without waiting, so history and its
// goldens come out the same on every machine.
//
// Only a binary built with -tags onq_test_clock (clock_testclock.go), and
// this package's tests, honor it: a release build ignores the variable, so
// no environment can make it record false times.
const TestClockEnv = "ONQ_TEST_CLOCK"

// testClockAllowed is set by the onq_test_clock build tag and by the tests.
var testClockAllowed = false

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(10 * time.Millisecond)
	return c.t
}

func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return ctx.Err()
}

// clock returns the test clock when it is allowed and TestClockEnv is set,
// else nil (the real one).
func (c *Context) clock() engine.Clock {
	if !testClockAllowed {
		return nil
	}
	v := c.Env.Getenv(TestClockEnv)
	if v == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil
	}
	return &testClock{t: t}
}
