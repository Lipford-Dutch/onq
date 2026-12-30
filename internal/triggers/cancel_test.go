package triggers_test

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// A run can be cancelled from the moment Fire says it is running, and one
// cancelled before its first step runs no step.
func TestCancelJustStartedRun(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	wf, errs := workflow.Parse("slow.yaml", []byte(`
name: Slow job
on:
  webhook: {path: /hooks/slow}
steps:
  - name: wait
    command: {argv: [sleep, "30"]}
on_failure:
  - name: cleanup
    command: {argv: [echo, cleaned]}
`), secrets.Map{})
	if len(errs) != 0 {
		t.Fatalf("parse errs: %v", errs)
	}
	// With one processor the run's goroutine has not begun when Fire returns.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	r := triggers.NewRunner(context.Background(), db, nil, secrets.Map{}, triggers.NewLogger(os.Stderr, nil), nil, 2, 10)
	defer func() { r.Kill(); r.Stop(time.Second) }()
	for range 20 {
		f, err := r.Fire(wf, workflow.Webhook, nil)
		if err != nil || f.Status != out.Running {
			t.Fatalf("fired %+v, err=%v", f, err)
		}
		if !r.Cancel(f.ID, "keith") {
			t.Fatalf("Cancel(%d) returned false for a run Fire called running", f.ID)
		}
		r.Wait()
		got, err := db.Get(f.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != out.Cancelled || got.CancelledBy != "keith" || got.Error != "cancelled by keith" || len(got.Steps) != 0 {
			t.Fatalf("cancelled run = %+v", got)
		}
	}
}

// Of a cancel and a shutdown before a run's first step, the first decides how
// the run ends, and a cancel runs no on_failure step.
func TestCancelAndShutdownBeforeTheFirstStep(t *testing.T) {
	stops := map[string]func(*triggers.Runner){
		"kill": (*triggers.Runner).Kill,
		"stop": func(r *triggers.Runner) { r.Stop(0) },
	}
	for name, stop := range stops {
		for _, userFirst := range []bool{true, false} {
			if name == "stop" && !userFirst {
				continue // Stop returns once the run has ended
			}
			t.Run(fmt.Sprintf("%s/user first=%v", name, userFirst), func(t *testing.T) {
				defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
				db, r := newCancelRunner(t, nil)
				f, err := r.Fire(parseWF(t, cleanupWF), workflow.Webhook, nil)
				if err != nil {
					t.Fatal(err)
				}
				if !userFirst {
					stop(r)
				}
				if !r.Cancel(f.ID, "first") {
					t.Fatal("Cancel returned false")
				}
				if userFirst {
					stop(r)
				}
				r.Wait()
				got, err := db.Get(f.ID)
				if err != nil {
					t.Fatal(err)
				}
				if userFirst {
					checkCancelledUnstarted(t, got, "first")
				} else if got.Status != out.Failed || got.CancelledBy != "" || len(got.Steps) != 1 || got.Steps[0].Name != "cleanup" {
					t.Errorf("a run stopped by the shutdown = %+v", got)
				}
			})
		}
	}
}

// A run cancelled after it took its slot and before its first step runs no
// step, whether that step would run or its if would skip it.
func TestCancelBeforeTheFirstStep(t *testing.T) {
	for name, src := range map[string]string{"step": cleanupWF, "if false": skippedWF} {
		t.Run(name+"/fresh", func(t *testing.T) {
			clock := &gateClock{}
			db, r := newCancelRunner(t, clock)
			reached, release := clock.block(2) // Fire takes the first Now, the engine the second
			f, err := r.Fire(parseWF(t, src), workflow.Webhook, nil)
			if err != nil {
				t.Fatal(err)
			}
			cancelAtGate(t, db, r, f.ID, reached, release)
		})
		t.Run(name+"/after a queue", func(t *testing.T) {
			clock := &gateClock{}
			db, r := newCancelRunner(t, clock)
			finishing, goOn := make(chan struct{}), make(chan struct{})
			var once sync.Once
			r.SetOnFinish(func(*workflow.Workflow, string, *engine.Result) {
				once.Do(func() { close(finishing); <-goOn })
			})
			if _, err := r.Fire(parseWF(t, quickWF), workflow.Webhook, nil); err != nil {
				t.Fatal(err)
			}
			<-finishing
			f, err := r.Fire(parseWF(t, src), workflow.Webhook, nil)
			if err != nil || f.Status != triggers.Queued {
				t.Fatalf("second firing %+v, %v", f, err)
			}
			reached, release := clock.block(1)
			close(goOn)
			cancelAtGate(t, db, r, f.ID, reached, release)
		})
	}
}

func cancelAtGate(t *testing.T, db *store.DB, r *triggers.Runner, id int64, reached <-chan struct{}, release func()) {
	t.Helper()
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not start")
	}
	if got, err := db.Get(id); err != nil || len(got.Steps) != 0 {
		t.Fatalf("before the cancel: %+v, %v", got, err)
	}
	if !r.Cancel(id, "keith") {
		t.Fatal("Cancel returned false")
	}
	release()
	r.Wait()
	got, err := db.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	checkCancelledUnstarted(t, got, "keith")
}

func checkCancelledUnstarted(t *testing.T, got *store.Run, by string) {
	t.Helper()
	if got.Status != out.Cancelled || got.CancelledBy != by || got.Error != "cancelled by "+by || len(got.Steps) != 0 {
		t.Errorf("cancelled run = %+v", got)
	}
}

const cleanupWF = `
name: Job
overlap: queue
on:
  webhook: {path: /hooks/job}
steps:
  - name: say
    command: {argv: [echo, hi]}
on_failure:
  - name: cleanup
    command: {argv: [echo, cleaned]}
`

const skippedWF = `
name: Job
overlap: queue
on:
  webhook: {path: /hooks/job}
steps:
  - name: never
    if: ${false}
    command: {argv: [echo, hi]}
`

const quickWF = `
name: Job
overlap: queue
on:
  webhook: {path: /hooks/job}
steps:
  - name: say
    command: {argv: [echo, first]}
`

func parseWF(t *testing.T, src string) *workflow.Workflow {
	t.Helper()
	wf, errs := workflow.Parse("job.yaml", []byte(src), secrets.Map{})
	if len(errs) != 0 {
		t.Fatalf("parse errs: %v", errs)
	}
	return wf
}

func newCancelRunner(t *testing.T, clock engine.Clock) (*store.DB, *triggers.Runner) {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := triggers.NewRunner(context.Background(), db, nil, secrets.Map{}, triggers.NewLogger(os.Stderr, nil), clock, 2, 10)
	t.Cleanup(func() { r.Kill(); r.Wait() })
	return db, r
}

// gateClock is the real clock, but one call of Now can be held.
type gateClock struct {
	mu               sync.Mutex
	in               int // calls until the one held; 0: none
	reached, release chan struct{}
}

// block holds the nth call of Now from here until release is called.
func (c *gateClock) block(n int) (reached <-chan struct{}, release func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.in, c.reached, c.release = n, make(chan struct{}), make(chan struct{})
	ch := c.release
	return c.reached, func() { close(ch) }
}

func (c *gateClock) Now() time.Time {
	c.mu.Lock()
	held := c.in == 1
	if c.in > 0 {
		c.in--
	}
	reached, release := c.reached, c.release
	c.mu.Unlock()
	if held {
		close(reached)
		<-release
	}
	return time.Now()
}

func (c *gateClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
