package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/lockout"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
)

const greetYAML = `name: Greet
on:
  webhook:
    path: /hooks/greet
steps:
  - name: say
    command:
      argv: [echo, "hi ${trigger.body.name}"]
`

const greetYAMLv2 = `name: Greet v2
on:
  webhook:
    path: /hooks/greet
steps:
  - name: say
    command:
      argv: [echo, "hello v2 ${trigger.body.name}"]
`

const brokenYAML = `name: Broken
on: {}
steps: []
`

func testFolderBackend(opts FolderOptions) *FolderBackend {
	if opts.LoadSecrets == nil {
		opts.LoadSecrets = func() (secrets.Store, error) { return secrets.FromEnv(nil), nil }
	}
	opts.StepContext = func(ctx context.Context, sec secrets.Store) (context.Context, func(), error) {
		cfg, err := config.Load(opts.DataDir)
		if err != nil {
			return nil, nil, err
		}
		ctx, err = notify.With(ctx, cfg, sec)
		if err != nil {
			return nil, nil, err
		}
		m := mcp.NewManager(cfg.MCPServers, sec)
		return mcp.WithManager(ctx, m), func() { m.Close() }, nil
	}
	return NewFolderBackend(opts)
}

func connectInMemory(t *testing.T, b Backend) *sdk.ClientSession {
	t.Helper()
	srv := NewServer(b, "test")
	t1, t2 := sdk.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ss, err := srv.Connect(ctx, t1, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { ss.Close() })
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "1"}, nil)
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func callTool(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s) protocol error: %v", name, err)
	}
	return res
}

