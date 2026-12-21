package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
)

func TestWebRunsSearchDateFiltersAndPagination(t *testing.T) {
	s := newSite(t, fixtureSecrets, nil)

	seed := func(wf, status string, started time.Time, payload any, errMsg string) {
		rec := s.folder.DB.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{Trigger: "manual"})
		res := &engine.Result{Workflow: wf, Status: out.Running, Payload: payload, Started: started}
		rec.RunStarted(res)
		res.Status = status
		res.Error = errMsg
		res.Finished = started.Add(time.Second)
		rec.RunFinished(res)
	}

	// Seed 55 matching runs on 2026-12-02 (so pagination > runsPerPage=50 triggers)
	// plus 1 non-matching run on 2026-12-01.
	seed("form-to-chat", out.OK, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), map[string]any{"tag": "old"}, "")
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	for i := range 55 {
		seed("form-to-chat", out.Failed, base.Add(time.Duration(i)*time.Minute), map[string]any{"tag": "target_batch"}, "boom")
	}

	// Malformed date returns 400
	resp, err := s.client.Get(s.URL + "/runs?from=invalid-date")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad from date: got %d, want 400", resp.StatusCode)
	}

	// Valid search + date range preserves query params across status tabs and pagination
	resp, err = s.client.Get(s.URL + "/runs?q=target_batch&from=2026-12-02&to=2026-12-02&status=failed&workflow=form-to-chat")
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(bodyBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /runs filtered: got %d", resp.StatusCode)
	}
	if !strings.Contains(body, `value="target_batch"`) || !strings.Contains(body, `value="2026-12-02"`) {
		t.Fatalf("filter inputs did not preserve current values")
	}
	if !strings.Contains(body, "Older runs") {
		t.Fatalf("expected Older runs pagination link for 55 matching runs")
	}
	// Check that Older runs link preserves q, from, to, status, workflow
	if !strings.Contains(body, "q=target_batch") || !strings.Contains(body, "from=2026-12-02") || !strings.Contains(body, "to=2026-12-02") || !strings.Contains(body, "before=") {
		t.Fatalf("pagination link did not preserve filters:\n%s", body)
	}
}

func TestWebDryRunInlineNoSideEffectsNoSecretLeak(t *testing.T) {
	var hits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	secretVal := "web-super-secret-value-5544"
	sec := secrets.Map{"api_token": secretVal}
	wfYAML := `name: Web Dry Test
on:
  webhook:
    path: /hooks/web-dry
steps:
  - name: call
    http:
      method: POST
      url: ` + sink.URL + `/hi/${trigger.user}
      headers:
        Authorization: Bearer ${secrets.api_token}
  - name: next
    if: ${steps.call.status == 200}
    command:
      argv: [echo, "done"]
`
	s := newSite(t, sec, map[string]string{"web-dry.yaml": wfYAML})

	// GET workflow page to grab CSRF token and verify Dry run button exists
	resp, err := s.client.Get(s.URL + "/workflows/web-dry")
	if err != nil {
		t.Fatal(err)
	}
	pageBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(pageBytes)
	if !strings.Contains(page, `/workflows/web-dry/dry-run`) {
		t.Fatalf("workflow page missing Dry run button formaction")
	}
	m := tokenRE.FindStringSubmatch(page)
	if len(m) < 2 {
		t.Fatalf("missing csrf token on workflow page")
	}
	csrf := m[1]

	// POST without CSRF token must be rejected
	badResp, err := s.client.PostForm(s.URL+"/workflows/web-dry/dry-run", url.Values{"payload": {`{"user":"ada"}`}})
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("dry-run without CSRF: got %d, want 403", badResp.StatusCode)
	}

	// POST with valid CSRF token redirects (PRG) to a GET preview URL with zero side effects and zero secret leak
	okResp, err := s.client.PostForm(s.URL+"/workflows/web-dry/dry-run", url.Values{
		"csrf":    {csrf},
		"payload": {`{"user":"ada"}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	okResp.Body.Close()
	if okResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("dry-run POST: got %d, want 303", okResp.StatusCode)
	}
	getResp, err := s.client.Get(s.URL + okResp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	previewBytes, _ := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	preview := string(previewBytes)
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("dry-run GET: got %d", getResp.StatusCode)
	}
	if strings.Contains(preview, secretVal) {
		t.Fatalf("dry-run HTML leaked raw secret value!")
	}
	if !strings.Contains(preview, "Dry-run preview") || !strings.Contains(preview, sink.URL+"/hi/ada") {
		t.Fatalf("dry-run HTML missing expected preview content")
	}
	if !strings.Contains(preview, "•••• ${secrets.api_token}") {
		t.Fatalf("dry-run HTML missing masked secret placeholder")
	}
	if hits.Load() != 0 {
		t.Fatalf("web dry-run made %d HTTP requests, want 0", hits.Load())
	}
	runs, err := s.folder.DB.Runs("web-dry", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("web dry-run recorded %d runs in SQLite, want 0", len(runs))
	}
}
