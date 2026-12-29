package engine_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	_ "github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func TestOnFailureRunsOnErrorAndCancel(t *testing.T) {
	sec := secrets.FromEnv(nil)
	wf, errs := workflow.Parse("fail.yaml", []byte(`
name: Fail with handler
on:
  webhook: {path: /hooks/fail}
steps:
  - name: ok_step
    command: {argv: [echo, hello]}
  - name: boom
    command: {argv: [/bin/sh, -c, "exit 1"]}
on_failure:
  - name: recover
    command: {argv: [echo, "run=${run.id} step=${run.failed_step} err=${run.error}"]}
`), sec)
	if len(errs) != 0 {
		t.Fatalf("parse errs: %v", errs)
	}

	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rec := db.Recorder(secrets.NewRedactor(sec), store.Meta{Trigger: "manual"})
	res := engine.Run(context.Background(), wf, map[string]any{}, engine.Options{Secrets: sec, Recorder: rec})
	if res.Status != out.Failed {
		t.Fatalf("status = %s, want failed", res.Status)
	}
	if len(res.Steps) != 3 {
		t.Fatalf("expected 3 steps (ok_step, boom, recover), got %d", len(res.Steps))
	}
	if res.Steps[2].Name != "recover" || res.Steps[2].Status != out.OK {
		t.Fatalf("recover step = %+v", res.Steps[2])
	}
	stdout := res.Steps[2].Output.(map[string]any)["stdout"].(string)
	if !strings.Contains(stdout, "step=boom") || !strings.Contains(stdout, "run=1") {
		t.Fatalf("unexpected recover stdout: %q", stdout)
	}

	// Verify stored run has all 3 steps and stays failed.
	got, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != out.Failed || len(got.Steps) != 3 {
		t.Fatalf("stored run: status=%s steps=%d", got.Status, len(got.Steps))
	}

	// A cancelled parent context (e.g. shutdown) still permits cleanup.
	// Explicit user cancellation is covered by TestCancelByPersonIsCancelled.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stopped := engine.Run(ctx, wf, nil, engine.Options{Secrets: sec})
	if stopped.Status != out.Failed || len(stopped.Steps) != 2 ||
		stopped.Steps[0].Status != out.Failed || stopped.Steps[1].Name != "recover" || stopped.Steps[1].Status != out.OK {
		t.Fatalf("after parent cancellation: %s, steps %+v", stopped.Status, stopped.Steps)
	}
}

func TestStepStartedAndQueuedStoreLifecycle(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rec := db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{Trigger: "webhook"})
	id, err := rec.ReserveQueued("demo", map[string]any{"x": 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != out.Queued {
		t.Fatalf("reserved queued status = %s, want queued", got.Status)
	}

	res := &engine.Result{ID: id, Workflow: "demo", Started: time.Now()}
	rec.RunStarted(res)
	got, err = db.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != out.Running {
		t.Fatalf("after RunStarted status = %s, want running", got.Status)
	}

	rec.StepStarted(res, engine.StepResult{
		Name: "s1", Kind: "command", Status: out.Running, Attempt: 1, Attempts: 1, Started: time.Now(),
	})
	got, err = db.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Steps) != 1 || got.Steps[0].Status != out.Running {
		t.Fatalf("during step: %+v", got.Steps)
	}

	rec.StepFinished(res, engine.StepResult{
		Name: "s1", Kind: "command", Status: out.OK, Attempt: 1, Attempts: 1, Started: time.Now(), Duration: 50 * time.Millisecond,
	})
	got, err = db.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Steps) != 1 || got.Steps[0].Status != out.OK {
		t.Fatalf("after StepFinished: %+v", got.Steps)
	}
}
