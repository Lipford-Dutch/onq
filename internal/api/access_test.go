package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

// addToken adds a token to the env's tokens.yaml and returns its plaintext.
func (e *testEnv) addToken(t *testing.T, name string, scopes []tokens.Scope, workflows ...string) string {
	t.Helper()
	var plain string
	if _, err := e.tokLive.Update(func(s *tokens.Set) error {
		var err error
		_, plain, err = s.Add(tokens.CreateOptions{Name: name, Scopes: scopes, Workflows: workflows})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return plain
}

// addRun records a finished run of workflow with its two events.
func (e *testEnv) addRun(t *testing.T, workflow string) int64 {
	t.Helper()
	id, err := e.db.Recorder(nil, store.Meta{Trigger: "api"}).Skipped(workflow, map[string]any{}, time.Now(), "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"run.started", "run.finished"} {
		if _, err := e.db.AppendEvent(typ, workflow, id, map[string]any{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func decodeJSON(t *testing.T, rr *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rr.Body.Bytes(), v); err != nil {
		t.Fatalf("decode %s: %v", rr.Body, err)
	}
}

// TestAllowListPages checks that a token limited to a workflow gets full
// pages of its own runs and events when other workflows ran more recently.
func TestAllowListPages(t *testing.T) {
	env := newTestEnv(t)
	rda := env.addToken(t, "rda", []tokens.Scope{tokens.ScopeRead}, "a")
	first := env.addRun(t, "a")
	for range 25 {
		env.addRun(t, "b")
	}
	last := env.addRun(t, "a")

	var runs struct {
		Runs    []runSummary `json:"runs"`
		HasMore bool         `json:"has_more"`
	}
	rr := env.do("GET", "/api/v1/runs?limit=20", rda, "", nil)
	decodeJSON(t, rr, &runs)
	if rr.Code != 200 || len(runs.Runs) != 2 || runs.Runs[0].ID != last || runs.Runs[1].ID != first || runs.HasMore {
		t.Fatalf("runs for an a-only token: %d %s", rr.Code, rr.Body)
	}
	rr = env.do("GET", "/api/v1/runs?limit=1", rda, "", nil)
	decodeJSON(t, rr, &runs)
	if len(runs.Runs) != 1 || runs.Runs[0].ID != last || !runs.HasMore {
		t.Fatalf("first page of one: %s", rr.Body)
	}

	var evs struct {
		Events     []store.Event `json:"events"`
		NextCursor string        `json:"next_cursor"`
		HasMore    bool          `json:"has_more"`
	}
	rr = env.do("GET", "/api/v1/events?limit=20", rda, "", nil)
	decodeJSON(t, rr, &evs)
	if len(evs.Events) != 4 || evs.HasMore {
		t.Fatalf("events for an a-only token: %s", rr.Body)
	}
	for _, ev := range evs.Events {
		if ev.Workflow != "a" {
			t.Fatalf("event of %q shown to an a-only token", ev.Workflow)
		}
	}
	if evs.Events[3].RunID != last || evs.NextCursor != fmt.Sprint(evs.Events[3].Seq) {
		t.Fatalf("last event or cursor wrong: %s", rr.Body)
	}
	// Past the first run's events, the next page still finds the last run's.
	rr = env.do("GET", fmt.Sprintf("/api/v1/events?after=%d&limit=20", evs.Events[1].Seq), rda, "", nil)
	decodeJSON(t, rr, &evs)
	if len(evs.Events) != 2 || evs.Events[0].RunID != last {
		t.Fatalf("events after the first run: %s", rr.Body)
	}
	// With nothing new, the cursor stays where it was.
	after := evs.NextCursor
	rr = env.do("GET", "/api/v1/events?after="+after, rda, "", nil)
	decodeJSON(t, rr, &evs)
	if len(evs.Events) != 0 || evs.NextCursor != after {
		t.Fatalf("empty page: cursor %q, want %q", evs.NextCursor, after)
	}
}

// TestHiddenWorkflowsAreNotFound checks that a run or a workflow outside a
// token's list is answered exactly as one that does not exist.
func TestHiddenWorkflowsAreNotFound(t *testing.T) {
	env := newTestEnv(t)
	other := env.addRun(t, "beta")
	const missing = 999999
	// The answer names only what the caller named.
	same := func(what string, hidden, absent *httptest.ResponseRecorder, hiddenID, absentID string) {
		t.Helper()
		h := strings.ReplaceAll(hidden.Body.String(), hiddenID, "ID")
		a := strings.ReplaceAll(absent.Body.String(), absentID, "ID")
		if hidden.Code != http.StatusNotFound || absent.Code != http.StatusNotFound || h != a || strings.Contains(h, "beta") {
			t.Errorf("%s: hidden %d %s, absent %d %s", what, hidden.Code, hidden.Body, absent.Code, absent.Body)
		}
	}
	id, miss := fmt.Sprint(other), fmt.Sprint(missing)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/v1/runs/%s", ""},
		{"POST", "/api/v1/runs/%s/rerun", "{}"},
		{"POST", "/api/v1/runs/%s/cancel", ""},
	} {
		same(c.method+" "+c.path,
			env.do(c.method, fmt.Sprintf(c.path, id), env.runToken, c.body, nil),
			env.do(c.method, fmt.Sprintf(c.path, miss), env.runToken, c.body, nil), id, miss)
	}
	if err := os.WriteFile(filepath.Join(env.dir, "workflows", "beta.yaml"), []byte("name: Beta\non:\n  webhook:\n    path: /hooks/beta\nsteps:\n  - name: say\n    command:\n      argv: [echo, hi]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.svc.Scan()
	if rr := env.do("GET", "/api/v1/workflows/beta", env.readToken, "", nil); rr.Code != http.StatusOK {
		t.Fatalf("unrestricted read of beta: %d %s", rr.Code, rr.Body)
	}
	editor := env.addToken(t, "editor", []tokens.Scope{tokens.ScopeEdit}, "echo")
	for _, path := range []string{"/api/v1/workflows", "/api/v1/skill.md"} {
		rr := env.do("GET", path, editor, "", nil)
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Echo flow") || strings.Contains(rr.Body.String(), "beta") {
			t.Errorf("%s for echo only: status %d, expected Echo flow and no beta", path, rr.Code)
		}
	}
	if rr := env.do("GET", "/api/v1/runs?workflow=beta", editor, "", nil); rr.Code != http.StatusForbidden {
		t.Errorf("runs filtered by beta: %d %s", rr.Code, rr.Body)
	}
	if rr := env.do("POST", "/api/v1/workflows", editor, `{"slug":"beta","text":"name: Other"}`, nil); rr.Code != http.StatusForbidden {
		t.Errorf("create beta: %d %s", rr.Code, rr.Body)
	}
	same("validate by body",
		env.do("POST", "/api/v1/workflows/validate", editor, `{"slug":"beta"}`, nil),
		env.do("POST", "/api/v1/workflows/validate", editor, `{"slug":"gamma"}`, nil), "beta", "gamma")
	// Exercise every slug route with sufficient scope, including new ones.
	for _, route := range env.handler.routes() {
		method, path, _ := strings.Cut(route.pattern, " ")
		if !strings.Contains(path, "/workflows/{slug}") {
			continue
		}
		token := env.runToken
		if route.scope == tokens.ScopeEdit {
			token = editor
		}
		request := func(slug string) *httptest.ResponseRecorder {
			return env.do(method, strings.Replace(path, "{slug}", slug, 1), token, "{}", nil)
		}
		same(route.pattern, request("beta"), request("gamma"), "beta", "gamma")
	}
}

// openStream opens GET /api/v1/events as a stream and returns its lines.
func openStream(t *testing.T, base, token string) (lines chan string, closeIt func()) {
	t.Helper()
	req, _ := http.NewRequest("GET", base+"/api/v1/events", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("stream: %d", resp.StatusCode)
	}
	lines = make(chan string, 100)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	return lines, func() { resp.Body.Close() }
}

// readUntilEnd reads the stream's lines until it ends or limit passes.
func readUntilEnd(t *testing.T, lines chan string, limit time.Duration) (string, bool) {
	t.Helper()
	var got strings.Builder
	timeout := time.After(limit)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				return got.String(), true
			}
			got.WriteString(l + "\n")
		case <-timeout:
			return got.String(), false
		}
	}
}

// TestStreamEndsWhenTokenRevoked checks that an open event stream ends once
// its token is revoked, and gets no event after.
func TestStreamEndsWhenTokenRevoked(t *testing.T) {
	env := newTestEnv(t)
	ts := httptest.NewServer(env.handler)
	defer ts.Close()
	rd2 := env.addToken(t, "rd2", []tokens.Scope{tokens.ScopeRead})
	lines, closeIt := openStream(t, ts.URL, rd2)
	defer closeIt()
	if _, err := env.tokLive.Update(func(s *tokens.Set) error { _, err := s.Revoke("rd2"); return err }); err != nil {
		t.Fatal(err)
	}
	id := env.addRun(t, "after-revoke")
	got, ended := readUntilEnd(t, lines, 5*time.Second)
	if !ended {
		t.Fatalf("the stream of a revoked token stayed open: %q", got)
	}
	if strings.Contains(got, "after-revoke") || strings.Contains(got, fmt.Sprintf(`"run_id":%d`, id)) {
		t.Fatalf("a revoked token's stream got an event: %q", got)
	}
}

// TestStopEndsStreamsAndWaits checks that Stop ends an open stream at once,
// with a last comment, and answers a waiting run call with its run id.
func TestStopEndsStreamsAndWaits(t *testing.T) {
	env := newTestEnv(t)
	writeSlow(t, env)
	ts := httptest.NewServer(env.handler)
	defer ts.Close()
	lines, closeIt := openStream(t, ts.URL, env.readToken)
	defer closeIt()

	type answer struct {
		code int
		body map[string]any
	}
	waited := make(chan answer, 1)
	go func() {
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/workflows/slow/run", strings.NewReader(`{"wait":true,"wait_timeout_ms":60000}`))
		req.Header.Set("Authorization", "Bearer "+env.adminToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			waited <- answer{}
			return
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		waited <- answer{resp.StatusCode, m}
	}()
	waitRunning(t, env, "slow")
	start := time.Now()
	env.handler.Stop()
	got, ended := readUntilEnd(t, lines, 2*time.Second)
	if !ended || !strings.Contains(got, ": server stopping") {
		t.Fatalf("stream after Stop: ended=%v %q", ended, got)
	}
	select {
	case a := <-waited:
		if a.code != http.StatusAccepted || a.body["run_id"] == nil || a.body["completed"] != false {
			t.Fatalf("wait after Stop: %d %v", a.code, a.body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the waiting run call was not answered after Stop")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Stop took %v to end the stream and the wait", d)
	}
}

// writeSlow adds a workflow whose run takes a few seconds.
func writeSlow(t *testing.T, env *testEnv) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(env.dir, "workflows", "slow.yaml"), []byte("name: Slow\noverlap: allow\non:\n  webhook:\n    path: /hooks/slow\nsteps:\n  - name: nap\n    command:\n      shell: sleep 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.svc.Scan()
}

// waitRunning waits until workflow has a running run.
func waitRunning(t *testing.T, env *testEnv, workflow string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runs, _ := env.db.List(store.Filter{Workflow: workflow, Status: "running"})
		if len(runs) > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no run of %s started", workflow)
}

// TestIdempotencyKeyDuringWait checks that two requests with one key, the
// second sent while the first waits on its run, start one run.
func TestIdempotencyKeyDuringWait(t *testing.T) {
	env := newTestEnv(t)
	writeSlow(t, env)
	call := func(path string) (int, map[string]any) {
		rr := env.do("POST", path, env.adminToken, `{"wait":true,"wait_timeout_ms":10000}`, map[string]string{"Idempotency-Key": "pay-7"})
		var m map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &m)
		return rr.Code, m
	}
	var wg sync.WaitGroup
	results := make([]map[string]any, 2)
	codes := make([]int, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i == 1 {
				waitRunning(t, env, "slow")
			}
			codes[i], results[i] = call("/api/v1/workflows/slow/run")
		}()
	}
	wg.Wait()
	runs, _ := env.db.List(store.Filter{Workflow: "slow"})
	if len(runs) != 1 {
		t.Fatalf("%d runs for one key, want 1", len(runs))
	}
	for i := range 2 {
		if codes[i] != 200 || results[i]["run_id"] != float64(runs[0].ID) || results[i]["completed"] != true {
			t.Errorf("call %d: %d %v", i+1, codes[i], results[i])
		}
	}
	// The same key with another request is refused, as before.
	rr := env.do("POST", "/api/v1/workflows/slow/run", env.adminToken, `{"payload":{"x":1}}`, map[string]string{"Idempotency-Key": "pay-7"})
	if rr.Code != http.StatusConflict {
		t.Errorf("same key, other payload: %d %s", rr.Code, rr.Body)
	}

	// Rerun: the same.
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i == 1 {
				waitRunning(t, env, "slow")
			}
			codes[i], results[i] = call(fmt.Sprintf("/api/v1/runs/%d/rerun", runs[0].ID))
		}()
	}
	wg.Wait()
	reruns, _ := env.db.List(store.Filter{Workflow: "slow", After: runs[0].ID})
	if len(reruns) != 1 {
		t.Fatalf("%d reruns for one key, want 1", len(reruns))
	}
	for i := range 2 {
		if results[i]["run_id"] != float64(reruns[0].ID) {
			t.Errorf("rerun call %d: %d %v", i+1, codes[i], results[i])
		}
	}
}

