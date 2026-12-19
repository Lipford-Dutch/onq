package store

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func TestWorkflowSnapshotStoredAndRedacted(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	secVal := "super-secret-value-9911"
	red := secrets.NewRedactor(secrets.Map{"api_token": secVal})
	yamlSrc := "name: Snap\non:\n  webhook:\n    path: /hooks/snap\nsteps:\n  - name: call\n    http:\n      url: https://example.com\n      headers:\n        Authorization: Bearer ${secrets.api_token}\n"
	sum := sha256.Sum256([]byte(yamlSrc))
	hash := hex.EncodeToString(sum[:])

	// 1. Direct RunStarted path (as used by `onq run`).
	rec := db.Recorder(red, Meta{Trigger: "manual"})
	res := &engine.Result{
		Workflow:     "snap",
		WorkflowHash: hash,
		WorkflowYAML: yamlSrc,
		Status:       out.OK,
		Payload:      map[string]any{},
		Started:      time.Now().UTC(),
	}
	rec.RunStarted(res)
	res.Finished = res.Started.Add(10 * time.Millisecond)
	rec.RunFinished(res)
	if err := rec.Err(); err != nil {
		t.Fatalf("recorder err: %v", err)
	}

	got, err := db.Get(res.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.WorkflowHash != hash {
		t.Errorf("WorkflowHash = %q, want %q", got.WorkflowHash, hash)
	}
	if got.WorkflowYAML != yamlSrc {
		t.Errorf("WorkflowYAML mismatch:\ngot:\n%s\nwant:\n%s", got.WorkflowYAML, yamlSrc)
	}
	if !strings.Contains(got.WorkflowYAML, "${secrets.api_token}") {
		t.Errorf("placeholder missing from snapshot")
	}

	// List should populate WorkflowHash but keep WorkflowYAML empty.
	list, err := db.List(Filter{Workflow: "snap", Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].WorkflowHash != hash || list[0].WorkflowYAML != "" {
		t.Errorf("List[0] = hash:%q yaml:%q, want hash:%q yaml:\"\"", list[0].WorkflowHash, list[0].WorkflowYAML, hash)
	}

	// 2. Reserve + RunStarted path (as used by `onq serve` triggers).
	rec2 := db.Recorder(red, Meta{Trigger: "webhook", WorkflowHash: hash, WorkflowYAML: yamlSrc})
	id2, err := rec2.Reserve("snap", map[string]any{}, time.Now().UTC())
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	got2, err := db.Get(id2)
	if err != nil {
		t.Fatalf("Get reserved: %v", err)
	}
	if got2.WorkflowHash != hash || got2.WorkflowYAML != yamlSrc {
		t.Errorf("reserved run snapshot mismatch: hash=%q yaml len=%d", got2.WorkflowHash, len(got2.WorkflowYAML))
	}

	// 3. Defense-in-depth redaction if raw YAML ever contained a secret value.
	leakedYAML := "name: Leak\n# accidental " + secVal + "\n"
	rec3 := db.Recorder(red, Meta{Trigger: "manual", WorkflowHash: "abc123", WorkflowYAML: leakedYAML})
	id3, err := rec3.Skipped("leak", nil, time.Now().UTC(), "busy")
	if err != nil {
		t.Fatalf("Skipped: %v", err)
	}
	got3, err := db.Get(id3)
	if err != nil {
		t.Fatalf("Get skipped: %v", err)
	}
	if strings.Contains(got3.WorkflowYAML, secVal) {
		t.Errorf("secret leaked into stored workflow_yaml: %q", got3.WorkflowYAML)
	}
	if !strings.Contains(got3.WorkflowYAML, "•••• ${secrets.api_token}") {
		t.Errorf("expected redacted placeholder in workflow_yaml, got: %q", got3.WorkflowYAML)
	}

	// 4. Backward compatibility: pre-migration / empty snapshot run.
	rec4 := db.Recorder(red, Meta{Trigger: "manual"})
	id4, err := rec4.Skipped("old", nil, time.Now().UTC(), "old")
	if err != nil {
		t.Fatalf("Skipped old: %v", err)
	}
	got4, err := db.Get(id4)
	if err != nil {
		t.Fatalf("Get old: %v", err)
	}
	if got4.WorkflowHash != "" || got4.WorkflowYAML != "" {
		t.Errorf("expected empty snapshot for old run, got hash=%q yaml=%q", got4.WorkflowHash, got4.WorkflowYAML)
	}
}
