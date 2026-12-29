package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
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

// An online validate_workflow over stdio stops the MCP servers it started:
// they are gone while mcp serve still runs.
func TestMCPServeOnlineValidateStopsServers(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	data := mcpData(t, stdioConfig(log), nil)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr lockedBuffer
	done := make(chan int, 1)
	go func() {
		env := testEnv(nil, &stderr)
		env.Stdin = inR
		env.Stdout = outW
		done <- Run([]string{"--data", data, "mcp", "serve"}, env)
		outW.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "stdio-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &sdk.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatalf("client connect: %v (stderr: %s)", err, stderr.String())
	}
	for range 2 {
		res, err := cs.CallTool(ctx, &sdk.CallToolParams{
			Name:      "validate_workflow",
			Arguments: map[string]any{"slug": "w", "online": true, "text": "name: W\non: {webhook: {path: /hooks/w}}\nsteps:\n  - name: s\n    mcp: {server: fake, tool: echo, arguments: {text: a}}\n"},
		})
		if err != nil || res.IsError {
			t.Fatalf("validate_workflow: err=%v res=%+v", err, res)
		}
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	started := 0
	for _, line := range strings.Split(string(b), "\n") {
		var pid int
		if _, err := fmt.Sscanf(line, "start %d", &pid); err == nil {
			started++
			waitGone(t, pid)
		}
	}
	if started != 2 {
		t.Errorf("%d servers started for 2 online checks:\n%s", started, b)
	}
	cs.Close()
	inW.Close()
	if code := <-done; code != exit.OK {
		t.Fatalf("mcp serve exited %d: %s", code, stderr.String())
	}
}

// Killed outright during a call, mcp serve leaves no MCP server behind, nor
// anything the server started. The fake sleeps through its input closing.
func TestMCPServeKilledLeavesNoServer(t *testing.T) {
	cmd, pids := blockedServe(t)
	cmd.Process.Kill()
	cmd.Wait()
	for _, pid := range pids {
		waitGone(t, pid)
	}
}

// blockedServe runs mcp serve as a process of its own and returns when its
// MCP server is in a call, with the pids of the server and of its child.
func blockedServe(t *testing.T) (*exec.Cmd, []int) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "fake.log")
	data := mcpData(t, fmt.Sprintf("mcp_servers:\n  fake:\n    command: [%q, -log, %q, -spawn]\n", fakeBin, log), map[string]string{
		"slow": "name: Slow\non: {webhook: {path: /hooks/slow}}\nsteps:\n  - name: s\n    mcp: {server: fake, tool: sleep, arguments: {seconds: 60}}\n",
	})
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "ONQ_TEST_MCP_SERVE="+data)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	fmt.Fprintln(stdin, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"run_workflow","arguments":{"slug":"slow"}}}`)
	var pids []int
	t.Cleanup(func() {
		for _, pid := range pids {
			if p, err := os.FindProcess(pid); err == nil {
				p.Kill()
			}
		}
	})
	waitFor(t, "the call on the server", func() bool {
		b, _ := os.ReadFile(log)
		var started []int
		inCall := false
		for _, line := range strings.Split(string(b), "\n") {
			var pid int
			if _, err := fmt.Sscanf(line, "start %d", &pid); err == nil {
				started = append(started, pid)
			}
			inCall = inCall || strings.HasPrefix(line, "sleep ")
		}
		pids = started
		return len(pids) == 2 && inCall
	})
	return cmd, pids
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

// TestMCPAgentStepStdioAndHTTP checks that workflows with `agent` steps
// validate against config.yaml's agents over both stdio and POST /mcp, and
// run over stdio through the same stepContext as `onq run`.
func TestMCPAgentStepStdioAndHTTP(t *testing.T) {
	skipWithoutShell(t)
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "agents:\n  fake:\n    command: [sh, -c, 'cat >/dev/null; printf \"{\\\"urgent\\\":true,\\\"summary\\\":\\\"from-fake-agent\\\"}\\n\"']\n"
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	goodAgentWF := `name: Agent triage
on:
  webhook:
    path: /hooks/triage
steps:
  - name: triage
    agent:
      use: fake
      prompt: Is this urgent?
      input: ${trigger.body}
      json: true
`
	badAgentWF := `name: Bad agent
on:
  webhook:
    path: /hooks/bad-agent
steps:
  - name: triage
    agent:
      use: nope
      prompt: hi