func decodeResult(t *testing.T, res *sdk.CallToolResult, dst any) {
	t.Helper()
	if res.IsError {
		t.Fatalf("expected success, got tool error: %s", toolText(res))
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
}

func toolText(res *sdk.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestAllToolsInProcess(t *testing.T) {
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := testFolderBackend(FolderOptions{
		DataDir: data,
		LoadSecrets: func() (secrets.Store, error) {
			return secrets.Map{}, nil
		},
	})
	cs := connectInMemory(t, b)

	// Verify all 19 expected tools are advertised.
	wantTools := map[string]bool{
		"list_workflows": true, "read_workflow": true, "validate_workflow": true,
		"write_workflow": true, "delete_workflow": true, "run_workflow": true,
		"list_runs": true, "read_run": true, "rerun": true,
		"pause_workflow": true, "resume_workflow": true, "cancel_run": true,
		"test_trigger": true, "list_secrets": true, "list_mcp_servers": true,
		"list_mcp_tools": true, "list_agents": true, "get_health": true,
		"dry_run_workflow": true,
	}
	gotTools := map[string]bool{}
	for tool, err := range cs.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		gotTools[tool.Name] = true
	}
	if len(gotTools) != len(wantTools) {
		t.Fatalf("got tools %v, want %v", gotTools, wantTools)
	}
	for name := range wantTools {
		if !gotTools[name] {
			t.Errorf("missing tool %q", name)
		}
	}

	// 1. list_workflows: initially empty.
	var lw listWorkflowsOutput
	decodeResult(t, callTool(t, cs, "list_workflows", nil), &lw)
	if len(lw.Workflows) != 0 {
		t.Fatalf("initial list_workflows = %+v", lw.Workflows)
	}

	// 2. validate_workflow: valid and invalid.
	var val validateWorkflowOutput
	decodeResult(t, callTool(t, cs, "validate_workflow", map[string]any{"slug": "greet", "text": greetYAML}), &val)
	if !val.OK || len(val.Errors) != 0 {
		t.Fatalf("validate valid = %+v", val)
	}
	decodeResult(t, callTool(t, cs, "validate_workflow", map[string]any{"slug": "bad", "text": brokenYAML}), &val)
	if val.OK || len(val.Errors) == 0 || len(val.Messages) == 0 {
		t.Fatalf("validate invalid = %+v", val)
	}

	// 3. write_workflow: invalid refused as tool error; valid succeeds.
	errRes := callTool(t, cs, "write_workflow", map[string]any{"slug": "greet", "text": brokenYAML})
	if !errRes.IsError {
		t.Fatalf("write_workflow invalid should return tool error")
	}
	var written writeWorkflowOutput
	decodeResult(t, callTool(t, cs, "write_workflow", map[string]any{"slug": "greet", "text": greetYAML}), &written)
	if written.Slug != "greet" || written.Hash == "" {
		t.Fatalf("write_workflow = %+v", written)
	}
	// Stale expected_hash refused as a single non-repeating tool error hinting read_workflow.
	if res := callTool(t, cs, "write_workflow", map[string]any{"slug": "greet", "text": greetYAMLv2, "expected_hash": "deadbeef"}); !res.IsError {
		t.Errorf("write_workflow stale hash should return tool error")
	} else {
		msg := toolText(res)
		if strings.Count(msg, "changed on disk") != 1 || !strings.Contains(msg, "read_workflow") {
			t.Errorf("stale hash error = %q", msg)
		}
	}

	// 4. read_workflow: happy and unknown slug error.
	var read readWorkflowOutput
	decodeResult(t, callTool(t, cs, "read_workflow", map[string]any{"slug": "greet"}), &read)
	if read.Text != greetYAML || read.Hash != written.Hash {
		t.Fatalf("read_workflow = %+v", read)
	}
	if res := callTool(t, cs, "read_workflow", map[string]any{"slug": "nope"}); !res.IsError || !strings.Contains(toolText(res), `no workflow "nope"`) {
		t.Errorf("read_workflow unknown = isError:%v text:%q", res.IsError, toolText(res))
	}

	// list_workflows now sees greet.
	decodeResult(t, callTool(t, cs, "list_workflows", nil), &lw)
	if len(lw.Workflows) != 1 || lw.Workflows[0].Slug != "greet" || !lw.Workflows[0].Valid {
		t.Fatalf("list_workflows = %+v", lw.Workflows)
	}

	// 5. run_workflow: happy and unknown slug error.
	var runRes RunResult
	decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{
		"slug":    "greet",
		"payload": map[string]any{"body": map[string]any{"name": "Ada"}},
	}), &runRes)
	if runRes.RunID <= 0 || runRes.Status != "ok" || runRes.Workflow != "greet" {
		t.Fatalf("run_workflow = %+v", runRes)
	}
	if res := callTool(t, cs, "run_workflow", map[string]any{"slug": "nope"}); !res.IsError {
		t.Errorf("run_workflow unknown should return tool error")
	}

	// 6. list_runs: happy, filter, and bad status error.
	var runsOut listRunsOutput
	decodeResult(t, callTool(t, cs, "list_runs", map[string]any{"workflow": "greet", "status": "ok", "limit": 5}), &runsOut)
	if len(runsOut.Runs) != 1 || runsOut.Runs[0].ID != runRes.RunID || runsOut.Runs[0].Trigger != "mcp" {
		t.Fatalf("list_runs = %+v", runsOut.Runs)
	}
	if res := callTool(t, cs, "list_runs", map[string]any{"status": "bogus"}); !res.IsError {
		t.Errorf("list_runs bogus status should return tool error")
	}

	// 7. read_run: happy and unknown run error.
	var detail RunDetail
	decodeResult(t, callTool(t, cs, "read_run", map[string]any{"id": runRes.RunID}), &detail)
	if detail.ID != runRes.RunID || len(detail.Steps) != 1 || !strings.Contains(fmt.Sprint(detail.Steps[0].Output), "hi Ada") {
		t.Fatalf("read_run = %+v", detail)
	}
	if res := callTool(t, cs, "read_run", map[string]any{"id": 9999}); !res.IsError || !strings.Contains(toolText(res), "no run 9999") {
		t.Errorf("read_run unknown = isError:%v text:%q", res.IsError, toolText(res))
	}

	// 8. rerun: happy and unknown run error.
	var rerunRes RunResult
	decodeResult(t, callTool(t, cs, "rerun", map[string]any{"id": runRes.RunID}), &rerunRes)
	if rerunRes.RunID <= runRes.RunID || rerunRes.Status != "ok" || rerunRes.RerunOf == nil || *rerunRes.RerunOf != runRes.RunID {
		t.Fatalf("rerun = %+v", rerunRes)
	}
	if res := callTool(t, cs, "rerun", map[string]any{"id": 9999}); !res.IsError {
		t.Errorf("rerun unknown should return tool error")
	}

	// 9. delete_workflow: happy and unknown slug error.
	var del deleteWorkflowOutput
	decodeResult(t, callTool(t, cs, "delete_workflow", map[string]any{"slug": "greet"}), &del)
	if !del.Deleted || del.Slug != "greet" {
		t.Fatalf("delete_workflow = %+v", del)
	}
	if res := callTool(t, cs, "delete_workflow", map[string]any{"slug": "greet"}); !res.IsError {
		t.Errorf("second delete_workflow should return tool error")
	}
}

