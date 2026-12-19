package web

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
)

func TestRunPageUsesSnapshotAfterEditAndDelete(t *testing.T) {
	skipWithoutShell(t)
	origYAML := `name: Snapshot audit
on:
  webhook:
    path: /hooks/snap
steps:
  - name: first_step
    command:
      argv: [sh, -c, "echo ok"]
  - name: fail_step
    command:
      argv: [sh, -c, "echo boom >&2; exit 1"]
  - name: unreached_step
    command:
      argv: [sh, -c, "echo never"]
`
	s := newSite(t, fixtureSecrets, map[string]string{"snap-audit.yaml": origYAML})

	// Run the workflow. It fails on fail_step; unreached_step is not reached.
	id, err := s.folder.Start("snap-audit", map[string]any{}, store.Meta{Trigger: "manual"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	s.folder.Wait()

	run, err := s.folder.DB.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if run.WorkflowHash == "" || run.WorkflowYAML == "" {
		t.Fatalf("expected snapshot to be stored, got hash=%q yaml len=%d", run.WorkflowHash, len(run.WorkflowYAML))
	}
	shortHash := run.WorkflowHash[:12]

	// Delete the workflow file on disk to prove the run page uses the snapshot, not disk.
	wfPath := filepath.Join(s.folder.Data, "workflows", "snap-audit.yaml")
	if err := os.Remove(wfPath); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	code, body, _ := s.get(t, fmt.Sprintf("/runs/%d", id))
	if code != 200 {
		t.Fatalf("GET /runs/%d = %d", id, code)
	}
	if !strings.Contains(body, shortHash) {
		t.Errorf("expected short hash %q on run page", shortHash)
	}
	if !strings.Contains(body, "Workflow YAML at run time") {
		t.Errorf("expected collapsible snapshot disclosure on run page")
	}
	if !strings.Contains(body, "unreached_step") {
		t.Errorf("expected unreached_step from snapshot even after workflow file deletion")
	}
	if !strings.Contains(body, "not reached") {
		t.Errorf("expected 'not reached' label for unreached_step")
	}
}

func TestRunPageOmitsSnapshotForPreMigrationRun(t *testing.T) {
	s := newSite(t, fixtureSecrets, nil)

	// Insert an older run with no snapshot (empty workflow_hash and workflow_yaml).
	rec := s.folder.DB.Recorder(secrets.NewRedactor(fixtureSecrets), store.Meta{Trigger: "manual"})
	res := &engine.Result{
		Workflow: "early-stop",
		Status:   out.OK,
		Payload:  map[string]any{},
		Started:  time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC),
	}
	rec.RunStarted(res)
	res.Finished = res.Started.Add(10 * time.Millisecond)
	rec.RunFinished(res)

	code, body, _ := s.get(t, fmt.Sprintf("/runs/%d", res.ID))
	if code != 200 {
		t.Fatalf("GET /runs/%d = %d", res.ID, code)
	}
	if strings.Contains(body, "Workflow YAML at run time") {
		t.Errorf("older run without snapshot should not render snapshot disclosure")
	}
}
