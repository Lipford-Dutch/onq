package triggers_test

import (
	"context"
	"os"
	"runtime"
	"testing"
	"time"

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
