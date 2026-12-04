package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

// TestMCPServeStdio checks `onq mcp serve` over stdio: stdout carries only
// valid JSON-RPC frames even while running a command step that prints to
// stdout and stderr, and it works beside a running `onq serve`.
func TestMCPServeStdio(t *testing.T) {
	skipWithoutShell(t)
	data := webData(t)

	// Start a live `onq serve` on the same data folder to confirm stdio
	// coexists with it without taking serve.lock.
	_, _, stopServe := startServe(t, data, fixtureSecrets)
	defer stopServe()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var rawOut lockedBuffer
	var stderr lockedBuffer

	teeOut := io.MultiWriter(outW, &rawOut)
	done := make(chan int, 1)
	go func() {
		env := testEnv(fixtureSecrets, &stderr)
		env.Stdin = inR
		env.Stdout = teeOut
		done <- Run([]string{"--data", data, "mcp", "serve"}, env)
		outW.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "stdio-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &sdk.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatalf("client connect: %v (stderr: %s)", err, stderr.String())
	}

	// Write a workflow whose command step prints to both stdout and stderr.
	noisy := `name: Noisy
on:
  webhook:
    path: /hooks/noisy
steps:
  - name: noise
    command:
      shell: echo "STDOUT NOISE"; echo "STDERR NOISE" >&2
`
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{
		Name:      "write_workflow",
		Arguments: map[string]any{"slug": "noisy", "text": noisy},
	})
	if err != nil || res.IsError {
		t.Fatalf("write_workflow: err=%v res=%+v", err, res)
	}
	res, err = cs.CallTool(ctx, &sdk.CallToolParams{
		Name:      "run_workflow",
		Arguments: map[string]any{"slug": "noisy"},
	})
	if err != nil || res.IsError {
		t.Fatalf("run_workflow: err=%v res=%+v", err, res)
	}

	cs.Close()
	inW.Close()
	if code := <-done; code != exit.OK {
		t.Fatalf("mcp serve exited %d: %s", code, stderr.String())
	}

	// Every non-empty line on stdout must be a valid JSON-RPC object.
	lines := strings.Split(strings.TrimSpace(rawOut.String()), "\n")
	if len(lines) == 0 {
		t.Fatal("stdout had no protocol frames")
	}
	for i, line := range lines {
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("stdout line %d is not JSON: %v\nline: %q", i+1, err, line)
		}
		if msg["jsonrpc"] != "2.0" {
			t.Errorf("stdout line %d lacks jsonrpc 2.0: %q", i+1, line)
		}
	}
}

