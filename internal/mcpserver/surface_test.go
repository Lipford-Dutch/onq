package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

// httpEnv is an MCP server over HTTP on a data folder, with tokens.
type httpEnv struct {
	t    *testing.T
	data string
	live *tokens.Live
	url  string
}

func newHTTPEnv(t *testing.T, sec secrets.Map) *httpEnv {
	t.Helper()
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	b := testFolderBackend(FolderOptions{DataDir: data, LoadSecrets: func() (secrets.Store, error) { return sec, nil }})
	live, err := tokens.OpenLive(filepath.Join(data, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(NewHTTPHandler(b, HTTPOptions{Auth: &tokens.Authenticator{Live: live}}))
	t.Cleanup(ts.Close)
	return &httpEnv{t: t, data: data, live: live, url: ts.URL}
}

func (e *httpEnv) token(name string, workflows []string, scopes ...tokens.Scope) string {
	e.t.Helper()
	var plain string
	if _, err := e.live.Update(func(s *tokens.Set) error {
		var err error
		_, plain, err = s.Add(tokens.CreateOptions{Name: name, Scopes: scopes, Workflows: workflows})
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return plain
}

// rpc sends one JSON-RPC call and returns the raw answer.
func (e *httpEnv) rpc(token, method string, params map[string]any) string {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest("POST", e.url, strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return string(out)
}

// tool calls a tool and returns its structured result, or its error text.
func (e *httpEnv) tool(token, name string, args map[string]any) (map[string]any, string) {
	e.t.Helper()
	raw := e.rpc(token, "tools/call", map[string]any{"name": name, "arguments": args})
	var msg struct {
		Result struct {
			IsError           bool             `json:"isError"`
			Content           []map[string]any `json:"content"`
			StructuredContent map[string]any   `json:"structuredContent"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		e.t.Fatalf("%s: %v: %s", name, err, raw)
	}
	if msg.Error != nil {
		return nil, msg.Error.Message
	}
	if msg.Result.IsError {
		text, _ := msg.Result.Content[0]["text"].(string)
		return nil, text
	}
	return msg.Result.StructuredContent, ""
}

const hookWF = "name: %s\noverlap: allow\non:\n  webhook:\n    path: /hooks/%s\nsteps:\n  - name: say\n    command:\n      argv: [echo, \"hi ${trigger.body.name}\"]\n"

func hook(slug string) string { return strings.ReplaceAll(hookWF, "%s", slug) }

// TestMCPDryRun is A3: dry_run_workflow previews a run as REST does, with
// the read scope, within the token's list, and records nothing.
func TestMCPDryRun(t *testing.T) {
	e := newHTTPEnv(t, secrets.Map{})
	writeWF(t, e.data, "a", hook("a"))
	writeWF(t, e.data, "b", hook("b"))
	rd := e.token("rd", []string{"a"}, tokens.ScopeRead)
	got, errText := e.tool(rd, "dry_run_workflow", map[string]any{"slug": "a", "payload": map[string]any{"body": map[string]any{"name": "ann"}}})
	if errText != "" {
		t.Fatalf("dry_run_workflow: %s", errText)
	}
	// The same shape as REST, which writes engine.DryRunResult.
	raw, _ := json.Marshal(got)
	var res engine.DryRunResult
	if err := json.Unmarshal(raw, &res); err != nil || res.Workflow != "a" || len(res.Steps) != 1 || res.Steps[0].Name != "say" {
		t.Fatalf("dry run: %v %s", err, raw)
	}
	want, _ := json.Marshal(engine.DryRunResult{})
	var wantKeys, gotKeys map[string]any
	json.Unmarshal(want, &wantKeys)
	json.Unmarshal(raw, &gotKeys)
	for k := range wantKeys {
		if _, ok := gotKeys[k]; !ok {
			t.Errorf("dry run answer lacks %q: %s", k, raw)
		}
	}
	if !strings.Contains(string(raw), "hi ann") {
		t.Errorf("dry run did not resolve the input: %s", raw)
	}
	_, hidden := e.tool(rd, "dry_run_workflow", map[string]any{"slug": "b"})
	_, absent := e.tool(rd, "dry_run_workflow", map[string]any{"slug": "c"})
	if !strings.Contains(hidden, "NOT_FOUND") || strings.ReplaceAll(hidden, `"b"`, "X") != strings.ReplaceAll(absent, `"c"`, "X") {
		t.Errorf("hidden %q, absent %q", hidden, absent)
	}
	db, err := store.Open(e.data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if runs, _ := db.List(store.Filter{}); len(runs) != 0 {
		t.Fatalf("a dry run recorded %d runs", len(runs))
	}
}

// TestMCPScopesAndKeys covers the agents slice's unproven items over MCP:
// an idempotency_key belongs to one token, a listed token cannot watch
// other workflows with on.run, and starting MCP servers needs run.
func TestMCPScopesAndKeys(t *testing.T) {
	e := newHTTPEnv(t, secrets.Map{})
	writeWF(t, e.data, "a", hook("a"))
	one := e.token("one", nil, tokens.ScopeRun)
	two := e.token("two", nil, tokens.ScopeRun)
	r1, _ := e.tool(one, "run_workflow", map[string]any{"slug": "a", "idempotency_key": "k"})
	r2, _ := e.tool(two, "run_workflow", map[string]any{"slug": "a", "idempotency_key": "k"})
	r3, _ := e.tool(one, "run_workflow", map[string]any{"slug": "a", "idempotency_key": "k"})
	if r1 == nil || r2 == nil || r1["run_id"] == r2["run_id"] || r3["run_id"] != r1["run_id"] {
		t.Fatalf("one key, two tokens: %v %v %v", r1, r2, r3)
	}

	ed := e.token("ed", []string{"a", "w"}, tokens.ScopeEdit)
	watcher := func(watch string) string {
		return "name: W\non:\n  run:\n    status: failed\n" + watch + "steps:\n  - name: say\n    command:\n      argv: [echo, \"${trigger.error}\"]\n"
	}
	for _, watch := range []string{"", "    workflows: [b]\n"} {
		if _, errText := e.tool(ed, "write_workflow", map[string]any{"slug": "w", "text": watcher(watch)}); !strings.Contains(errText, "FORBIDDEN") || !strings.Contains(errText, "on.run") {
			t.Fatalf("on.run watching %q: %s", watch, errText)
		}
	}
	if _, err := os.Stat(filepath.Join(e.data, "workflows", "w.yaml")); !os.IsNotExist(err) {
		t.Fatal("w.yaml was written")
	}
	if _, errText := e.tool(ed, "write_workflow", map[string]any{"slug": "w", "text": watcher("    workflows: [a]\n")}); errText != "" {
		t.Fatalf("on.run watching a listed workflow: %s", errText)
	}

	rd := e.token("rd", nil, tokens.ScopeRead)
	if _, errText := e.tool(rd, "list_mcp_tools", map[string]any{"server": "fs"}); !strings.Contains(errText, "FORBIDDEN") || !strings.Contains(errText, api.WhyToolsNeedRun) {
		t.Fatalf("read token lists MCP tools: %s", errText)
	}
	if _, errText := e.tool(rd, "validate_workflow", map[string]any{"text": hook("a"), "online": true}); !strings.Contains(errText, "FORBIDDEN") || !strings.Contains(errText, api.WhyOnlineNeedRun) {
		t.Fatalf("read token validates online: %s", errText)
	}
	if _, errText := e.tool(rd, "validate_workflow", map[string]any{"text": hook("a")}); errText != "" {
		t.Fatalf("read token validates offline: %s", errText)
	}
	if _, errText := e.tool(one, "validate_workflow", map[string]any{"text": hook("a"), "online": true}); errText != "" {
		t.Fatalf("run token validates online: %s", errText)
	}
}

// TestMCPCancelledRun checks that read_run and list_runs know the cancelled
// status and that read_run carries cancelled_by.
func TestMCPCancelledRun(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	db, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	rec := db.Recorder(nil, store.Meta{Trigger: "api"})
	id, err := rec.ReserveQueued("a", map[string]any{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Cancel(time.Now(), "token:ci"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	cs := connectInMemory(t, testFolderBackend(FolderOptions{DataDir: data}))
	var run map[string]any
	decodeResult(t, callTool(t, cs, "read_run", map[string]any{"id": id}), &run)
	if run["status"] != "cancelled" || run["cancelled_by"] != "token:ci" {
		t.Fatalf("read_run: %v", run)
	}
	var list listRunsOutput
	decodeResult(t, callTool(t, cs, "list_runs", map[string]any{"status": "cancelled"}), &list)
	if len(list.Runs) != 1 {
		t.Fatalf("list_runs status cancelled: %+v", list)
	}
}

// TestDebugPromptNeedsRunID checks that debug_failed_run without run_id is
// an error, not a prompt with holes in it.
func TestDebugPromptNeedsRunID(t *testing.T) {
	data := t.TempDir()
	cs := connectInMemory(t, testFolderBackend(FolderOptions{DataDir: data}))
	for _, args := range []map[string]string{nil, {"run_id": ""}, {"run_id": "x"}} {
		if pr, err := cs.GetPrompt(context.Background(), &sdk.GetPromptParams{Name: "debug_failed_run", Arguments: args}); err == nil {
			t.Fatalf("debug_failed_run %v: %+v", args, pr.Messages[0].Content)
		}
	}
	pr, err := cs.GetPrompt(context.Background(), &sdk.GetPromptParams{Name: "debug_failed_run", Arguments: map[string]string{"run_id": "7"}})
	if err != nil || !strings.Contains(pr.Messages[0].Content.(*sdk.TextContent).Text, "read_run(id=7)") {
		t.Fatalf("debug_failed_run 7: %v", err)
	}
}

// TestStdioRefusesTakenWebhookPath checks that `onq mcp serve` over stdio
// refuses a workflow whose webhook path another file holds, as serve does.
func TestStdioRefusesTakenWebhookPath(t *testing.T) {
	data := t.TempDir()
	writeWF(t, data, "a", hook("a"))
	cs := connectInMemory(t, testFolderBackend(FolderOptions{DataDir: data}))
	taken := strings.Replace(hook("b"), "/hooks/b", "/hooks/a", 1)
	res := callTool(t, cs, "write_workflow", map[string]any{"slug": "b", "text": taken})
	if !res.IsError || !strings.Contains(toolText(res), "/hooks/a is already used by a.yaml") {
		t.Fatalf("taken path: %s", toolText(res))
	}
	if _, err := os.Stat(filepath.Join(data, "workflows", "b.yaml")); !os.IsNotExist(err) {
		t.Fatal("b.yaml was written")
	}
	// A file may keep its own path, and a free path is fine.
	if res := callTool(t, cs, "write_workflow", map[string]any{"slug": "a", "text": hook("a")}); res.IsError {
		t.Fatalf("rewrite a: %s", toolText(res))
	}
	if res := callTool(t, cs, "write_workflow", map[string]any{"slug": "b", "text": hook("b")}); res.IsError {
		t.Fatalf("free path: %s", toolText(res))
	}
}

// TestFormatResourceIsTheGuide is A1 over MCP: onq://format is the one
// format guide skill.md also carries, linking the configured docs.
func TestFormatResourceIsTheGuide(t *testing.T) {
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), []byte("docs_url: https://docs.example/onq/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cs := connectInMemory(t, testFolderBackend(FolderOptions{DataDir: data}))
	rr, err := cs.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: "onq://format"})
	if err != nil {
		t.Fatal(err)
	}
	text := rr.Contents[0].Text
	if !strings.Contains(text, api.FormatGuide("https://docs.example/onq/")) || !strings.Contains(text, "https://docs.example/onq/FORMAT/") {
		t.Fatalf("onq://format:\n%s", text)
	}
	for _, wrong := range []string{"`tz`", "`verify`"} {
		if strings.Contains(text, wrong) {
			t.Errorf("onq://format names %s", wrong)
		}
	}
}