func TestReadRunRedactsSecret(t *testing.T) {
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	const secretVal = "late-secret-value-9942"
	wf := `name: Plaintext then secret
on:
  webhook:
    path: /hooks/leak
steps:
  - name: leak
    command:
      argv: [echo, "value ` + secretVal + `"]
`
	var secMu sync.RWMutex
	curSecrets := secrets.Map{}
	b := testFolderBackend(FolderOptions{
		DataDir: data,
		LoadSecrets: func() (secrets.Store, error) {
			secMu.RLock()
			defer secMu.RUnlock()
			cp := secrets.Map{}
			for k, v := range curSecrets {
				cp[k] = v
			}
			return cp, nil
		},
	})
	cs := connectInMemory(t, b)
	var written writeWorkflowOutput
	decodeResult(t, callTool(t, cs, "write_workflow", map[string]any{"slug": "leak", "text": wf}), &written)

	// Run while the value is NOT yet a secret, so SQLite history stores it verbatim.
	var runRes RunResult
	decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{"slug": "leak"}), &runRes)

	// Now register the value as a secret; read_run must re-redact it.
	secMu.Lock()
	curSecrets["planted"] = secretVal
	secMu.Unlock()

	res := callTool(t, cs, "read_run", map[string]any{"id": runRes.RunID})
	raw := toolText(res)
	if strings.Contains(raw, secretVal) {
		t.Fatalf("secret leaked into read_run: %s", raw)
	}
	if !strings.Contains(raw, "•••• ${secrets.planted}") {
		t.Errorf("redacted placeholder missing in read_run: %s", raw)
	}
}