// TestMCPServeStdioWaitsForInFlightRun checks that closing stdin mid-run
// does not cancel the running workflow: `onq mcp serve` waits for it to
// finish and the run ends `ok` in history.
func TestMCPServeStdioWaitsForInFlightRun(t *testing.T) {
	skipWithoutShell(t)
	data := t.TempDir()
	wfDir := filepath.Join(data, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "started")
	slow := "name: Slow\non:\n  webhook:\n    path: /hooks/slow\nsteps:\n  - name: wait\n    command:\n      shell: touch " + marker + " && sleep 0.3 && echo done\n"
	if err := os.WriteFile(filepath.Join(wfDir, "slow.yaml"), []byte(slow), 0o644); err != nil {
		t.Fatal(err)
	}

	inR, inW := io.Pipe()
	var stdout, stderr lockedBuffer
	done := make(chan int, 1)
	go func() {
		env := testEnv(nil, &stderr)
		env.Stdin = inR
		env.Stdout = &stdout
		done <- Run([]string{"--data", data, "mcp", "serve"}, env)
	}()

	// Initialize and fire run_workflow, then close stdin as soon as the step starts.
	frames := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"run_workflow","arguments":{"slug":"slow"}}}`,
	}
	for _, f := range frames {
		if _, err := io.WriteString(inW, f+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "slow step to start", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	// Close stdin while the step is mid-sleep.
	inW.Close()

	if code := <-done; code != exit.OK {
		t.Fatalf("mcp serve exited %d: %s", code, stderr.String())
	}
	code, out, errOut := runEnv(t, nil, "--data", data, "runs", "--json")
	if code != exit.OK {
		t.Fatalf("runs exited %d: %s", code, errOut)
	}
	if !strings.Contains(out, `"workflow":"slow"`) || !strings.Contains(out, `"status":"ok"`) || !strings.Contains(out, `"trigger":"mcp"`) {
		t.Fatalf("expected slow run to finish ok in history, got: %s", out)
	}
}

type bearerRT struct{ token string }

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// TestServeHTTPMCP checks POST /mcp on `onq serve`: 404 without mcp_token,
// Bearer auth and lockout with it, GET refused, no web session/CSRF needed,
// web login still guards `/`, and writes reload immediately for run_workflow.
func TestServeHTTPMCP(t *testing.T) {
	skipWithoutShell(t)
	data := webData(t)
	const webPass = "serve-web-password-1"
	const mcpTok = "serve-mcp-token-9988"

	// 1. No mcp_token (with web_password set): /mcp is 404, not redirected to /login.
	envNoMCP := map[string]string{"ONQ_SECRET_WEB_PASSWORD": webPass}
	for k, v := range fixtureSecrets {
		envNoMCP[k] = v
	}
	base, logs, stop := startServe(t, data, envNoMCP)
	if !strings.Contains(logs.String(), "mcp=off") {
		t.Errorf("listening log lacks mcp=off:\n%s", logs)
	}
	c := browser()
	req, _ := http.NewRequest("POST", base+"/mcp", strings.NewReader(`{}`))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /mcp without token: got %d, want 404", resp.StatusCode)
	}
	stop()

	// 2. With mcp_token and web_password: / still requires login, /mcp works with Bearer token.
	envWithMCP := map[string]string{
		"ONQ_SECRET_WEB_PASSWORD": webPass,
		"ONQ_SECRET_MCP_TOKEN":    mcpTok,
	}
	for k, v := range fixtureSecrets {
		envWithMCP[k] = v
	}
	base, logs, stop = startServe(t, data, envWithMCP)
	defer stop()
	if !strings.Contains(logs.String(), "mcp=on") || !strings.Contains(logs.String(), "web=password") {
		t.Errorf("listening log:\n%s", logs)
	}

	// Web UI login still guards /.
	if r, _ := get(t, c, base+"/"); r.StatusCode != http.StatusSeeOther || !strings.HasPrefix(r.Header.Get("Location"), "/login") {
		t.Errorf("/ was not guarded by login: %d %q", r.StatusCode, r.Header.Get("Location"))
	}

	// GET /mcp is refused with 405.
	if r, _ := get(t, c, base+"/mcp"); r.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /mcp: got %d, want 405", r.StatusCode)
	}

	// Wrong token gets 401 + WWW-Authenticate: Bearer.
	req, _ = http.NewRequest("POST", base+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer wrong-token")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "Bearer" {
		t.Errorf("wrong token: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}

	// Oversized body (> 1 MiB) is refused with 413.
	big := bytes.Repeat([]byte("a"), (1<<20)+64)
	req, _ = http.NewRequest("POST", base+"/mcp", bytes.NewReader(big))
	req.Header.Set("Authorization", "Bearer "+mcpTok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: got %d, want 413", resp.StatusCode)
	}

	// Right token works via real SDK client with no web session and no CSRF token.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "serve-http-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:             base + "/mcp",
		HTTPClient:           &http.Client{Transport: bearerRT{token: mcpTok}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("HTTP MCP connect: %v", err)
	}
	defer cs.Close()

	// Write a new workflow and run it immediately.
	wfText := "name: Fresh\non:\n  webhook:\n    path: /hooks/fresh\nsteps:\n  - name: echo\n    command:\n      argv: [echo, fresh-ok]\n"
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{
		Name:      "write_workflow",
		Arguments: map[string]any{"slug": "fresh", "text": wfText},
	})
	if err != nil || res.IsError {
		t.Fatalf("write_workflow: err=%v res=%+v", err, res)
	}
	res, err = cs.CallTool(ctx, &sdk.CallToolParams{
		Name:      "run_workflow",
		Arguments: map[string]any{"slug": "fresh"},
	})
	if err != nil || res.IsError {
		t.Fatalf("run_workflow: err=%v res=%+v", err, res)
	}
	var runOut struct {
		RunID int64 `json:"run_id"`
	}
	b, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(b, &runOut)
	if runOut.RunID <= 0 {
		t.Fatalf("run_workflow returned %s", b)
	}

	// Wait for the run to finish and verify trigger=mcp and output.
	waitFor(t, "mcp run to finish", func() bool {
		r, err := cs.CallTool(ctx, &sdk.CallToolParams{
			Name:      "read_run",
			Arguments: map[string]any{"id": runOut.RunID},
		})
		if err != nil || r.IsError {
			return false
		}
		raw, _ := json.Marshal(r.StructuredContent)
		return strings.Contains(string(raw), `"status":"ok"`) &&
			strings.Contains(string(raw), `"trigger":"mcp"`) &&
			strings.Contains(string(raw), `fresh-ok`)
	})

	// Confirm the file exists on disk and delete_workflow removes it.
	if _, err := os.Stat(filepath.Join(data, "workflows", "fresh.yaml")); err != nil {
		t.Fatalf("fresh.yaml missing: %v", err)
	}
	res, err = cs.CallTool(ctx, &sdk.CallToolParams{
		Name:      "delete_workflow",
		Arguments: map[string]any{"slug": "fresh"},
	})
	if err != nil || res.IsError {
		t.Fatalf("delete_workflow: err=%v res=%+v", err, res)
	}
}
