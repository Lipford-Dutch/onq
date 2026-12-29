package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
)

func TestListWorkflowsAllowList(t *testing.T) {
	e := newHTTPEnv(t, secrets.Map{})
	writeWF(t, e.data, "a", hook("a"))
	writeWF(t, e.data, "b", hook("b"))
	reader := e.token("reader", []string{"a"}, tokens.ScopeRead)
	got, errText := e.tool(reader, "list_workflows", map[string]any{})
	if errText != "" {
		t.Fatal(errText)
	}
	workflows, ok := got["workflows"].([]any)
	if !ok || len(workflows) != 1 {
		t.Fatalf("list_workflows for a-only token: %v", got)
	}
	if wf, ok := workflows[0].(map[string]any); !ok || wf["slug"] != "a" {
		t.Fatalf("list_workflows for a-only token: %v", got)
	}

	const uri = "onq://workflows"
	raw := e.rpc(reader, "resources/read", map[string]any{"uri": uri})
	var reply struct {
		Result sdk.ReadResourceResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(raw), &reply); err != nil || len(reply.Result.Contents) != 1 {
		t.Fatalf("read %s: %v: %s", uri, err, raw)
	}
	var list listWorkflowsOutput
	if err := json.Unmarshal([]byte(reply.Result.Contents[0].Text), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Workflows) != 1 || list.Workflows[0].Slug != "a" {
		t.Fatalf("%s for a-only token: %+v", uri, list.Workflows)
	}
}