func TestWriteAndValidateRefuseRedactionMark(t *testing.T) {
	data := t.TempDir()
	wfDir := filepath.Join(data, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const litSecret = "literal-token-776655"
	orig := "name: Literal\non:\n  webhook:\n    path: /hooks/lit\nsteps:\n  - name: say\n    command:\n      argv: [echo, \"" + litSecret + "\"]\n"
	path := filepath.Join(wfDir, "lit.yaml")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	b := testFolderBackend(FolderOptions{
		DataDir: data,
		LoadSecrets: func() (secrets.Store, error) {
			return secrets.Map{"tok": litSecret}, nil
		},
	})
	cs := connectInMemory(t, b)

	// read_workflow hides the literal secret.
	var read readWorkflowOutput
	decodeResult(t, callTool(t, cs, "read_workflow", map[string]any{"slug": "lit"}), &read)
	if strings.Contains(read.Text, litSecret) || !strings.Contains(read.Text, "•••• ${secrets.tok}") {
		t.Fatalf("read_workflow text = %q", read.Text)
	}

	// validate_workflow refuses the redacted text.
	var val validateWorkflowOutput
	decodeResult(t, callTool(t, cs, "validate_workflow", map[string]any{"slug": "lit", "text": read.Text}), &val)
	if val.OK || len(val.Messages) == 0 || !strings.Contains(val.Messages[0], "${secrets.<name>}") {
		t.Fatalf("validate_workflow redacted = %+v", val)
	}

	// write_workflow with the redacted text and matching hash refuses and leaves disk untouched.
	errRes := callTool(t, cs, "write_workflow", map[string]any{
		"slug":          "lit",
		"text":          read.Text,
		"expected_hash": read.Hash,
	})
	if !errRes.IsError || !strings.Contains(toolText(errRes), "${secrets.<name>}") {
		t.Fatalf("write_workflow redacted: isError=%v text=%q", errRes.IsError, toolText(errRes))
	}
	disk, _ := os.ReadFile(path)
	if string(disk) != orig {
		t.Fatalf("disk file was modified:\ngot:  %q\nwant: %q", disk, orig)
	}
}

func TestLegacyWorkflowSlugs(t *testing.T) {
	for _, mode := range []string{"folder", "served"} {
		t.Run(mode, func(t *testing.T) {
			data := t.TempDir()
			wfDir := filepath.Join(data, "workflows")
			os.MkdirAll(wfDir, 0o755)
			// Each file has its own webhook path, as a writer requires.
			own := func(text, slug string) string {
				return strings.Replace(text, "/hooks/greet", "/hooks/"+strings.ReplaceAll(slug, " ", "-"), 1)
			}
			for _, slug := range []string{"My Flow", "v1.2"} {
				if err := os.WriteFile(filepath.Join(wfDir, slug+".yaml"), []byte(own(greetYAML, slug)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var b Backend
			if mode == "folder" {
				b = testFolderBackend(FolderOptions{DataDir: data})
			} else {
				db, err := store.Open(data)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				svc := triggers.New(triggers.Options{Dir: wfDir, DB: db, Secrets: secrets.Map{}, ScanEvery: time.Hour})
				svc.Start()
				t.Cleanup(func() { svc.Stop(5 * time.Second) })
				b = NewServedBackend(db, svc, nil, nil)
			}
			cs := connectInMemory(t, b)

			var lw listWorkflowsOutput
			decodeResult(t, callTool(t, cs, "list_workflows", nil), &lw)
			if len(lw.Workflows) != 2 {
				t.Fatalf("list_workflows = %+v, want 2", lw.Workflows)
			}

			for _, slug := range []string{"My Flow", "v1.2"} {
				var r readWorkflowOutput
				decodeResult(t, callTool(t, cs, "read_workflow", map[string]any{"slug": slug}), &r)
				if r.Text != own(greetYAML, slug) {
					t.Fatalf("read %q = %q", slug, r.Text)
				}
				var w writeWorkflowOutput
				decodeResult(t, callTool(t, cs, "write_workflow", map[string]any{"slug": slug, "text": own(greetYAMLv2, slug), "expected_hash": r.Hash}), &w)
				var runRes RunResult
				decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{"slug": slug, "payload": map[string]any{"body": map[string]any{"name": "Ada"}}}), &runRes)
				if mode == "served" {
					waitRunOK(t, cs, runRes.RunID, "hello v2 Ada")
				} else if runRes.Status != "ok" {
					t.Fatalf("run %q = %+v", slug, runRes)
				}
				var del deleteWorkflowOutput
				decodeResult(t, callTool(t, cs, "delete_workflow", map[string]any{"slug": slug}), &del)
				// Creating a NEW file with a legacy name must still be refused.
				if res := callTool(t, cs, "write_workflow", map[string]any{"slug": slug, "text": greetYAML}); !res.IsError {
					t.Errorf("creating new %q should be refused", slug)
				}
			}
		})
	}
}

func TestConcurrentToolCallsRace(t *testing.T) {
	data := t.TempDir()
	wfDir := filepath.Join(data, "workflows")
	os.MkdirAll(wfDir, 0o755)
	os.WriteFile(filepath.Join(wfDir, "greet.yaml"), []byte(greetYAML), 0o644)

	db, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db, Secrets: secrets.Map{}, ScanEvery: time.Hour})
	svc.Start()
	defer svc.Stop(5 * time.Second)

	const token = "concurrent-token-1234"
	ts := httptest.NewServer(NewHTTPHandler(NewServedBackend(db, svc, nil, nil), HTTPOptions{Auth: &tokens.Authenticator{LegacyToken: func() string { return token }}}))
	defer ts.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("POST", ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_workflow","arguments":{"slug":"greet"}}}`))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs <- err
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				errs <- fmt.Errorf("status %d", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestServedBackendReloadsImmediately(t *testing.T) {
	data := t.TempDir()
	wfDir := filepath.Join(data, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := triggers.New(triggers.Options{
		Dir:       wfDir,
		DB:        db,
		Secrets:   secrets.Map{},
		ScanEvery: time.Hour, // prove reload happens synchronously, not via background poll
	})
	svc.Start()
	defer svc.Stop(5 * time.Second)

	b := NewServedBackend(db, svc, nil, nil)
	cs := connectInMemory(t, b)

	// Write v1 and run immediately.
	var w1 writeWorkflowOutput
	decodeResult(t, callTool(t, cs, "write_workflow", map[string]any{"slug": "greet", "text": greetYAML}), &w1)
	var r1 RunResult
	decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{
		"slug":    "greet",
		"payload": map[string]any{"body": map[string]any{"name": "Ada"}},
	}), &r1)
	waitRunOK(t, cs, r1.RunID, "hi Ada")

	// Overwrite with v2 and run immediately: must use v2 text.
	var w2 writeWorkflowOutput
	decodeResult(t, callTool(t, cs, "write_workflow", map[string]any{"slug": "greet", "text": greetYAMLv2, "expected_hash": w1.Hash}), &w2)
	var r2 RunResult
	decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{
		"slug":    "greet",
		"payload": map[string]any{"body": map[string]any{"name": "Ada"}},
	}), &r2)
	waitRunOK(t, cs, r2.RunID, "hello v2 Ada")

	// Delete and confirm run_workflow immediately reports not found.
	var del deleteWorkflowOutput
	decodeResult(t, callTool(t, cs, "delete_workflow", map[string]any{"slug": "greet"}), &del)
	if res := callTool(t, cs, "run_workflow", map[string]any{"slug": "greet"}); !res.IsError {
		t.Errorf("run_workflow after delete should fail")
	}
}

