package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func TestDryRunNoSideEffectsNoSecretLeak(t *testing.T) {
	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	marker := filepath.Join(t.TempDir(), "should-not-exist")
	secretVal := "super-secret-token-value-xyz987"
	sec := secrets.Map{"api_token": secretVal}

	yamlSrc := `name: Dry run safety test
on:
  webhook:
    path: /hooks/test
steps:
  - name: fetch
    http:
      method: POST
      url: ` + srv.URL + `/items/${trigger.body.id}
      headers:
        Authorization: Bearer ${secrets.api_token}
      json:
        user: ${trigger.body.user}
        token_copy: ${secrets.api_token}
  - name: side_effect
    if: ${trigger.body.env == "prod"}
    command:
      argv: [touch, "` + marker + `"]
  - name: after_fetch
    if: ${steps.fetch.status == 200}
    http:
      method: POST
      url: ` + srv.URL + `/notify
      json:
        text: "Hello ${steps.fetch.body.name} for id ${trigger.body.id}"
        secret: ${secrets.api_token}
  - name: skipped_branch
    if: ${trigger.body.env == "staging"}
    command:
      argv: [echo, "staging"]
on_failure:
  - name: alert
    http:
      method: POST
      url: ` + srv.URL + `/alert
      json:
        err: ${run.error}
`
	wf, errs := workflow.Parse("dry-test.yaml", []byte(yamlSrc), sec)
	if len(errs) > 0 {
		t.Fatalf("parse failed: %v", errs)
	}

	payload := map[string]any{
		"body": map[string]any{
			"id":     "42",
			"user":   "ada",
			"env":    "prod",
			"leaked": secretVal, // even if caller passed secret in payload, it must be redacted!
		},
	}

	res := DryRun(context.Background(), wf, payload, DryRunOptions{Secrets: sec})

	// 1. ZERO side effects!
	if httpHits.Load() != 0 {
		t.Fatalf("DryRun made %d HTTP requests; want 0", httpHits.Load())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("DryRun executed command step and created %s", marker)
	}

	// 2. ZERO secret leakage anywhere in serialized output!
	rawJSON, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), secretVal) {
		t.Fatalf("DryRun leaked raw secret value in output:\n%s", string(rawJSON))
	}
	if !strings.Contains(string(rawJSON), "•••• ${secrets.api_token}") {
		t.Fatalf("DryRun output missing masked secret placeholder:\n%s", string(rawJSON))
	}

	// 3. No expression errors (unresolved prior step output is NOT an error)
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected dry-run errors: %v", res.Errors)
	}

	// 4. Verify step previews
	if len(res.Steps) != 5 {
		t.Fatalf("got %d steps, want 5", len(res.Steps))
	}

	// Step 0: fetch — trigger expressions resolved, secret masked
	s0 := res.Steps[0]
	if s0.IfStatus != IfNone || s0.WouldRun != "yes" {
		t.Errorf("fetch: if_status=%s would_run=%s", s0.IfStatus, s0.WouldRun)
	}
	cfg0 := s0.Config.(map[string]any)
	if cfg0["url"] != srv.URL+"/items/42" {
		t.Errorf("fetch url = %v, want %s", cfg0["url"], srv.URL+"/items/42")
	}
	hdrs := cfg0["headers"].(map[string]any)
	if hdrs["Authorization"] != "Bearer •••• ${secrets.api_token}" {
		t.Errorf("fetch Authorization = %v", hdrs["Authorization"])
	}

	// Step 1: side_effect — if: true
	s1 := res.Steps[1]
	if s1.IfStatus != IfTrue || s1.WouldRun != "yes" {
		t.Errorf("side_effect: if_status=%s would_run=%s", s1.IfStatus, s1.WouldRun)
	}

	// Step 2: after_fetch — if: unresolved, partial config resolves trigger.body.id and masks secret while keeping steps.fetch.body.name unresolved
	s2 := res.Steps[2]
	if s2.IfStatus != IfUnresolved || s2.WouldRun != "maybe" {
		t.Errorf("after_fetch: if_status=%s would_run=%s", s2.IfStatus, s2.WouldRun)
	}
	if len(s2.Unresolved) < 2 {
		t.Errorf("after_fetch: expected unresolved notes for if and json.text, got %v", s2.Unresolved)
	}
	cfg2 := s2.Config.(map[string]any)
	j2 := cfg2["json"].(map[string]any)
	if j2["text"] != "Hello ${steps.fetch.body.name} for id 42" {
		t.Errorf("after_fetch json.text = %q", j2["text"])
	}
	if j2["secret"] != "•••• ${secrets.api_token}" {
		t.Errorf("after_fetch json.secret = %q", j2["secret"])
	}

	// Step 3: skipped_branch — if: false
	s3 := res.Steps[3]
	if s3.IfStatus != IfFalse || s3.WouldRun != "no" {
		t.Errorf("skipped_branch: if_status=%s would_run=%s", s3.IfStatus, s3.WouldRun)
	}
	if s3.Config != nil {
		t.Errorf("skipped_branch should not resolve config, got %v", s3.Config)
	}

	// Step 4: on_failure alert
	s4 := res.Steps[4]
	if s4.Phase != "on_failure" || s4.WouldRun != "yes" {
		t.Errorf("alert: phase=%s would_run=%s", s4.Phase, s4.WouldRun)
	}
}

