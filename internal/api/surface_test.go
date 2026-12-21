package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

// TestIdempotencyKeyPerToken checks that one Idempotency-Key sent by two
// tokens starts two runs: neither receives the other's answer.
func TestIdempotencyKeyPerToken(t *testing.T) {
	env := newTestEnv(t)
	var a, b struct {
		RunID int64 `json:"run_id"`
	}
	key := map[string]string{"Idempotency-Key": "shared-key"}
	rr := env.do("POST", "/api/v1/workflows/echo/run", env.runToken, `{}`, key)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("run token: %d %s", rr.Code, rr.Body)
	}
	decodeJSON(t, rr, &a)
	rr = env.do("POST", "/api/v1/workflows/echo/run", env.adminToken, `{}`, key)
	if rr.Code != http.StatusAccepted || rr.Header().Get("Idempotency-Replayed") != "" {
		t.Fatalf("admin token, same key: %d replayed=%q %s", rr.Code, rr.Header().Get("Idempotency-Replayed"), rr.Body)
	}
	decodeJSON(t, rr, &b)
	if a.RunID == b.RunID {
		t.Fatalf("two tokens with one key got one run %d", a.RunID)
	}
	// The same token with the same key still replays.
	rr = env.do("POST", "/api/v1/workflows/echo/run", env.runToken, `{}`, key)
	if rr.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf("same token, same key: not replayed: %d %s", rr.Code, rr.Body)
	}
}

// addToken adds a token to env and returns its plaintext.
func addToken(t *testing.T, env *testEnv, opts tokens.CreateOptions) string {
	t.Helper()
	var plain string
	if _, err := env.tokLive.Update(func(s *tokens.Set) error {
		var err error
		_, plain, err = s.Add(opts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return plain
}

// TestRunTriggerOutsideList checks that a token limited to some workflows
// cannot save an on.run trigger that watches other workflows, whose errors
// the run would then read.
func TestRunTriggerOutsideList(t *testing.T) {
	env := newTestEnv(t)
	ed := addToken(t, env, tokens.CreateOptions{Name: "ed", Scopes: []tokens.Scope{tokens.ScopeEdit}, Workflows: []string{"echo", "watcher"}})
	text := func(watch string) string {
		b, _ := json.Marshal(map[string]string{"slug": "watcher", "text": "name: Watcher\non:\n  run:\n    status: failed\n" + watch + "steps:\n  - name: say\n    command:\n      argv: [echo, \"${trigger.error}\"]\n"})
		return string(b)
	}
	for _, watch := range []string{"", "    workflows: [other]\n"} {
		rr := env.do("POST", "/api/v1/workflows", ed, text(watch), nil)
		if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "on.run") {
			t.Fatalf("create with %q: %d %s", watch, rr.Code, rr.Body)
		}
		rr = env.do("PUT", "/api/v1/workflows/echo", ed, text(watch), nil)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("put with %q: %d %s", watch, rr.Code, rr.Body)
		}
	}
	if _, err := os.Stat(filepath.Join(env.dir, "workflows", "watcher.yaml")); !os.IsNotExist(err) {
		t.Fatal("watcher.yaml was written")
	}
	if rr := env.do("POST", "/api/v1/workflows", ed, text("    workflows: [echo]\n"), nil); rr.Code != http.StatusCreated {
		t.Fatalf("watching a workflow on the list: %d %s", rr.Code, rr.Body)
	}
	// A token with no list may watch every workflow.
	if rr := env.do("PUT", "/api/v1/workflows/watcher", env.adminToken, text(""), nil); rr.Code != http.StatusOK {
		t.Fatalf("admin: %d %s", rr.Code, rr.Body)
	}
}

// TestOnlineNeedsRunScope checks that a read token cannot start configured
// MCP servers: listing a server's tools and validating online need run.
func TestOnlineNeedsRunScope(t *testing.T) {
	env := newTestEnv(t)
	if rr := env.do("GET", "/api/v1/mcp-servers/fs/tools", env.readToken, "", nil); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), WhyToolsNeedRun) {
		t.Fatalf("read token lists MCP tools: %d %s", rr.Code, rr.Body)
	}
	rr := env.do("POST", "/api/v1/workflows/validate", env.readToken, `{"slug":"echo","online":true}`, nil)
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), `\"run\"`) || !strings.Contains(rr.Body.String(), WhyOnlineNeedRun) {
		t.Fatalf("read token validates online: %d %s", rr.Code, rr.Body)
	}
	if rr := env.do("POST", "/api/v1/workflows/validate", env.readToken, `{"slug":"echo"}`, nil); rr.Code != http.StatusOK {
		t.Fatalf("read token validates offline: %d %s", rr.Code, rr.Body)
	}
	if rr := env.do("POST", "/api/v1/workflows/validate", env.runToken, `{"slug":"echo","online":true}`, nil); rr.Code != http.StatusOK {
		t.Fatalf("run token validates online: %d %s", rr.Code, rr.Body)
	}
}

// TestEventsTail checks that tail=N returns the newest N events in one
// request, oldest first, within the token's list, with a cursor to follow.
func TestEventsTail(t *testing.T) {
	env := newTestEnv(t)
	for i := range 40 {
		wf := "echo"
		if i%2 == 1 {
			wf = "other"
		}
		if _, err := env.db.AppendEvent("run.started", wf, int64(i+1), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	type tailPage struct {
		Events     []store.Event `json:"events"`
		NextCursor string        `json:"next_cursor"`
		HasMore    bool          `json:"has_more"`
		Tail       bool          `json:"tail"`
	}
	get := func(token, q string) tailPage {
		t.Helper()
		var page tailPage
		decodeJSON(t, env.do("GET", "/api/v1/events?"+q, token, "", nil), &page)
		return page
	}
	page := get(env.readToken, "tail=5")
	if len(page.Events) != 5 || page.Events[0].RunID != 36 || page.Events[4].RunID != 40 || page.NextCursor != fmt.Sprint(page.Events[4].Seq) || !page.HasMore || !page.Tail {
		t.Fatalf("tail=5: %+v", page)
	}
	// The allow-listed run token sees only echo's events, in the SQL.
	page = get(env.runToken, "tail=3")
	if len(page.Events) != 3 || page.Events[0].RunID != 35 || page.Events[2].RunID != 39 || !page.HasMore {
		t.Fatalf("tail=3 for echo only: %+v", page)
	}
	page = get(env.runToken, "tail=20")
	if len(page.Events) != 20 || page.Events[0].RunID != 1 || page.HasMore {
		t.Fatalf("tail=20 for echo only, all of them: %+v", page)
	}
	page = get(env.readToken, "tail=3&workflow=other")
	if len(page.Events) != 3 || page.Events[2].RunID != 40 || page.Events[0].RunID != 36 {
		t.Fatalf("tail with workflow: %+v", page)
	}
	page = get(env.readToken, "tail=500")
	if len(page.Events) != 40 || page.HasMore {
		t.Fatalf("tail beyond the log: %d events, has_more %v", len(page.Events), page.HasMore)
	}
	if page = get(env.readToken, "after=0"); page.Tail {
		t.Fatal("a page without tail says tail")
	}
	for _, q := range []string{"tail=0", "tail=x", "tail=501", "tail=5&after=3", "tail=5&stream=1"} {
		if rr := env.do("GET", "/api/v1/events?"+q, env.readToken, "", nil); rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", q, rr.Code, rr.Body)
		}
	}
}