// TestAllowListOverHTTP checks that a token limited to workflow a gets its
// runs on the first page of list_runs when b ran more recently, and that a
// run of b is not found, in the words used for a run that does not exist.
func TestAllowListOverHTTP(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	db, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	add := func(wf string) int64 {
		id, err := db.Recorder(nil, store.Meta{Trigger: "api"}).Skipped(wf, map[string]any{}, time.Now(), "test")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := add("a")
	var hidden int64
	for range 25 {
		hidden = add("b")
	}
	last := add("a")
	db.Close()

	b := testFolderBackend(FolderOptions{DataDir: data})
	live, err := tokens.OpenLive(filepath.Join(data, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var plain string
	if _, err := live.Update(func(s *tokens.Set) error {
		_, plain, err = s.Add(tokens.CreateOptions{Name: "rda", Scopes: []tokens.Scope{tokens.ScopeRun}, Workflows: []string{"a"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(NewHTTPHandler(b, HTTPOptions{Auth: &tokens.Authenticator{Live: live}}))
	defer ts.Close()
	call := func(name string, args map[string]any) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		req, _ := http.NewRequest("POST", ts.URL, strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+plain)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return string(out)
	}

	got := call("list_runs", map[string]any{"limit": 20})
	if !strings.Contains(got, fmt.Sprintf(`\"id\":%d`, first)) || !strings.Contains(got, fmt.Sprintf(`\"id\":%d`, last)) || strings.Contains(got, `\"workflow\":\"b\"`) {
		t.Fatalf("list_runs for an a-only token: %s", got)
	}

	for _, tool := range []string{"read_run", "rerun", "cancel_run"} {
		h := strings.ReplaceAll(call(tool, map[string]any{"id": hidden}), fmt.Sprint(hidden), "ID")
		a := strings.ReplaceAll(call(tool, map[string]any{"id": 999999}), "999999", "ID")
		if h != a || !strings.Contains(h, "no run ID") || strings.Contains(h, `\"b\"`) {
			t.Errorf("%s: hidden %s, absent %s", tool, h, a)
		}
	}
}

// TestRunIdempotencyKeyDuringWait checks that two MCP calls with one
// idempotency_key, the second sent while the first waits on its run, start
// one run, for run_workflow and for rerun.
func TestRunIdempotencyKeyDuringWait(t *testing.T) {
	data := t.TempDir()
	wfDir := filepath.Join(data, "workflows")
	os.MkdirAll(wfDir, 0o755)
	slow := "name: Slow\noverlap: allow\non:\n  webhook:\n    path: /hooks/slow\nsteps:\n  - name: nap\n    command:\n      shell: sleep 2\n"
	if err := os.WriteFile(filepath.Join(wfDir, "slow.yaml"), []byte(slow), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db, Secrets: secrets.Map{}})
	svc.Start()
	t.Cleanup(func() { svc.Stop(2 * time.Second) })
	b := NewServedBackend(db, svc, nil, nil)
	running := func() {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if runs, _ := db.List(store.Filter{Workflow: "slow", Status: "running"}); len(runs) > 0 {
				return
			}
		}
		t.Fatal("no run of slow started")
	}
	both := func(tool string, args map[string]any) [2]RunResult {
		var out [2]RunResult
		var wg sync.WaitGroup
		for i := range 2 {
			cs := connectInMemory(t, b)
			wg.Add(1)
			go func() {
				defer wg.Done()
				if i == 1 {
					running()
				}
				res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: args})
				if err != nil || res.IsError {
					t.Errorf("%s call %d: %v %v", tool, i+1, err, res)
					return
				}
				raw, _ := json.Marshal(res.StructuredContent)
				_ = json.Unmarshal(raw, &out[i])
			}()
		}
		wg.Wait()
		return out
	}
	got := both("run_workflow", map[string]any{"slug": "slow", "wait": true, "wait_timeout_ms": 10000, "idempotency_key": "mcp-k1"})
	runs, _ := db.List(store.Filter{Workflow: "slow"})
	if len(runs) != 1 || got[0].RunID != runs[0].ID || got[1].RunID != runs[0].ID {
		t.Fatalf("run_workflow: %d runs, answers %+v", len(runs), got)
	}
	got = both("rerun", map[string]any{"id": runs[0].ID, "wait": true, "wait_timeout_ms": 10000, "idempotency_key": "mcp-k2"})
	reruns, _ := db.List(store.Filter{Workflow: "slow", After: runs[0].ID})
	if len(reruns) != 1 || got[0].RunID != reruns[0].ID || got[1].RunID != reruns[0].ID {
		t.Fatalf("rerun: %d reruns, answers %+v", len(reruns), got)
	}
}

// TestHiddenWorkflowToolsNotFound checks that every MCP tool and resource
// naming a workflow answers for one outside the token's list exactly as
// for one that does not exist, and that a missing scope is still forbidden.
func TestHiddenWorkflowToolsNotFound(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	beta := "name: Beta\non:\n  webhook:\n    path: /hooks/beta\nsteps:\n  - name: say\n    command:\n      argv: [echo, hi]\n"
	if err := os.WriteFile(filepath.Join(data, "workflows", "beta.yaml"), []byte(beta), 0o644); err != nil {
		t.Fatal(err)
	}
	b := testFolderBackend(FolderOptions{DataDir: data})
	live, err := tokens.OpenLive(filepath.Join(data, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var plain, reader string
	if _, err := live.Update(func(s *tokens.Set) error {
		if _, plain, err = s.Add(tokens.CreateOptions{Name: "ed", Scopes: []tokens.Scope{tokens.ScopeRun, tokens.ScopeEdit}, Workflows: []string{"a"}}); err != nil {
			return err
		}
		_, reader, err = s.Add(tokens.CreateOptions{Name: "rd", Scopes: []tokens.Scope{tokens.ScopeRead}, Workflows: []string{"a"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(NewHTTPHandler(b, HTTPOptions{Auth: &tokens.Authenticator{Live: live}}))
	defer ts.Close()
	rpc := func(token, method string, params map[string]any) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		req, _ := http.NewRequest("POST", ts.URL, strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return string(out)
	}
	tool := func(token, name, slug string) string {
		args := map[string]any{"slug": slug}
		if name == "write_workflow" || name == "validate_workflow" {
			args["text"] = beta
		}
		return rpc(token, "tools/call", map[string]any{"name": name, "arguments": args})
	}
	for _, name := range []string{"read_workflow", "validate_workflow", "write_workflow", "delete_workflow", "run_workflow", "pause_workflow", "resume_workflow", "test_trigger"} {
		h := strings.ReplaceAll(tool(plain, name, "beta"), "beta", "SLUG")
		a := strings.ReplaceAll(tool(plain, name, "gamma"), "gamma", "SLUG")
		if h != a || !strings.Contains(h, "NOT_FOUND") {
			t.Errorf("%s: hidden %s, absent %s", name, h, a)
		}
	}
	h := strings.ReplaceAll(rpc(plain, "resources/read", map[string]any{"uri": "onq://workflows/beta"}), "beta", "SLUG")
	a := strings.ReplaceAll(rpc(plain, "resources/read", map[string]any{"uri": "onq://workflows/gamma"}), "gamma", "SLUG")
	if h != a || !strings.Contains(h, "NOT_FOUND") {
		t.Errorf("onq://workflows: hidden %s, absent %s", h, a)
	}
	if got := tool(reader, "write_workflow", "a"); !strings.Contains(got, "FORBIDDEN") {
		t.Errorf("write_workflow without edit: %s", got)
	}
	if _, err := os.Stat(filepath.Join(data, "workflows", "beta.yaml")); err != nil {
		t.Fatal("beta.yaml was deleted")
	}
}