func TestDryRunExpressionErrorsAndForEach(t *testing.T) {
	yamlSrc := `name: Errors and foreach
on:
  webhook:
    path: /hooks/fe
steps:
  - name: bad_if
    if: ${trigger.body.missing_field == "x"}
    command:
      argv: [echo, hi]
  - name: loop
    for_each: ${trigger.items}
    command:
      argv: [echo, "${item.name}", "idx=${index}"]
`
	wf, errs := workflow.Parse("fe.yaml", []byte(yamlSrc), secrets.Map{})
	if len(errs) > 0 {
		t.Fatalf("parse failed: %v", errs)
	}
	res := DryRun(context.Background(), wf, map[string]any{
		"items": []any{
			map[string]any{"name": "first"},
			map[string]any{"name": "second"},
		},
	}, DryRunOptions{})

	if len(res.Errors) == 0 {
		t.Fatal("expected expression error for bad_if")
	}
	if res.Steps[0].IfStatus != IfError || res.Steps[0].WouldRun != "no" {
		t.Errorf("bad_if: if_status=%s would_run=%s err=%s", res.Steps[0].IfStatus, res.Steps[0].WouldRun, res.Steps[0].IfError)
	}
	s1 := res.Steps[1]
	if s1.ForEachCount == nil || *s1.ForEachCount != 2 {
		t.Fatalf("loop for_each_count = %v, want 2", s1.ForEachCount)
	}
	cfg1 := s1.Config.(map[string]any)
	argv := cfg1["argv"].([]any)
	if len(argv) != 3 || argv[1] != "first" || argv[2] != "idx=0" {
		t.Errorf("loop argv preview = %v, want [echo first idx=0]", argv)
	}
}

func TestPreviewHTTPBodies(t *testing.T) {
	sec := secrets.Map{"key": "planted-secret"}
	src := `name: Preview
on:
  webhook:
    path: /hooks/preview
steps:
  - name: send
    http:
      url: https://example.com
      query: {token: "${secrets.key}"}
      raw_body: "raw ${trigger.body.id} ${secrets.key}"
  - name: upload
    http:
      url: https://example.com
      multipart:
        fields: {token: "${secrets.key}"}
        files: {data: "${trigger.body.id}.txt"}
`
	wf, errs := workflow.Parse("preview.yaml", []byte(src), sec)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	result := DryRun(t.Context(), wf, map[string]any{"body": map[string]any{"id": "42"}}, DryRunOptions{Secrets: sec})
	b, err := json.Marshal(result)
	if err != nil || strings.Contains(string(b), sec["key"]) || !strings.Contains(string(b), "raw 42") || !strings.Contains(string(b), "42.txt") || strings.Count(string(b), secrets.Mask) < 3 {
		t.Fatalf("%v %s", err, b)
	}
	if _, errs := workflow.Parse("preview.yaml", []byte(strings.Replace(src, "${trigger.body.id}.txt", "../secrets", 1)), sec); len(errs) == 0 {
		t.Fatal("accepted unsafe upload")
	}
	for _, bad := range []string{"json: {}", "form: {}", "multipart: {}"} {
		if _, errs := workflow.Parse("preview.yaml", []byte(strings.Replace(src, "      query:", "      "+bad+"\n      query:", 1)), sec); len(errs) == 0 {
			t.Error(bad)
		}
	}
}