`
	checkValidate := func(t *testing.T, cs *sdk.ClientSession) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res, err := cs.CallTool(ctx, &sdk.CallToolParams{
			Name:      "validate_workflow",
			Arguments: map[string]any{"slug": "triage", "text": goodAgentWF},
		})
		if err != nil || res.IsError {
			t.Fatalf("validate good agent: err=%v res=%+v", err, res)
		}
		raw, _ := json.Marshal(res.StructuredContent)
		if !strings.Contains(string(raw), `"ok":true`) {
			t.Fatalf("expected ok:true for configured agent, got %s", raw)
		}

		res, err = cs.CallTool(ctx, &sdk.CallToolParams{
			Name:      "validate_workflow",
			Arguments: map[string]any{"slug": "bad-agent", "text": badAgentWF},
		})
		if err != nil || res.IsError {
			t.Fatalf("validate bad agent: err=%v res=%+v", err, res)
		}
		raw, _ = json.Marshal(res.StructuredContent)
		if !strings.Contains(string(raw), `"ok":false`) ||
			!strings.Contains(string(raw), `agent \"nope\" is not in config.yaml; the agents are fake`) {
			t.Fatalf("unexpected bad-agent validation output: %s", raw)
		}
	}

	// 1. Over stdio (`onq mcp serve`): validate good/bad agent, write and run.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr lockedBuffer
	done := make(chan int, 1)
	go func() {
		env := testEnv(nil, &stderr)
		env.Stdin = inR
		env.Stdout = outW
		done <- Run([]string{"--data", data, "mcp", "serve"}, env)
		outW.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "agent-stdio-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &sdk.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatalf("stdio connect: %v (stderr: %s)", err, stderr.String())
	}
	checkValidate(t, cs)

	res, err := cs.CallTool(ctx, &sdk.CallToolParams{
		Name:      "write_workflow",
		Arguments: map[string]any{"slug": "triage", "text": goodAgentWF},
	})
	if err != nil || res.IsError {
		t.Fatalf("write_workflow: err=%v res=%+v", err, res)
	}
	res, err = cs.CallTool(ctx, &sdk.CallToolParams{
		Name:      "run_workflow",
		Arguments: map[string]any{"slug": "triage", "payload": map[string]any{"body": map[string]any{"msg": "help"}}},
	})
	if err != nil || res.IsError {
		t.Fatalf("run_workflow: err=%v res=%+v", err, res)
	}
	var runOut struct {
		RunID  int64  `json:"run_id"`
		Status string `json:"status"`
	}
	b, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(b, &runOut)
	if runOut.Status != "ok" || runOut.RunID <= 0 {
		t.Fatalf("agent run_workflow = %s", b)
	}
	res, err = cs.CallTool(ctx, &sdk.CallToolParams{
		Name:      "read_run",
		Arguments: map[string]any{"id": runOut.RunID},
	})
	if err != nil || res.IsError {
		t.Fatalf("read_run: err=%v res=%+v", err, res)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if !strings.Contains(string(raw), "from-fake-agent") {
		t.Fatalf("read_run lacks agent output: %s", raw)
	}
	cs.Close()
	inW.Close()
	if code := <-done; code != exit.OK {
		t.Fatalf("mcp serve exited %d: %s", code, stderr.String())
	}

	// 2. Over HTTP (`POST /mcp` on `onq serve`): validate good/bad agent.
	const tok = "agent-mcp-token-1234"
	base, _, stop := startServe(t, data, map[string]string{"ONQ_SECRET_MCP_TOKEN": tok})
	defer stop()
	httpClient := sdk.NewClient(&sdk.Implementation{Name: "agent-http-test", Version: "1"}, nil)
	hcs, err := httpClient.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:             base + "/mcp",
		HTTPClient:           &http.Client{Transport: bearerRT{token: tok}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("HTTP connect: %v", err)
	}
	defer hcs.Close()
	checkValidate(t, hcs)
}

