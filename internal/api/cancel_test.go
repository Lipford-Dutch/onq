package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// A cancel through REST ends the run cancelled, with the token's name; the
// status filter finds it; a resume that would pass on a redacted output is
// refused with the run's id in the advice.
func TestCancelAndRefusedResumeAPI(t *testing.T) {
	env := newTestEnv(t)
	for name, src := range map[string]string{
		"slow": `name: Slow
on: {webhook: {path: /hooks/slow}}
steps:
  - name: wait
    command: {argv: [sleep, "30"]}
`,
		"leaky": `name: Leaky
on: {webhook: {path: /hooks/leaky}}
steps:
  - name: say
    command: {argv: [echo, "${secrets.api_key}"]}
  - name: fail
    command: {argv: [sh, -c, "exit 1"]}
`,
	} {
		if err := os.WriteFile(filepath.Join(env.dir, "workflows", name+".yaml"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env.svc.Scan()
	w := env.do("POST", "/api/v1/workflows/slow/run", env.adminToken, `{}`, nil)
	var fired struct {
		RunID int64 `json:"run_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &fired); err != nil || fired.RunID == 0 {
		t.Fatalf("run: %d %s", w.Code, w.Body)
	}
	time.Sleep(100 * time.Millisecond)
	if w := env.do("POST", "/api/v1/runs/1/cancel", env.adminToken, "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"cancelled":true`) {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
	var run struct {
		Status      string  `json:"status"`
		CancelledBy *string `json:"cancelled_by"`
		Error       string  `json:"error"`
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		w = env.do("GET", "/api/v1/runs/1", env.adminToken, "", nil)
		_ = json.Unmarshal(w.Body.Bytes(), &run)
		if run.Status != "running" {
			break
		}
	}
	if run.Status != "cancelled" || run.CancelledBy == nil || *run.CancelledBy != "token:admin-bot" || run.Error != "cancelled by token:admin-bot" {
		t.Fatalf("run 1: %s", w.Body)
	}
	req := httptest.NewRequest("GET", "/metrics", nil)
	req.Header.Set("Authorization", "Bearer "+env.adminToken)
	mw := httptest.NewRecorder()
	env.handler.Metrics().ServeHTTP(mw, req)
	if !strings.Contains(mw.Body.String(), `onq_runs_total{status="cancelled"} 1`) {
		t.Fatalf("metrics: %d %s", mw.Code, mw.Body)
	}
	if w := env.do("GET", "/api/v1/runs?status=cancelled", env.adminToken, "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("filter: %d %s", w.Code, w.Body)
	}
	if w := env.do("POST", "/api/v1/workflows/leaky/run", env.adminToken, `{"wait":true}`, nil); w.Code != 200 {
		t.Fatalf("leaky: %d %s", w.Code, w.Body)
	}
	w = env.do("POST", "/api/v1/runs/2/rerun", env.adminToken, `{}`, nil)
	if w.Code != 422 || !strings.Contains(w.Body.String(), `step \"say\"`) || !strings.Contains(w.Body.String(), "all: true re-runs every step, and from_step re-runs from an earlier step") || strings.Contains(w.Body.String(), "onq rerun") {
		t.Fatalf("rerun: %d %s", w.Code, w.Body)
	}
}

// cancelled_by is null when nobody is known, and absent for other runs.
func TestCancelledByNull(t *testing.T) {
	for _, tc := range []struct {
		run  store.Run
		want string
	}{
		{store.Run{ID: 1, Status: out.Cancelled}, `"cancelled_by":null`},
		{store.Run{ID: 2, Status: out.Cancelled, CancelledBy: "keith"}, `"cancelled_by":"keith"`},
		{store.Run{ID: 3, Status: out.Failed}, ""},
	} {
		b, err := json.Marshal(formatRunDetail(&tc.run, nil, false))
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == "" && strings.Contains(string(b), "cancelled_by") || tc.want != "" && !strings.Contains(string(b), tc.want) {
			t.Errorf("run %d: %s", tc.run.ID, b)
		}
	}
}

// A rerun over REST whose stored payload holds a credential header history
// did not keep, read by a step, is refused before it starts, in REST's words.
func TestRerunMaskedPayloadAPI(t *testing.T) {
	env := newTestEnv(t)
	src := `name: Hdr
on: {webhook: {path: /hooks/hdr}}
steps:
  - name: b
    command: {argv: [sh, -c, "exit 1"]}
  - name: send
    command: {argv: [echo, '${trigger.headers["x-api-key"]}']}
`
	if err := os.WriteFile(filepath.Join(env.dir, "workflows", "hdr.yaml"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	env.svc.Scan()
	if w := env.do("POST", "/api/v1/workflows/hdr/run", env.adminToken, `{"wait":true,"payload":{"headers":{"x-api-key":"•••• (not stored)"}}}`, nil); w.Code != 200 {
		t.Fatalf("run: %d %s", w.Code, w.Body)
	}
	for _, body := range []string{`{}`, `{"all":true}`} {
		w := env.do("POST", "/api/v1/runs/1/rerun", env.adminToken, body, nil)
		if w.Code != 422 || !strings.Contains(w.Body.String(), `its input uses a value the history did not keep (trigger.headers[\"x-api-key\"])`) ||
			!strings.Contains(w.Body.String(), "(`payload`)") || strings.Contains(w.Body.String(), "--payload") {
			t.Fatalf("rerun %s: %d %s", body, w.Code, w.Body)
		}
	}
	if w := env.do("POST", "/api/v1/runs/1/rerun", env.adminToken, `{"all":true,"payload":{"headers":{"x-api-key":"realkey-ABCDEF-123"}}}`, nil); w.Code != 202 {
		t.Fatalf("rerun with a payload: %d %s", w.Code, w.Body)
	}
}
