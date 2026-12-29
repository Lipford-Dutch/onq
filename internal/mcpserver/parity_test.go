package mcpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

func TestMCPParityToolsResourcesPromptsAndScopes(t *testing.T) {
	data := t.TempDir()
	wfDir := filepath.Join(data, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secretVal := "mcp-secret-val-8822"
	b := testFolderBackend(FolderOptions{
		DataDir: data,
		LoadSecrets: func() (secrets.Store, error) {
			return secrets.Map{"db_pass": secretVal}, nil
		},
	})
	cs := connectInMemory(t, b)

	// Write a workflow
	callTool(t, cs, "write_workflow", map[string]any{"slug": "greet", "text": greetYAML})

	// pause_workflow & resume_workflow
	var tog toggleWorkflowOutput
	decodeResult(t, callTool(t, cs, "pause_workflow", map[string]any{"slug": "greet"}), &tog)
	if tog.Enabled {
		t.Fatalf("pause_workflow returned enabled=true")
	}
	decodeResult(t, callTool(t, cs, "resume_workflow", map[string]any{"slug": "greet"}), &tog)
	if !tog.Enabled {
		t.Fatalf("resume_workflow returned enabled=false")
	}

	// test_trigger
	var tt testTriggerOutput
	decodeResult(t, callTool(t, cs, "test_trigger", map[string]any{"slug": "greet", "payload": map[string]any{"body": map[string]any{"name": "world"}}}), &tt)
	if !tt.Valid || tt.Trigger != "webhook" {
		t.Fatalf("test_trigger = %+v", tt)
	}

	// list_secrets: names only, never values!
	var ls listSecretsOutput
	res := callTool(t, cs, "list_secrets", nil)
	if strings.Contains(toolText(res), secretVal) {
		t.Fatal("secret value leaked in list_secrets")
	}
	decodeResult(t, res, &ls)
	if len(ls.Secrets) != 1 || ls.Secrets[0] != "db_pass" {
		t.Fatalf("list_secrets = %+v", ls)
	}

	// get_health
	var h HealthInfo
	decodeResult(t, callTool(t, cs, "get_health", nil), &h)
	if !h.OK || h.Workflows != 1 {
		t.Fatalf("get_health = %+v", h)
	}

	// run_workflow with idempotency_key + wait
	var r1, r2 RunResult
	decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{
		"slug":            "greet",
		"payload":         map[string]any{"body": map[string]any{"name": "alice"}},
		"wait":            true,
		"idempotency_key": "k-123",
	}), &r1)
	decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{
		"slug":            "greet",
		"payload":         map[string]any{"body": map[string]any{"name": "alice"}},
		"wait":            true,
		"idempotency_key": "k-123",
	}), &r2)
	if r1.RunID != r2.RunID {
		t.Fatalf("idempotency_key did not replay: %d vs %d", r1.RunID, r2.RunID)
	}

	// Resources
	for _, uri := range []string{"onq://workflows", "onq://workflows/greet", "onq://format", "onq://capabilities"} {
		rr, err := cs.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: uri})
		if err != nil {
			t.Fatalf("ReadResource(%s): %v", uri, err)
		}
		if len(rr.Contents) == 0 || rr.Contents[0].Text == "" {
			t.Fatalf("ReadResource(%s) returned empty", uri)
		}
		if strings.Contains(rr.Contents[0].Text, secretVal) {
			t.Fatalf("ReadResource(%s) leaked secret value", uri)
		}
	}

	// Prompts
	pr, err := cs.GetPrompt(context.Background(), &sdk.GetPromptParams{
		Name:      "create_workflow",
		Arguments: map[string]string{"goal": "send daily digest"},
	})
	if err != nil || len(pr.Messages) == 0 {
		t.Fatalf("GetPrompt(create_workflow): err=%v", err)
	}
	pr2, err := cs.GetPrompt(context.Background(), &sdk.GetPromptParams{
		Name:      "debug_failed_run",
		Arguments: map[string]string{"run_id": "1"},
	})
	if err != nil || len(pr2.Messages) == 0 {
		t.Fatalf("GetPrompt(debug_failed_run): err=%v", err)
	}
}

func TestHTTPScopedTokenAndConcurrentBurstNoLockout(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	b := testFolderBackend(FolderOptions{DataDir: data})
	live, err := tokens.OpenLive(filepath.Join(data, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var readPlain string
	_, err = live.Update(func(s *tokens.Set) error {
		_, readPlain, err = s.Add(tokens.CreateOptions{Name: "mcp-reader", Scopes: []tokens.Scope{tokens.ScopeRead}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(NewHTTPHandler(b, HTTPOptions{
		Auth: &tokens.Authenticator{Live: live},
	}))
	defer ts.Close()

	// 20 concurrent valid requests must NEVER hit 429
	var wg sync.WaitGroup
	errs := make(chan int, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("POST", ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_health","arguments":{}}}`))
			req.Header.Set("Authorization", "Bearer "+readPlain)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs <- -1
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				errs <- resp.StatusCode
			}
		}()
	}
	wg.Wait()
	close(errs)
	for code := range errs {
		t.Fatalf("concurrent valid MCP call got status %d, want 200", code)
	}

	// Read-only token is denied write_workflow
	client := sdk.NewClient(&sdk.Implementation{Name: "scoped-test", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint:             ts.URL,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: readPlain}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res := callTool(t, cs, "write_workflow", map[string]any{"slug": "x", "text": greetYAML})
	if !res.IsError || !strings.Contains(toolText(res), "[FORBIDDEN]") {
		t.Fatalf("expected FORBIDDEN for read-only token calling write_workflow, got: %+v", res)
	}
}
