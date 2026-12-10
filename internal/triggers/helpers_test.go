package triggers

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// fakeClock moves only when a test advances it.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []waiter
}

type waiter struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock(at string) *fakeClock {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		panic(err)
	}
	return &fakeClock{now: t}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.waiters = append(c.waiters, waiter{c.now.Add(d), ch})
	return ch
}

// Advance moves the clock and wakes every waiter that is due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	kept := c.waiters[:0]
	for _, w := range c.waiters {
		if w.at.After(c.now) {
			kept = append(kept, w)
			continue
		}
		w.ch <- c.now
	}
	c.waiters = kept
}

func (c *fakeClock) pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiters)
}

// waitFor polls cond for up to 10 seconds of real time.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// syncBuffer is a log destination safe for the goroutines that write it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// gate is the test-only block step kind: it waits until the test releases
// it, or its run is stopped.
var gate = struct {
	mu      sync.Mutex
	open    chan struct{}
	entered chan string
}{open: make(chan struct{}), entered: make(chan string, 100)}

type block struct{}

func (block) Check(cfg *steps.Node) []steps.FieldError {
	return steps.CheckMap(cfg, map[string]steps.Field{"label": {Type: steps.Text, Required: true}})
}

func (block) Outputs() map[string]steps.Type { return map[string]steps.Type{"label": steps.Text} }

func (block) Run(ctx context.Context, raw any) (any, error) {
	label := raw.(map[string]any)["label"].(string)
	gate.mu.Lock()
	open := gate.open
	gate.mu.Unlock()
	gate.entered <- label
	select {
	case <-open:
		return map[string]any{"label": label}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func init() { steps.Register("block", block{}) }

// resetGate closes nothing and starts a fresh gate.
func resetGate() {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	gate.open = make(chan struct{})
	for len(gate.entered) > 0 {
		<-gate.entered
	}
}

func release() {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	close(gate.open)
}

// testSecrets are the secrets the tests use.
var testSecrets = secrets.FromEnv([]string{"ONQ_SECRET_HOOK_TOKEN=hook-token-for-tests"})

// fixture is a data folder with a workflows folder, its history and a
// Service on a fake clock. The folder is scanned only when the test says.
type fixture struct {
	t     *testing.T
	dir   string
	db    *store.DB
	clock *fakeClock
	log   *syncBuffer
	svc   *Service
	queue int // max_queue; 0 for the default
}

func newFixture(t *testing.T, files map[string]string) *fixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, dir: dir, clock: newFakeClock("2026-11-30T09:01:00Z"), log: &syncBuffer{}}
	for name, src := range files {
		f.write(name, src)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.db = db
	t.Cleanup(func() { db.Close() })
	f.svc = f.service()
	return f
}

func (f *fixture) service() *Service {
	return New(Options{
		Dir: filepath.Join(f.dir, "workflows"), DB: f.db, MCP: mcp.NewManager(nil, testSecrets),
		Log: NewLogger(f.log, secrets.NewRedactor(testSecrets)), Secrets: testSecrets,
		Clock: f.clock, ScanEvery: time.Hour, MaxQueue: f.queue,
	})
}

// withQueue sets max_queue for a Service not started yet.
func (f *fixture) withQueue(n int) *fixture {
	f.queue = n
	f.svc = f.service()
	return f
}

func (f *fixture) write(name, src string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "workflows", name), []byte(src), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// runs returns the stored runs of a workflow, oldest first.
func (f *fixture) runs(slug string) []store.Run {
	f.t.Helper()
	rs, err := f.db.Runs(slug, 1000)
	if err != nil {
		f.t.Fatal(err)
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
	return rs
}

// waitRuns waits until slug has n runs, none of them running.
func (f *fixture) waitRuns(slug string, n int) []store.Run {
	f.t.Helper()
	var rs []store.Run
	waitFor(f.t, "runs to finish", func() bool {
		rs = f.runs(slug)
		if len(rs) != n {
			return false
		}
		for _, r := range rs {
			if r.Status == "running" || r.Status == "queued" {
				return false
			}
		}
		return true
	})
	return rs
}

func statuses(rs []store.Run) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.Status)
	}
	return strings.Join(s, " ")
}
