package api

import (
	"bytes"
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
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
)

func TestAPIRunsSearchDateRangeAndCursor(t *testing.T) {
	env := newTestEnv(t)

	seed := func(wf, status string, started time.Time, payload any, errMsg string) int64 {
		rec := env.db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{Trigger: "manual"})
		res := &engine.Result{Workflow: wf, Status: out.Running, Payload: payload, Started: started}
		rec.RunStarted(res)
		res.Status = status
		res.Error = errMsg
		res.Finished = started.Add(time.Second)
		rec.RunFinished(res)
		return res.ID
	}

	d1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	d3 := time.Date(2026, 12, 2, 23, 30, 0, 0, time.UTC)
	d4 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	_ = seed("echo", out.OK, d1, map[string]any{"msg": "100% ok"}, "")
	id2 := seed("echo", out.Failed, d2, map[string]any{"msg": "needle_alpha"}, "timeout reaching upstream")
	id3 := seed("echo", out.Failed, d3, map[string]any{"msg": "needle_beta"}, "timeout reaching upstream")
	_ = seed("echo", out.Failed, d4, map[string]any{"msg": "needle_gamma"}, "timeout reaching upstream")

	doGet := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+env.readToken)
		w := httptest.NewRecorder()
		env.handler.ServeHTTP(w, req)
		return w
	}

	// Malformed dates return 400
	if w := doGet("/api/v1/runs?from=not-a-date"); w.Code != http.StatusBadRequest {
		t.Fatalf("bad from: got %d, want 400: %s", w.Code, w.Body.String())
	}
	if w := doGet("/api/v1/runs?to=2026-13-45"); w.Code != http.StatusBadRequest {
		t.Fatalf("bad to: got %d, want 400: %s", w.Code, w.Body.String())
	}

	// Wildcard escaping: q=% matches only the run with literal "%"
	w := doGet("/api/v1/runs?q=%25")
	if w.Code != http.StatusOK {
		t.Fatalf("q=%%: got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Runs       []runSummary `json:"runs"`
		NextCursor string       `json:"next_cursor"`
		HasMore    bool         `json:"has_more"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 1 {
		t.Fatalf("q=%%: want 1 run, got %d", len(resp.Runs))
	}

	// Search + date range (to=2026-12-02 inclusive of full day) + cursor pagination (limit=1)
	w = doGet("/api/v1/runs?q=timeout&status=failed&from=2026-12-02&to=2026-12-02&limit=1")
	if w.Code != http.StatusOK {
		t.Fatalf("page 1: got %d: %s", w.Code, w.Body.String())
	}
	resp = struct {
		Runs       []runSummary `json:"runs"`
		NextCursor string       `json:"next_cursor"`
		HasMore    bool         `json:"has_more"`
	}{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 1 || resp.Runs[0].ID != id3 || !resp.HasMore || resp.NextCursor == "" {
		t.Fatalf("page 1: want id3 (%d) with has_more=true, got %+v", id3, resp)
	}

	// Page 2 using next_cursor
	w = doGet("/api/v1/runs?q=timeout&status=failed&from=2026-12-02&to=2026-12-02&limit=1&cursor=" + resp.NextCursor)
	if w.Code != http.StatusOK {
		t.Fatalf("page 2: got %d: %s", w.Code, w.Body.String())
	}
	resp = struct {
		Runs       []runSummary `json:"runs"`
		NextCursor string       `json:"next_cursor"`
		HasMore    bool         `json:"has_more"`
	}{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Runs) != 1 || resp.Runs[0].ID != id2 || resp.HasMore {
		t.Fatalf("page 2: want id2 (%d) with has_more=false, got %+v", id2, resp)
	}
}

func TestAPIDryRunNoSideEffectsNoSecretLeak(t *testing.T) {
	env := newTestEnv(t)

	var hits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	wfYAML := `name: Preview flow
on:
  webhook:
    path: /hooks/preview
steps:
  - name: call_api
    http:
      method: POST
      url: ` + sink.URL + `/u/${trigger.user}
      headers:
        Authorization: Bearer ${secrets.api_key}
  - name: conditional
    if: ${steps.call_api.status == 200}
    command:
      argv: [echo, "${steps.call_api.body.ok}"]
`
	if err := os.WriteFile(filepath.Join(env.dir, "workflows", "preview.yaml"), []byte(wfYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	env.svc.Scan()

	// Scoped token restricted to "echo" gets 404 on "preview", as if it did not exist
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workflows/preview/dry-run", bytes.NewBufferString(`{"payload":{"user":"ada"}}`))
	req.Header.Set("Authorization", "Bearer "+env.runToken)
	w := httptest.NewRecorder()
	env.handler.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("scoped token dry-run on disallowed workflow: got %d, want 404", w.Code)
	}

	// Read-scoped token succeeds
	req = httptest.NewRequest(http.MethodPost, "/api/v1/workflows/preview/dry-run", bytes.NewBufferString(`{"payload":{"user":"ada"}}`))
	req.Header.Set("Authorization", "Bearer "+env.readToken)
	w = httptest.NewRecorder()
	env.handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("dry-run: got %d: %s", w.Code, w.Body.String())
	}

	body := w.Body.String()
	if strings.Contains(body, env.secretVal) {
		t.Fatalf("dry-run response leaked raw secret: %s", body)
	}
	if !strings.Contains(body, "•••• ${secrets.api_key}") {
		t.Fatalf("dry-run response missing masked secret: %s", body)
	}
	if hits.Load() != 0 {
		t.Fatalf("dry-run executed %d HTTP requests, want 0", hits.Load())
	}
	runs, err := env.db.Runs("preview", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("dry-run recorded %d runs in SQLite, want 0", len(runs))
	}

	var res engine.DryRunResult
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Steps) != 2 || res.Steps[1].IfStatus != engine.IfUnresolved {
		t.Fatalf("unexpected dry-run steps: %+v", res.Steps)
	}
}
