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
const TestClockEnv = "ONQ_TEST_CLOCK"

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

// clock returns the test clock when TestClockEnv is set, else nil (the real one).
func (c *Context) clock() engine.Clock {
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