// TestMCPServeDrainsBeforeEOFAndBadLine checks that `onq mcp serve` answers
// every valid JSON-RPC request already read from stdin before exiting on EOF
// or on a subsequent malformed line.
func TestMCPServeDrainsBeforeEOFAndBadLine(t *testing.T) {
	data := t.TempDir()
	runStdio := func(in string, args ...string) (int, string, string) {
		var outBuf, errBuf bytes.Buffer
		code := Run(args, Env{
			Stdin: strings.NewReader(in), Stdout: &outBuf, Stderr: &errBuf,
			Getenv: func(string) string { return "" }, Version: "test",
		})
		return code, outBuf.String(), errBuf.String()
	}
	if code, _, stderr := runStdio("", "init", data); code != exit.OK {
		t.Fatalf("init failed (%d): %s", code, stderr)
	}
	initReq := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	notif := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	callReq := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_workflows","arguments":{}}}`

	// 1. Immediate EOF right after valid requests.
	input := strings.Join([]string{initReq, notif, callReq}, "\n") + "\n"
	code, stdout, stderr := runStdio(input, "--data", data, "mcp", "serve")
	if code != exit.OK {
		t.Fatalf("EOF case exited %d, stderr: %s", code, stderr)
	}
	if !strings.Contains(stdout, `"id":1`) || !strings.Contains(stdout, `"id":2`) || !strings.Contains(stdout, `"hello"`) {
		t.Fatalf("EOF case dropped responses; stdout=%q stderr=%q", stdout, stderr)
	}

	// 2. A bad line gets a parse error (id null) and the session carries on:
	// the request after it is answered too. Every line of stdout is one
	// whole JSON message.
	listReq := `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`
	badInput := input + "{bad json\n" + `{"foo":1}` + "\n" + listReq + "\n"
	code, stdout, stderr = runStdio(badInput, "--data", data, "mcp", "serve")
	if code != exit.OK {
		t.Fatalf("bad line case exited %d, stderr: %s", code, stderr)
	}
	if !strings.Contains(stdout, `"id":1`) || !strings.Contains(stdout, `"id":2`) || !strings.Contains(stdout, `"hello"`) {
		t.Fatalf("bad line case dropped earlier responses; stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stdout, `"code":-32700`) || !strings.Contains(stdout, `"id":null`) || !strings.Contains(stdout, `"code":-32600`) {
		t.Fatalf("no parse error or invalid request answer; stdout=%q", stdout)
	}
	if !strings.Contains(stdout, `"id":3,"result"`) {
		t.Fatalf("the request after the bad line was not answered; stdout=%q", stdout)
	}
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatalf("stdout line is not one JSON message: %q", line)
		}
	}

	// 2b. An id of the wrong type, a second initialize, an id already in
	// flight and a line over 4 MiB each get a JSON-RPC error; the session
	// goes on and answers the request after them.
	odd := strings.Join([]string{
		`{"jsonrpc":"2.0","id":{"a":1},"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":[1],"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":true,"method":"tools/list"}`,
		strings.Replace(initReq, `"id":1`, `"id":9`, 1),
		`{"jsonrpc":"2.0","id":50,"method":"tools/call","params":{"name":"get_health","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":50,"method":"tools/call","params":{"name":"list_workflows","arguments":{}}}`,
		strings.Repeat("a", 4<<20+10),
		`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`,
	}, "\n") + "\n"
	code, stdout, stderr = runStdio(initReq+"\n"+notif+"\n"+odd, "--data", data, "mcp", "serve")
	if code != exit.OK {
		t.Fatalf("odd frames exited %d: %s", code, stderr)
	}
	for _, want := range []string{
		`"message":"Invalid Request: an id is a string, a number or null"},"id":null`,
		`"message":"Invalid Request: the session is already initialized"},"id":9`,
		`"message":"Parse error: the line is longer than 4 MiB"},"id":null`,
		`"id":50,"result"`,
		`"id":7,"result"`,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("odd frames: stdout lacks %s", want)
		}
	}
	// The second request with id 50 gets an error if the first is still in
	// flight, else its own answer: never silence.
	if n := strings.Count(stdout, `"id":50`); n != 2 {
		t.Errorf("%d answers for the two requests with id 50, want 2", n)
	}
	if n := strings.Count(stdout, "an id is a string"); n != 3 {
		t.Errorf("%d wrong-type id answers, want 3", n)
	}
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if !json.Valid([]byte(line)) || strings.Contains(line, `"code":0`) {
			t.Fatalf("stdout line: %.200q", line)
		}
	}

	// 3. A request id sent twice while in flight does not hold the exit.
	done := make(chan int, 1)
	go func() {
		code, _, _ := runStdio(input+callReq+"\n", "--data", data, "mcp", "serve")
		done <- code
	}()
	select {
	case code := <-done:
		if code != exit.OK {
			t.Fatalf("repeated id case exited %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("mcp serve hung at EOF after a repeated request id")
	}
}
