package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/lockout"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

type testEnv struct {
	dir        string
	db         *store.DB
	svc        *triggers.Service
	files      *wfiles.Store
	tokLive    *tokens.Live
	handler    *Handler
	adminToken string
	readToken  string
	runToken   string
	secretVal  string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secretVal := "top-secret-api-value-9911"
	wfYAML := `name: Echo flow
on:
  webhook:
    path: /hooks/echo
steps:
  - name: say
    command:
      argv: [echo, "hi ${secrets.api_key}"]
`
	if err := os.WriteFile(filepath.Join(wfDir, "echo.yaml"), []byte(wfYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	sec := secrets.Map{"api_key": secretVal}
	secretPath := filepath.Join(dir, secrets.FileName)
	svc := triggers.New(triggers.Options{
		Dir:         wfDir,
		DB:          db,
		Secrets:     sec,
		SecretsFile: secretPath,
		LoadSecrets: func() (secrets.Store, error) { return secrets.OpenFile(secretPath) },
	})
	svc.Start()
	t.Cleanup(func() { svc.Stop(2 * time.Second) })

	files := wfiles.New(wfiles.Options{
		Dir:     wfDir,
		Secrets: func() (secrets.Store, error) { return sec, nil },
	})
	tokLive, err := tokens.OpenLive(filepath.Join(dir, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var adminPlain, readPlain, runPlain string
	_, err = tokLive.Update(func(s *tokens.Set) error {
		var err error
		_, adminPlain, err = s.Add(tokens.CreateOptions{Name: "admin-bot", Scopes: []tokens.Scope{tokens.ScopeAdmin}})
		if err != nil {
			return err
		}
		_, readPlain, err = s.Add(tokens.CreateOptions{Name: "reader", Scopes: []tokens.Scope{tokens.ScopeRead}})
		if err != nil {
			return err
		}
		_, runPlain, err = s.Add(tokens.CreateOptions{Name: "runner", Scopes: []tokens.Scope{tokens.ScopeRun}, Workflows: []string{"echo"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{
		Version:    "0.3.0-test",
		DB:         db,
		Service:    svc,
		Files:      files,
		MCPServers: map[string]config.MCPServer{},
		Agents:     map[string]config.Agent{"local": {URL: "http://127.0.0.1:11434/v1", Model: "llama3.2"}},
		Tokens:     tokLive,
		Auth:       &tokens.Authenticator{Live: tokLive},
	})
	return &testEnv{
		dir: dir, db: db, svc: svc, files: files, tokLive: tokLive, handler: h,
		adminToken: adminPlain, readToken: readPlain, runToken: runPlain, secretVal: secretVal,
	}
}

func (e *testEnv) do(method, path, token, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	e.handler.ServeHTTP(rr, req)
	return rr
}

func TestOpenAPISpecValid(t *testing.T) {
	var spec map[string]any
	if err := json.Unmarshal(OpenAPISpec(), &spec); err != nil {
		t.Fatalf("invalid openapi.json: %v", err)
	}
	if spec["openapi"] != "3.1.0" {
		t.Fatalf("openapi = %v, want 3.1.0", spec["openapi"])
	}
	paths, _ := spec["paths"].(map[string]any)
	required := []string{
		"/health", "/openapi.json", "/skill.md",
		"/workflows", "/workflows/{slug}", "/workflows/{slug}/run",
		"/workflows/{slug}/pause", "/workflows/{slug}/resume", "/workflows/{slug}/validate",
		"/runs", "/runs/{id}", "/runs/{id}/rerun", "/runs/{id}/cancel",
		"/events", "/secrets", "/mcp-servers", "/mcp-servers/{name}/tools",
		"/agents", "/tokens", "/tokens/{id}",
	}
	for _, p := range required {
		if _, ok := paths[p]; !ok {
			t.Errorf("openapi.json missing path %s", p)
		}
	}
}

func TestAuthScopesAndConcurrentBurst(t *testing.T) {
	env := newTestEnv(t)

	// Missing auth -> 401 RFC 9457 problem+json
	rr := env.do("GET", "/api/v1/workflows", "", "", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: status=%d, want 401", rr.Code)
	}
	if !strings.Contains(rr.Header().Get("Content-Type"), "application/problem+json") {
		t.Fatalf("expected problem+json, got %q", rr.Header().Get("Content-Type"))
	}

	// Read token can list workflows, cannot edit or access tokens
	if rr := env.do("GET", "/api/v1/workflows", env.readToken, "", nil); rr.Code != http.StatusOK {
		t.Fatalf("read workflows: status=%d", rr.Code)
	}
	if rr := env.do("GET", "/api/v1/tokens", env.readToken, "", nil); rr.Code != http.StatusForbidden {
		t.Fatalf("read tokens: status=%d, want 403", rr.Code)
	}

	// Concurrent valid burst of 25 requests must NEVER hit 429
	var wg sync.WaitGroup
	errs := make(chan int, 25)
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := env.do("GET", "/api/v1/health", env.readToken, "", nil)
			if r.Code != http.StatusOK {
				errs <- r.Code
			}
		}()
	}
	wg.Wait()
	close(errs)
	for code := range errs {
		t.Fatalf("concurrent valid request got status %d, want 200", code)
	}
}

func TestRedactRunReplay(t *testing.T) {
	load := func() (*secrets.Redactor, error) {
		return secrets.NewRedactor(secrets.Map{"key": "later-value", "other": "workflow"}), nil
	}
	for _, body := range []string{
		`{"workflow":"echo","run_id":9007199254740993,"error":"later-value"}`,
		`{"workflow":"echo","run_id":9007199254740993,"run":{"error":"later-value","workflow_yaml":"later-value","payload":{"later-value":true},"steps":[{"error":"later-value","input":["later-value"],"output":"later-value"}]}}`,
	} {
		raw, err := RedactRunReplay(body, load)
		if err != nil {
			t.Fatal(err)
		}
		got := string(raw)
		if strings.Contains(got, "later-value") || strings.Count(got, secrets.Mask) != strings.Count(body, "later-value") {
			t.Error("expected a mask for every occurrence")
		}
		if !strings.Contains(got, `"workflow":"echo"`) || !strings.Contains(got, `"run_id":9007199254740993`) {
			t.Error("replay changed a protocol field or run ID")
		}
	}
}

func TestWaitedRunReplay(t *testing.T) {
	env := newTestEnv(t)
	const literal = "later-value-5521"
	const body = `{"payload":{"name":"later-value-5521"},"wait":true}`
	headers := map[string]string{"Idempotency-Key": "waited"}
	run := func() *httptest.ResponseRecorder {
		return env.do("POST", "/api/v1/workflows/echo/run", env.runToken, body, headers)
	}
	first := run()
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), literal) {
		t.Fatal("expected the original payload")
	}
	path := filepath.Join(env.dir, secrets.FileName)
	if err := secrets.SetInFile(path, "api_key", env.secretVal); err != nil {
		t.Fatal(err)
	}
	if err := secrets.SetInFile(path, "later", literal); err != nil {
		t.Fatal(err)
	}
	env.svc.Scan()
	if env.handler.redactor().String(literal) == literal {
		t.Fatal("service has not loaded the updated secrets")
	}
	replay := run()
	if replay.Code != http.StatusOK || replay.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("expected replay, got %d %v", replay.Code, replay.Header())
	}
	got := replay.Body.String()
	if strings.Contains(got, literal) || !strings.Contains(got, secrets.Mask+" ${secrets.later}") {
		t.Error("expected the current mask in the replay")
	}
}

func TestWorkflowCRUDRunIdempotencyAndRedaction(t *testing.T) {
	env := newTestEnv(t)

	// Run with wait=true and Idempotency-Key
	rr := env.do("POST", "/api/v1/workflows/echo/run", env.runToken, `{"payload":{"a":1},"wait":true,"wait_timeout_ms":5000}`, map[string]string{
		"Idempotency-Key": "idem-1",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("run wait: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), env.secretVal) {
		t.Fatalf("secret leaked in run response: %s", rr.Body.String())
	}

	// Replay with same key & payload returns cached response
	rr2 := env.do("POST", "/api/v1/workflows/echo/run", env.runToken, `{"payload":{"a":1},"wait":true,"wait_timeout_ms":5000}`, map[string]string{
		"Idempotency-Key": "idem-1",
	})
	if rr2.Code != http.StatusOK || rr2.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("idempotency replay failed: status=%d headers=%v", rr2.Code, rr2.Header())
	}

	// Same key with different payload returns 409 Conflict
	rr3 := env.do("POST", "/api/v1/workflows/echo/run", env.runToken, `{"payload":{"a":2}}`, map[string]string{
		"Idempotency-Key": "idem-1",
	})
	if rr3.Code != http.StatusConflict {
		t.Fatalf("idempotency conflict: status=%d, want 409", rr3.Code)
	}

	// Verify fired_by attribution in runs list
	runsRR := env.do("GET", "/api/v1/runs?fired_by=token:runner", env.readToken, "", nil)
	if runsRR.Code != http.StatusOK || !strings.Contains(runsRR.Body.String(), `"fired_by":"token:runner"`) {
		t.Fatalf("runs list missing fired_by: status=%d body=%s", runsRR.Code, runsRR.Body.String())
	}

	// Secrets endpoint returns names only, never values
	secRR := env.do("GET", "/api/v1/secrets", env.readToken, "", nil)
	if secRR.Code != http.StatusOK || !strings.Contains(secRR.Body.String(), `"api_key"`) {
		t.Fatalf("secrets list failed: %d %s", secRR.Code, secRR.Body.String())
	}
	if strings.Contains(secRR.Body.String(), env.secretVal) {
		t.Fatal("secret value leaked in /api/v1/secrets")
	}

	// Pause & Resume
	if r := env.do("POST", "/api/v1/workflows/echo/pause", env.adminToken, "", nil); r.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", r.Code, r.Body.String())
	}
	if r := env.do("POST", "/api/v1/workflows/echo/resume", env.adminToken, "", nil); r.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", r.Code, r.Body.String())
	}

	// ETag / If-Match conflict check
	getRR := env.do("GET", "/api/v1/workflows/echo", env.adminToken, "", nil)
	if getRR.Code != http.StatusOK || getRR.Header().Get("ETag") == "" {
		t.Fatalf("get workflow missing ETag: %d", getRR.Code)
	}
	putBad := env.do("PUT", "/api/v1/workflows/echo", env.adminToken, `{"text":"name: X\non:\n  webhook:\n    path: /hooks/echo\nsteps:\n  - name: s\n    stop: ok\n"}`, map[string]string{
		"If-Match": `"stale-hash"`,
	})
	if putBad.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale If-Match: status=%d, want 412", putBad.Code)
	}
	// A list of ETags matches when any of them is current.
	putList := env.do("PUT", "/api/v1/workflows/echo", env.adminToken, `{"text":"name: X\non:\n  webhook:\n    path: /hooks/echo\nsteps:\n  - name: s\n    stop: ok\n"}`, map[string]string{
		"If-Match": `"zzz", ` + getRR.Header().Get("ETag"),
	})
	if putList.Code != http.StatusOK {
		t.Fatalf("If-Match list with the current ETag: status=%d %s, want 200", putList.Code, putList.Body.String())
	}
	putList = env.do("PUT", "/api/v1/workflows/echo", env.adminToken, `{"text":"name: Y\non:\n  webhook:\n    path: /hooks/echo\nsteps:\n  - name: s\n    stop: ok\n"}`, map[string]string{
		"If-Match": `"zzz", W/"yyy"`,
	})
	if putList.Code != http.StatusPreconditionFailed {
		t.Fatalf("If-Match list of stale ETags: status=%d, want 412", putList.Code)
	}
	// A weak tag never matches, even the current one.
	cur := env.do("GET", "/api/v1/workflows/echo", env.adminToken, "", nil).Header().Get("ETag")
	putWeak := env.do("PUT", "/api/v1/workflows/echo", env.adminToken, `{"text":"name: Z\non:\n  webhook:\n    path: /hooks/echo\nsteps:\n  - name: s\n    stop: ok\n"}`, map[string]string{
		"If-Match": "W/" + cur,
	})
	if putWeak.Code != http.StatusPreconditionFailed {
		t.Fatalf("If-Match with a weak current ETag: status=%d, want 412", putWeak.Code)
	}

	// Skill.md has no secret values
	skillRR := env.do("GET", "/api/v1/skill.md", env.readToken, "", nil)
	if skillRR.Code != http.StatusOK || !strings.Contains(skillRR.Body.String(), "${secrets.api_key}") {
		t.Fatalf("skill.md failed: %d %s", skillRR.Code, skillRR.Body.String())
	}
	if strings.Contains(skillRR.Body.String(), env.secretVal) {
		t.Fatal("secret value leaked in skill.md")
	}

	// Public discovery endpoints contain zero workflow names or secret values
	llmsRR := httptest.NewRecorder()
	env.handler.HandleLLMsTxt(llmsRR, httptest.NewRequest("GET", "/llms.txt", nil))
	if llmsRR.Code != http.StatusOK || strings.Contains(llmsRR.Body.String(), "echo") || strings.Contains(llmsRR.Body.String(), env.secretVal) {
		t.Fatalf("llms.txt invalid or leaked info: %d %s", llmsRR.Code, llmsRR.Body.String())
	}
	wkRR := httptest.NewRecorder()
	env.handler.HandleWellKnown(wkRR, httptest.NewRequest("GET", "/.well-known/onq.json", nil))
	if wkRR.Code != http.StatusOK || strings.Contains(wkRR.Body.String(), "echo") || strings.Contains(wkRR.Body.String(), env.secretVal) {
		t.Fatalf("well-known invalid or leaked info: %d %s", wkRR.Code, wkRR.Body.String())
	}
}

func TestEventsPollingAndSSE(t *testing.T) {
	env := newTestEnv(t)
	srv := httptest.NewServer(env.handler)
	defer srv.Close()

	// Fire a run so events exist
	r := env.do("POST", "/api/v1/workflows/echo/run", env.adminToken, `{"wait":true,"wait_timeout_ms":5000}`, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("run: %d %s", r.Code, r.Body.String())
	}

	// Poll JSON
	pollRR := env.do("GET", "/api/v1/events?after=0", env.readToken, "", nil)
	if pollRR.Code != http.StatusOK || !strings.Contains(pollRR.Body.String(), `"run.finished"`) {
		t.Fatalf("poll events: %d %s", pollRR.Code, pollRR.Body.String())
	}
	if strings.Contains(pollRR.Body.String(), env.secretVal) {
		t.Fatal("secret value leaked in events")
	}

	// SSE stream receives existing events and closes cleanly on ctx cancel
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/v1/events?after=0", nil)
	req.Header.Set("Authorization", "Bearer "+env.readToken)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	sc := bufio.NewScanner(resp.Body)
	var buf bytes.Buffer
	for sc.Scan() {
		line := sc.Text()
		buf.WriteString(line + "\n")
		if strings.Contains(line, `"run.finished"`) {
			cancel()
			break
		}
	}
	if !strings.Contains(buf.String(), "event: run.finished") {
		t.Fatalf("SSE did not receive run.finished: %s", buf.String())
	}
}

func TestResumeAPI(t *testing.T) {
	env := newTestEnv(t)
	wf := `name: Resume
on: {webhook: {path: /hooks/resume}}
steps:
  - name: first
    command: {argv: [printf, paid]}
  - name: finish
    command: {argv: [test, "${steps.first.stdout}-${trigger.mode}", "=", paid-good]}
`
	if err := os.WriteFile(filepath.Join(env.dir, "workflows", "resume.yaml"), []byte(wf), 0600); err != nil {
		t.Fatal(err)
	}
	env.svc.Scan()
	post := func(path, body string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+env.adminToken)
		w := httptest.NewRecorder()
		env.handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	post("workflows/resume/run", `{"wait":true,"payload":{"mode":"bad"}}`, 200)
	post("runs/1/rerun", `{"from_step":"unknown"}`, 422)
	post("runs/1/rerun", `{"wait":true,"from_step":"finish","payload":{"mode":"good"}}`, 200)
	run, err := env.db.Get(2)
	if err != nil || run.Status != "ok" || run.RerunOf != 1 || run.Steps[0].Status != "reused" {
		t.Fatalf("%+v %v", run, err)
	}
}

// TestValidTokenDoesNotClearFailures checks that a right token from an
// address leaves the wrong ones another client sent from it counted, that
// a wrong token shaped like a scoped one still counts, and that a client
// with a right scoped token is never answered 429, however many wrong
// tokens come from its address.
func TestValidTokenDoesNotClearFailures(t *testing.T) {
	env := newTestEnv(t)
	burst := func() {
		t.Helper()
		var wg sync.WaitGroup
		codes := make(chan int, 100)
		for i := 0; i < 100; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes <- env.do("GET", "/api/v1/health", env.readToken, "", nil).Code
			}()
		}
		wg.Wait()
		close(codes)
		for c := range codes {
			if c != http.StatusOK {
				t.Fatalf("valid burst: status %d, want 200", c)
			}
		}
	}
	burst()
	wrong := tokens.Prefix + "00000000_" + strings.Repeat("x", 43)
	for i := 0; i < lockout.FreeTries; i++ {
		if rr := env.do("GET", "/api/v1/health", wrong, "", nil); rr.Code != http.StatusUnauthorized {
			t.Fatalf("wrong token %d: %d", i+1, rr.Code)
		}
		if rr := env.do("GET", "/api/v1/health", env.readToken, "", nil); rr.Code != http.StatusOK {
			t.Fatalf("valid token after wrong %d: %d", i+1, rr.Code)
		}
	}
	if rr := env.do("GET", "/api/v1/health", "not-a-scoped-token", "", nil); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth wrong token after valid ones between: %d, want 429", rr.Code)
	}
	burst()
}
