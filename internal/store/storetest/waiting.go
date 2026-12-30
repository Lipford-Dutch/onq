// Package storetest stores runs that other packages' tests read.
package storetest

import (
	"fmt"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// Send is a workflow whose first and only step is a for_each.
const Send = `name: Send
on: {webhook: {path: /hooks/send}}
steps:
  - name: send
    for_each: [a, b]
    command: {argv: [echo, "${item}"]}
`

// NotStarted is how the refusal to resume the run of WaitingSend begins.
const NotStarted = "cannot resume: this run is a re-run that has not started yet, and it will start at step \"send\"; wait for it or cancel it first, or "

// WaitingSend stores a queued rerun of Send, workflow slug, that keeps item
// 0 and waits to start at send, and returns its id.
func WaitingSend(t *testing.T, db *store.DB, slug string) int64 {
	t.Helper()
	rec := db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{Trigger: "manual"})
	rec.StartAt([]engine.StepResult{{
		Name: "send", Kind: "command", Status: out.Running, Started: time.Now(),
		Input:  map[string]any{"for_each": []any{"a", "b"}, "max_parallel": 1},
		Output: map[string]any{"results": []any{map[string]any{"stdout": "a"}, nil}, "count": 2, "failed_index": 1},
	}})
	id, err := rec.ReserveQueued(slug, map[string]any{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Count is how many runs db holds.
func Count(t *testing.T, db *store.DB) string {
	t.Helper()
	runs, err := db.List(store.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(len(runs), " runs")
}
