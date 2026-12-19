package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
)

func TestCLIRunsSearchAndDateFlags(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	seed := func(wf, status string, started time.Time, payload any, errMsg string) int64 {
		rec := db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{Trigger: "manual"})
		res := &engine.Result{Workflow: wf, Status: out.Running, Payload: payload, Started: started}
		rec.RunStarted(res)
		res.Status = status
		res.Error = errMsg
		res.Finished = started.Add(time.Second)
		rec.RunFinished(res)
		return res.ID
	}
	_ = seed("alpha", out.OK, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), map[string]any{"tag": "first"}, "")
	id2 := seed("beta", out.Failed, time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC), map[string]any{"tag": "needle"}, "disk full")
	_ = seed("gamma", out.OK, time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), map[string]any{"tag": "last"}, "")
	db.Close()

	// Search with --query, --from, --to, --json
	code, stdout, stderr := run(t, nil, false, "--data", dir, "--json", "runs", "--query", "disk full", "--from", "2026-12-02", "--to", "2026-12-02")
	if code != exit.OK {
		t.Fatalf("runs search exit %d: stderr=%s", code, stderr)
	}
	var parsed struct {
		Runs []runSummary `json:"runs"`
	}
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout)
	}
	if len(parsed.Runs) != 1 || parsed.Runs[0].ID != id2 {
		t.Fatalf("want only id2 (%d), got %+v", id2, parsed.Runs)
	}

	// Malformed --from returns exit.Usage
	code, _, stderr = run(t, nil, false, "--data", dir, "runs", "--from", "bad-date")
	if code != exit.Usage {
		t.Fatalf("malformed --from: want exit %d, got %d (stderr=%s)", exit.Usage, code, stderr)
	}
}

func TestCLIDryRunNoSideEffectsNoSecretLeak(t *testing.T) {
	var hits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "touched")
	wfYAML := `name: Dry CLI
on:
  webhook:
    path: /hooks/dry
steps:
  - name: call
    http:
      method: POST
      url: ` + sink.URL + `/hello/${trigger.name}
      headers:
        Authorization: Bearer ${secrets.my_token}
  - name: write_file
    if: ${trigger.write == true}
    command:
      argv: [touch, "` + marker + `"]
`
	if err := os.WriteFile(filepath.Join(wfDir, "dry.yaml"), []byte(wfYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	payloadFile := filepath.Join(dir, "payload.json")
	if err := os.WriteFile(payloadFile, []byte(`{"name":"ada","write":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	secretVal := "cli-super-secret-value-8877"
	env := map[string]string{"ONQ_SECRET_MY_TOKEN": secretVal}

	// Text mode
	code, stdout, stderr := runEnv(t, env, "--data", dir, "run", "--dry-run", "--payload", payloadFile, "dry")
	if code != exit.OK {
		t.Fatalf("dry-run text exit %d: stderr=%s", code, stderr)
	}
	if strings.Contains(stdout, secretVal) || strings.Contains(stderr, secretVal) {
		t.Fatalf("dry-run text leaked raw secret:\nstdout=%s\nstderr=%s", stdout, stderr)
	}
	if !strings.Contains(stdout, "dry-run dry") || !strings.Contains(stdout, sink.URL+"/hello/ada") {
		t.Fatalf("unexpected dry-run text output:\n%s", stdout)
	}

	// JSON mode
	code, stdout, stderr = runEnv(t, env, "--data", dir, "--json", "run", "--dry-run", "--payload", payloadFile, "dry")
	if code != exit.OK {
		t.Fatalf("dry-run json exit %d: stderr=%s", code, stderr)
	}
	if strings.Contains(stdout, secretVal) {
		t.Fatalf("dry-run json leaked raw secret:\n%s", stdout)
	}
	var res engine.DryRunResult
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, stdout)
	}
	if len(res.Steps) != 2 || res.Steps[1].IfStatus != engine.IfTrue {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}

	// Zero side effects & zero SQLite DB created
	if hits.Load() != 0 {
		t.Fatalf("dry-run made %d HTTP requests", hits.Load())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("dry-run executed command step")
	}
	if _, err := os.Stat(filepath.Join(dir, store.FileName)); !os.IsNotExist(err) {
		t.Fatalf("dry-run created onq.db; should not touch history")
	}
}