func waitRunOK(t *testing.T, cs *sdk.ClientSession, id int64, wantSubstr string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var d RunDetail
		decodeResult(t, callTool(t, cs, "read_run", map[string]any{"id": id}), &d)
		if d.Status == "ok" {
			if d.Trigger != "mcp" {
				t.Errorf("run %d trigger = %q, want mcp", id, d.Trigger)
			}
			if !strings.Contains(fmt.Sprint(d.Steps), wantSubstr) {
				t.Errorf("run %d steps %+v lack %q", id, d.Steps, wantSubstr)
			}
			return
		}
		if d.Status == "failed" {
			t.Fatalf("run %d failed: %s", id, d.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for run %d", id)
}

type manualClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *manualClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestHTTPHandlerAuthLockoutAndLimits(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	b := testFolderBackend(FolderOptions{DataDir: data})

	// No token -> 404.
	noTok := httptest.NewServer(NewHTTPHandler(b, HTTPOptions{}))
	defer noTok.Close()
	resp, err := http.Post(noTok.URL, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("empty token: got %d, want 404", resp.StatusCode)
	}

	// With token.
	const token = "mcp-secret-token-1234"
	clk := &manualClock{t: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
	ts := httptest.NewServer(NewHTTPHandler(b, HTTPOptions{
		Auth:    &tokens.Authenticator{LegacyToken: func() string { return token }},
		Now:     clk.Now,
		MaxBody: 512,
		Version: "test",
	}))
	defer ts.Close()

	// GET is refused with 405.
	resp, err = http.Get(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /mcp: got %d, want 405", resp.StatusCode)
	}

	// Wrong token: 401 + WWW-Authenticate: Bearer, then lockout after FreeTries.
	post := func(auth string, body []byte) *http.Response {
		req, _ := http.NewRequest("POST", ts.URL, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// Missing Authorization header must return 401 and never count toward lockout.
	for i := 0; i < lockout.FreeTries+3; i++ {
		r := post("", []byte(`{}`))
		r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized || r.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("missing auth %d: %d %q", i+1, r.StatusCode, r.Header.Get("WWW-Authenticate"))
		}
	}
	for i := 0; i < lockout.FreeTries; i++ {
		r := post("Bearer wrong", []byte(`{}`))
		r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized || r.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("wrong token %d: %d %q", i+1, r.StatusCode, r.Header.Get("WWW-Authenticate"))
		}
	}
	// 6th wrong token triggers wait.
	r := post("Bearer wrong", []byte(`{}`))
	r.Body.Close()
	// Next try (even with right token) gets 429 + Retry-After.
	r = post("Bearer "+token, []byte(`{}`))
	r.Body.Close()
	if r.StatusCode != http.StatusTooManyRequests || r.Header.Get("Retry-After") != "1" {
		t.Fatalf("during lockout: %d Retry-After=%q", r.StatusCode, r.Header.Get("Retry-After"))
	}

	// After wait expires, oversized body is refused with 413.
	clk.Add(2 * time.Second)
	big := bytes.Repeat([]byte("a"), 1024)
	r = post("Bearer "+token, big)
	r.Body.Close()
	if r.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: got %d, want 413", r.StatusCode)
	}

	// Right token through real SDK StreamableClientTransport works!
	client := sdk.NewClient(&sdk.Implementation{Name: "http-test", Version: "1"}, nil)
	transport := &sdk.StreamableClientTransport{
		Endpoint:             ts.URL,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: token}},
		DisableStandaloneSSE: true,
	}
	cs, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("HTTP client connect: %v", err)
	}
	defer cs.Close()
	var lw listWorkflowsOutput
	decodeResult(t, callTool(t, cs, "list_workflows", nil), &lw)
	if len(lw.Workflows) != 0 {
		t.Errorf("list_workflows over HTTP = %+v", lw.Workflows)
	}
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestHTTPHandlerTrustProxyLockout(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	b := testFolderBackend(FolderOptions{DataDir: data})
	clk := &manualClock{t: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
	ts := httptest.NewServer(NewHTTPHandler(b, HTTPOptions{
		Auth:       &tokens.Authenticator{LegacyToken: func() string { return "proxy-mcp-token-1234" }},
		TrustProxy: true,
		Now:        clk.Now,
	}))
	defer ts.Close()

	var last *http.Response
	for i := 0; i <= lockout.FreeTries+1; i++ {
		req, _ := http.NewRequest("POST", ts.URL, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer wrong")
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d, 203.0.113.7", i))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		last = resp
	}
	if last.StatusCode != http.StatusTooManyRequests {
		t.Errorf("trust_proxy lockout: got %d, want 429", last.StatusCode)
	}
}

// noRedactor is a backend whose secrets cannot be read.
type noRedactor struct{ Backend }

func (noRedactor) Redactor() (*secrets.Redactor, error) {
	return nil, errors.New("the secrets file cannot be read")
}

// TestNoRedactorReturnsNothing checks every tool that shows stored or
// written text fails when it cannot hide the secrets in it.
func TestNoRedactorReturnsNothing(t *testing.T) {
	const literal = "planted-literal-5521"
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "workflows"), 0o755)
	src := strings.ReplaceAll(greetYAML, "Greet", "Greet "+literal)
	os.WriteFile(filepath.Join(dir, "workflows", "greet.yaml"), []byte(src), 0o644)
	fb := testFolderBackend(FolderOptions{DataDir: dir})
	res, err := fb.RunWorkflow(context.Background(), "greet", map[string]any{"body": map[string]any{"name": literal}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, secrets.FileName)
	fb.loadSecrets = func() (secrets.Store, error) { return secrets.OpenFile(path) }
	working := connectInMemory(t, fb)
	cs := connectInMemory(t, noRedactor{fb})
	check := func(name string, args map[string]any) {
		t.Helper()
		got := callTool(t, cs, name, args)
		b, _ := json.Marshal(got)
		if !got.IsError || !strings.Contains(toolText(got), "the secrets file cannot be read") {
			t.Errorf("%s answered without its redactor: %s", name, b)
		}
		if strings.Contains(string(b), literal) {
			t.Errorf("%s leaked: %s", name, b)
		}
	}
	for name, args := range map[string]map[string]any{
		"list_workflows": {},
		"read_workflow":  {"slug": "greet"},
		"list_runs":      {},
		"read_run":       {"id": res.RunID},
		"run_workflow":   {"slug": "greet", "wait": true, "payload": map[string]any{"body": map[string]any{"name": literal}}},
		"rerun":          {"id": res.RunID, "all": true, "wait": true},
	} {
		check(name, args)
	}

	args := map[string]any{
		"slug": "greet", "wait": true, "idempotency_key": "finished",
		"payload": map[string]any{"body": map[string]any{"name": literal}},
	}
	var first, replay RunResult
	decodeResult(t, callTool(t, working, "run_workflow", args), &first)
	if first.Run == nil || !strings.Contains(first.Run.WorkflowYAML, literal) {
		t.Fatal("expected a completed run with the original workflow")
	}
	check("run_workflow", args)
	if err := secrets.SetInFile(path, "later", literal); err != nil {
		t.Fatal(err)
	}
	got := callTool(t, working, "run_workflow", args)
	decodeResult(t, got, &replay)
	raw, _ := json.Marshal(got)
	if replay.RunID != first.RunID || replay.Run == nil || !strings.Contains(replay.Run.WorkflowYAML, secrets.Mask) || strings.Contains(string(raw), literal) {
		t.Error("expected the same run with the current mask")
	}
}

// TestHTTPValidTokenDoesNotClearFailures checks that a right token does not
// wipe the wrong ones sent from the same address before it: the legacy
// mcp_token, which a person chose, is then slowed too, while a right
// scoped token never is.
func TestHTTPValidTokenDoesNotClearFailures(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	b := testFolderBackend(FolderOptions{DataDir: data})
	live, err := tokens.OpenLive(filepath.Join(data, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var scoped string
	if _, err := live.Update(func(s *tokens.Set) error {
		_, scoped, err = s.Add(tokens.CreateOptions{Name: "rd", Scopes: []tokens.Scope{tokens.ScopeRead}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const legacy = "mcp-secret-token-5678"
	clk := &manualClock{t: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
	ts := httptest.NewServer(NewHTTPHandler(b, HTTPOptions{
		Auth: &tokens.Authenticator{Live: live, LegacyToken: func() string { return legacy }},
		Now:  clk.Now, Version: "test",
	}))
	defer ts.Close()
	post := func(auth string) int {
		req, _ := http.NewRequest("POST", ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", auth)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	for i := 0; i < lockout.FreeTries-1; i++ {
		if c := post("Bearer wrong"); c != http.StatusUnauthorized {
			t.Fatalf("wrong %d: %d", i+1, c)
		}
		if c := post("Bearer " + legacy); c == http.StatusUnauthorized || c == http.StatusTooManyRequests {
			t.Fatalf("legacy token after wrong %d: %d", i+1, c)
		}
		if c := post("Bearer " + scoped); c == http.StatusUnauthorized || c == http.StatusTooManyRequests {
			t.Fatalf("scoped token after wrong %d: %d", i+1, c)
		}
	}
	post("Bearer " + tokens.Prefix + "00000000_wrong") // a wrong scoped-looking token counts
	if c := post("Bearer " + legacy); c != http.StatusTooManyRequests {
		t.Errorf("legacy token after five wrong ones: %d, want 429", c)
	}
	if c := post("Bearer " + scoped); c == http.StatusUnauthorized || c == http.StatusTooManyRequests {
		t.Errorf("scoped token after five wrong ones: %d", c)
	}
}