// TestWriteRefusesTakenWebhookPath checks that the API does not write a
// workflow whose webhook path another workflow listens on.
func TestWriteRefusesTakenWebhookPath(t *testing.T) {
	env := newTestEnv(t)
	env.files.SetWebhookConflict(env.svc.WebhookConflict)
	text := "name: Copy\non:\n  webhook:\n    path: /hooks/echo\nsteps:\n  - name: say\n    command:\n      argv: [echo, hi]\n"
	body, _ := json.Marshal(map[string]string{"slug": "zzz", "text": text})
	rr := env.do("POST", "/api/v1/workflows", env.adminToken, string(body), nil)
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "zzz.yaml: on.webhook.path: /hooks/echo is already used by echo.yaml") {
		t.Fatalf("create with a taken path: %d %s", rr.Code, rr.Body)
	}
	body, _ = json.Marshal(map[string]string{"text": text})
	rr = env.do("PUT", "/api/v1/workflows/zzz", env.adminToken, string(body), nil)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("put with a taken path: %d %s", rr.Code, rr.Body)
	}
	if _, err := os.Stat(filepath.Join(env.dir, "workflows", "zzz.yaml")); !os.IsNotExist(err) {
		t.Fatalf("zzz.yaml was written: %v", err)
	}
	// Saving echo itself with its own path is fine.
	f, _ := env.files.Read("echo")
	body, _ = json.Marshal(map[string]string{"text": f.Text})
	if rr := env.do("PUT", "/api/v1/workflows/echo", env.adminToken, string(body), nil); rr.Code != 200 {
		t.Fatalf("put echo unchanged: %d %s", rr.Code, rr.Body)
	}
}

// TestIfMatchStar checks that If-Match: * matches any existing workflow and
// refuses one that does not exist.
func TestIfMatchStar(t *testing.T) {
	env := newTestEnv(t)
	f, _ := env.files.Read("echo")
	body, _ := json.Marshal(map[string]string{"text": strings.Replace(f.Text, "Echo flow", "Echo two", 1)})
	if rr := env.do("PUT", "/api/v1/workflows/echo", env.adminToken, string(body), map[string]string{"If-Match": "*"}); rr.Code != 200 {
		t.Fatalf("If-Match * on an existing workflow: %d %s", rr.Code, rr.Body)
	}
	if rr := env.do("PUT", "/api/v1/workflows/fresh", env.adminToken, string(body), map[string]string{"If-Match": "*"}); rr.Code != http.StatusPreconditionFailed {
		t.Fatalf("If-Match * on a missing workflow: %d %s", rr.Code, rr.Body)
	}
	if _, err := os.Stat(filepath.Join(env.dir, "workflows", "fresh.yaml")); !os.IsNotExist(err) {
		t.Fatal("fresh.yaml was written")
	}
}

// TestStaleIdempotencyKey checks that a key whose request died before
// firing its run does not hold up a retry: it starts one run at once.
func TestStaleIdempotencyKey(t *testing.T) {
	env := newTestEnv(t)
	runner, ok := env.handler.opts.Auth.Authenticate(env.runToken, time.Now())
	if !ok {
		t.Fatal("run token does not authenticate")
	}
	scope := IdempotencyScope("run:echo", runner)
	idemFP := store.Fingerprint(scope, map[string]any{"payload": map[string]any{}})
	long := func() time.Time { return time.Now().Add(-time.Minute) }
	if c, _, err := env.db.ClaimIdempotency(context.Background(), scope, "k-crash", idemFP, long); err != nil || c == nil {
		t.Fatalf("claim: %v %v", c, err)
	}
	start := time.Now()
	rr := env.do("POST", "/api/v1/workflows/echo/run", env.runToken, `{}`, map[string]string{"Idempotency-Key": "k-crash"})
	if rr.Code != http.StatusAccepted || time.Since(start) > 2*time.Second {
		t.Fatalf("retry after a stale reservation: %d after %v: %s", rr.Code, time.Since(start), rr.Body)
	}
	if runs, _ := env.db.List(store.Filter{Workflow: "echo"}); len(runs) != 1 {
		t.Fatalf("%d runs, want 1", len(runs))
	}
}

// TestEventsFullPage checks has_more on a page of the largest size.
func TestEventsFullPage(t *testing.T) {
	env := newTestEnv(t)
	for i := range store.MaxEventsPage + 2 {
		if _, err := env.db.AppendEvent("run.started", "echo", int64(i+1), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	var evs struct {
		Events  []store.Event `json:"events"`
		HasMore bool          `json:"has_more"`
	}
	rr := env.do("GET", fmt.Sprintf("/api/v1/events?limit=%d", store.MaxEventsPage), env.readToken, "", nil)
	decodeJSON(t, rr, &evs)
	if len(evs.Events) != store.MaxEventsPage || !evs.HasMore {
		t.Fatalf("limit=%d: %d events, has_more %v", store.MaxEventsPage, len(evs.Events), evs.HasMore)
	}
}
