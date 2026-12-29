package cli

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// hostile holds an OSC title change, a C1 control, a bidirectional override
// and a line of its own: what a server must not be able to do to the terminal
// of a person who asks it something.
const hostile = "x\x1b]0;pwned\x07\u009b2J\u202e\r\nFORGED line"

// checkSafe fails when text holds a raw control or bidirectional character.
func checkSafe(t *testing.T, what, text string) {
	t.Helper()
	for _, raw := range []string{"\x1b", "\x07", "\u009b", "\u202e", "\r"} {
		if strings.Contains(text, raw) {
			t.Errorf("%s prints %q raw:\n%q", what, raw, text)
		}
	}
}

// hostileServer answers every route the CLI reads with hostile in every
// text field.
func hostileServer(t *testing.T) string {
	t.Helper()
	run := map[string]any{
		"id": 7, "workflow": hostile, "workflow_hash": "\x1b[2J" + hostile, "trigger": hostile, "fired_by": hostile,
		"status": hostile, "cancelled_by": hostile, "started": hostile, "error": hostile, "payload": map[string]any{hostile: hostile},
		"steps": []any{map[string]any{
			"name": hostile, "kind": hostile, "status": hostile, "error": hostile, "input": hostile,
			"output": map[string]any{"results": []any{hostile}, "failed_index": 0, "statuses": []any{hostile}, "attempts": []any{1}},
		}, map[string]any{
			"name": hostile, "kind": hostile, "status": "ok", "stopped": true, "output": map[string]any{"reason": hostile},
		}},
	}
	cancelled := map[string]any{"id": 8, "workflow": hostile, "status": "cancelled", "cancelled_by": hostile, "started": hostile, "steps": []any{}}
	token := map[string]any{"id": hostile, "name": hostile, "scopes": []string{hostile}, "workflows": []string{hostile}}
	event := map[string]any{"seq": 1, "type": hostile, "workflow": hostile, "run_id": 7, "created_at": "2026-12-29T00:00:00Z"}
	workflows := map[string]any{"workflows": []any{
		map[string]any{"slug": hostile, "name": hostile, "trigger": hostile, "detail": hostile, "valid": true},
		map[string]any{"slug": hostile, "name": hostile},
	}}
	answers := map[string]any{
		"GET /api/v1/workflows":        workflows,
		"POST /api/v1/workflows/w/run": map[string]any{"run_id": 7, "workflow": hostile, "status": hostile, "completed": true, "run": run},
		"POST /api/v1/workflows/w/dry-run": map[string]any{"workflow": hostile, "steps": []any{map[string]any{
			"name": hostile, "kind": hostile, "phase": hostile, "if": hostile, "if_status": hostile, "if_error": hostile,
			"for_each_error": hostile, "config": hostile, "config_errors": []string{hostile}, "unresolved": []string{hostile},
		}}},
		"POST /api/v1/workflows/w/validate": map[string]any{"ok": false, "file": hostile, "errors": []any{
			map[string]any{"file": hostile, "step": hostile, "field": hostile, "message": hostile},
		}},
		"POST /api/v1/workflows/m/validate": map[string]any{"ok": false, "file": hostile, "messages": []string{hostile}},
		"POST /api/v1/workflows/v/validate": map[string]any{"ok": true, "file": hostile},
		"GET /api/v1/runs":                  map[string]any{"runs": []any{run, cancelled}},
		"GET /api/v1/runs/7":                run,
		"GET /api/v1/runs/8":                cancelled,
		"POST /api/v1/runs/7/rerun":         map[string]any{"run_id": 7, "workflow": hostile, "status": hostile, "completed": true, "run": run},
		"GET /api/v1/secrets":               map[string]any{"secrets": []string{hostile}},
		"GET /api/v1/mcp-servers": map[string]any{"servers": []any{
			map[string]any{"name": hostile, "transport": hostile, "url": hostile},
			map[string]any{"name": hostile, "transport": "stdio", "command": []string{hostile}},
		}},
		"GET /api/v1/mcp-servers/s/tools": map[string]any{"tools": []any{map[string]any{
			"name": hostile, "description": hostile, "input_schema": map[string]any{"properties": map[string]any{
				hostile: map[string]any{"type": hostile, "description": hostile},
			}},
		}}},
		"GET /api/v1/agents": map[string]any{"agents": []any{
			map[string]any{"name": hostile, "kind": hostile, "url": hostile, "model": hostile},
			map[string]any{"name": hostile, "kind": "command", "command": []string{hostile}},
		}},
		"GET /api/v1/tokens":  map[string]any{"tokens": []any{token}},
		"POST /api/v1/tokens": map[string]any{"token": token, "plaintext": hostile},
		"GET /api/v1/events":  map[string]any{"events": []any{event}, "tail": true},
		"GET /healthz":        map[string]any{"ok": true, "version": hostile},
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if a, ok := answers[r.Method+" "+r.URL.Path]; ok {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/tokens" {
				w.WriteHeader(http.StatusCreated)
			}
			json.NewEncoder(w).Encode(a)
			return
		}
		w.WriteHeader(http.StatusTeapot)
		json.NewEncoder(w).Encode(map[string]any{"title": hostile, "detail": hostile, "code": hostile})
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// No text command lets a server's strings reach the terminal raw, whatever
// field they come in, and none lets one start a line of its own.
func TestRemoteTextIsEscaped(t *testing.T) {
	url := hostileServer(t)
	for _, line := range []string{
		"list", "validate w", "validate m", "validate v", "run w", "run w --dry-run", "runs", "show 7", "show 8", "rerun 7",
		"secrets list", "mcp list", "mcp list s", "agents list", "tokens list", "tokens create t", "logs", "logs --after 1", "healthcheck",
	} {
		_, stdout, stderr := runEnv(t, nil, append([]string{"--url", url}, strings.Fields(line)...)...)
		if !strings.Contains(stdout, `\u001b`) {
			t.Errorf("%s does not show the server's text escaped:\n%s%s", line, stdout, stderr)
		}
		checkSafe(t, line, stdout+stderr)
		if strings.Contains(stdout, "\nFORGED") {
			t.Errorf("%s lets a server's text start a line:\n%s", line, stdout)
		}
	}
	// A refusal, in the server's words.
	for _, line := range []string{"show 9", "cancel 9", "pause w", "pull w", "tokens revoke t"} {
		code, stdout, stderr := runEnv(t, nil, append([]string{"--url", url}, strings.Fields(line)...)...)
		if code == exit.OK || !strings.Contains(stderr, `\u001b`) {
			t.Errorf("%s: exit %d, stderr %q", line, code, stderr)
		}
		checkSafe(t, line, stdout+stderr)
		if strings.Contains(stderr, "\nFORGED") {
			t.Errorf("%s lets a server's error start a line:\n%s", line, stderr)
		}
	}
}

// The live event stream prints through the same escaping, and so does the
// refusal that ends it.
func TestRemoteLogStreamIsEscaped(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls++; calls == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			b, _ := json.Marshal(map[string]any{"seq": 4, "type": hostile, "workflow": hostile, "run_id": 1})
			fmt.Fprintf(w, "id: 4\nevent: x\ndata: %s\n\n", b)
			return
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]any{"detail": hostile})
	}))
	defer ts.Close()
	code, stdout, stderr := runEnv(t, nil, "--url", ts.URL, "logs", "--follow", "--after", "3")
	if code != exit.Error || !strings.Contains(stdout, `\u001b`) || !strings.Contains(stderr, `\u001b`) {
		t.Errorf("exit %d\n%q\n%q", code, stdout, stderr)
	}
	checkSafe(t, "logs --follow", stdout+stderr)
	if strings.Contains(stdout+stderr, "\nFORGED") {
		t.Errorf("logs --follow lets a server's text start a line:\n%s%s", stdout, stderr)
	}
}

// A name longer than the widest column fmt can pad prints without breaking
// its row, and does not widen every short row under it.
func TestRemoteOversizedFields(t *testing.T) {
	huge := strings.Repeat("a", 1_000_001)
	list := func(long map[string]any, short map[string]any) []any {
		rows := []any{long}
		for range 50 {
			rows = append(rows, short)
		}
		return rows
	}
	steps := list(map[string]any{"name": huge, "status": huge, "kind": "stop"}, map[string]any{"name": "s", "status": "ok", "kind": "stop"})
	run := map[string]any{"id": 7, "workflow": "w", "status": "ok", "steps": steps}
	started := map[string]any{"run_id": 7, "completed": true, "run": run}
	answers := map[string]any{
		"/api/v1/workflows":           map[string]any{"workflows": list(map[string]any{"slug": huge, "trigger": huge, "valid": true}, map[string]any{"slug": "w", "valid": true})},
		"/api/v1/runs":                map[string]any{"runs": list(map[string]any{"id": 2, "workflow": huge, "status": huge}, map[string]any{"id": 1, "workflow": "w", "status": "ok"})},
		"/api/v1/runs/7":              run,
		"/api/v1/runs/7/rerun":        started,
		"/api/v1/workflows/w/run":     started,
		"/api/v1/workflows/w/dry-run": map[string]any{"workflow": "w", "steps": steps},
		"/api/v1/mcp-servers":         map[string]any{"servers": list(map[string]any{"name": huge, "transport": huge}, map[string]any{"name": "m", "transport": "http"})},
		"/api/v1/mcp-servers/m/tools": map[string]any{"tools": []any{map[string]any{"name": "t", "input_schema": map[string]any{"properties": map[string]any{huge: map[string]any{"type": huge}, "b": map[string]any{}}}}}},
		"/api/v1/agents":              map[string]any{"agents": list(map[string]any{"name": huge, "kind": huge, "url": huge}, map[string]any{"name": "a", "kind": "url"})},
		"/api/v1/tokens":              map[string]any{"tokens": list(map[string]any{"id": huge, "name": huge, "scopes": []string{huge}, "workflows": []string{huge}}, map[string]any{"id": "t", "name": "t"})},
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(answers[r.URL.Path])
	}))
	defer ts.Close()
	for _, line := range []string{"list", "runs", "show 7", "run w", "run w --dry-run", "rerun 7", "mcp list", "mcp list m", "agents list", "tokens list"} {
		_, stdout, stderr := runEnv(t, nil, append([]string{"--url", ts.URL}, strings.Fields(line)...)...)
		if !strings.Contains(stdout, "aaa") || strings.Contains(stdout, "%!") {
			t.Errorf("%s does not print the long name: %.80q %.200s", line, stdout, stderr)
		}
		if len(stdout) > 4*len(huge) {
			t.Errorf("%s prints %d bytes for a few short rows and one long one", line, len(stdout))
		}
	}
}

// An event with anything after its JSON is not an event.
func TestRemoteLogStreamDropsMalformedEvents(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls++; calls == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"seq":4,"type":"good"}`+"\n\n"+`data: {"seq":5,"type":"stray"}]`+"\n\n"+`data: {"seq":6,"type":"twice"} {}`+"\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"detail":"done"}`)
	}))
	defer ts.Close()
	_, stdout, _ := runEnv(t, nil, "--url", ts.URL, "logs", "--follow", "--after", "3")
	if !strings.Contains(stdout, "good") || strings.Contains(stdout, "stray") || strings.Contains(stdout, "twice") {
		t.Errorf("stream prints:\n%s", stdout)
	}
}

// A whole number past 2^53 in a payload, an input, an output or an event
// comes back from a server digit for digit.
func TestRemoteKeepsWholeNumbersExact(t *testing.T) {
	const big = "9007199254740993"
	const step = `{"name":"s","kind":"command","status":"ok","input":{"n":` + big + `},"output":{"n":` + big + `}}`
	const run = `{"id":7,"workflow":"w","status":"ok","started":"2026-12-29T00:00:00Z","payload":{"n":` + big + `},"steps":[` + step + `]}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			if r.URL.Query().Get("after") != "3" {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"detail":"done"}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"seq":4,"type":"x","data":{"n":`+big+`}}`+"\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/runs/7":
			fmt.Fprint(w, run)
		case "/api/v1/events":
			fmt.Fprint(w, `{"tail":true,"events":[{"seq":4,"type":"x","data":{"n":`+big+`}}]}`)
		case "/api/v1/workflows/w/dry-run":
			fmt.Fprint(w, `{"workflow":"w","steps":[{"name":"s","config":{"n":`+big+`}}]}`)
		default:
			fmt.Fprint(w, `{"run_id":7,"completed":true,"run":`+run+`}`)
		}
	}))
	defer ts.Close()
	for line, want := range map[string]int{
		"show 7": 3, "--json show 7": 3, "--json run w": 3, "--json rerun 7": 3, "run w --dry-run": 1, "--json run w --dry-run": 1,
		"--json logs": 1, "--json logs --after 1": 1, "--json logs --follow --after 3": 1,
	} {
		_, stdout, stderr := runEnv(t, nil, append([]string{"--url", ts.URL}, strings.Fields(line)...)...)
		if n := strings.Count(stdout, `"n":`+big); n != want {
			t.Errorf("%s shows %s %d times, want %d:\n%s%s", line, big, n, want, stdout, stderr)
		}
	}
}

// show of a for_each step that failed lists the same items against a server
// as on the machine itself. Only the item rows are compared: the server's
// times are in whole milliseconds, so a duration may round differently.
func TestRemoteShowPrintsForEachItems(t *testing.T) {
	skipWithoutShell(t)
	dir := t.TempDir()
	base, tok, cleanup := startTestAPIServer(t, dir, secrets.Map{}, map[string]config.MCPServer{}, nil)
	defer cleanup()
	wf := `name: Items
on: {webhook: {path: /hooks/items}}
steps:
  - name: each
    for_each: ${[1, 2, 3]}
    retry: {attempts: 2, delay: 1ms}
    command: {argv: [sh, -c, "test $0 != 2", "${string(item)}"]}
`
	if err := os.WriteFile(filepath.Join(dir, "workflows", "items.yaml"), []byte(wf), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runEnv(t, nil, "--data", dir, "run", "items"); code != exit.RunFailed {
		t.Fatalf("run: exit %d\n%s%s", code, stdout, stderr)
	}
	_, local, _ := runEnv(t, nil, "--data", dir, "show", "1")
	if !strings.Contains(local, "item 1  failed") || !strings.Contains(local, "item 2  not reached") {
		t.Fatalf("local show has no items:\n%s", local)
	}
	_, remote, stderr := runEnv(t, map[string]string{"ONQ_TOKEN": tok}, "--url", base, "show", "1")
	items := func(s string) (rows []string) {
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "item ") {
				rows = append(rows, line)
			}
		}
		return rows
	}
	if got, want := items(remote), items(local); len(want) != 3 || !slices.Equal(got, want) {
		t.Errorf("remote show differs from local.\nremote:\n%s%s\nlocal:\n%s", remote, stderr, local)
	}
}

// What an MCP server says about itself is escaped by the local commands too.
func TestLocalMCPTextIsEscaped(t *testing.T) {
	tool := map[string]any{"name": hostile, "description": hostile, "inputSchema": map[string]any{
		"type": "object", "properties": map[string]any{hostile: map[string]any{"type": []string{"string", hostile}, "description": hostile}},
	}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		answer := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		switch req.Method {
		case "initialize":
			answer["result"] = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "h", "version": "1"}}
		case "tools/list":
			answer["result"] = map[string]any{"tools": []any{tool}}
		default:
			if req.ID == nil {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			answer["error"] = map[string]any{"code": -32601, "message": "method not found"}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(answer)
	}))
	defer ts.Close()
	dir := mcpData(t, "mcp_servers:\n  h:\n    url: "+ts.URL+"\n", map[string]string{
		"w": "name: W\non: {webhook: {path: /hooks/w}}\nsteps:\n  - name: s\n    mcp: {server: h, tool: other}\n",
	})
	for _, args := range [][]string{{"mcp", "list", "h"}, {"validate", "--online"}} {
		_, stdout, stderr := runEnv(t, nil, append([]string{"--data", dir}, args...)...)
		if !strings.Contains(stdout, `\u001b`) {
			t.Errorf("%v does not show the tool's name escaped:\n%s%s", args, stdout, stderr)
		}
		checkSafe(t, strings.Join(args, " "), stdout+stderr)
		if strings.Contains(stdout, "\nFORGED") {
			t.Errorf("%v lets a tool's text start a line:\n%s", args, stdout)
		}
	}
}

// cancel with no server answers --json with an error object, as push and
// pull do.
func TestCancelWithoutServerJSON(t *testing.T) {
	dir := t.TempDir()
	code, stdout, stderr := runEnv(t, nil, "--data", dir, "--json", "cancel", "1")
	var e cliErrorJSON
	if err := json.Unmarshal([]byte(stderr), &e); err != nil || e.Code != "REMOTE_REQUIRED" || code != exit.Usage || stdout != "" {
		t.Errorf("exit %d, stdout %q, stderr %q (%v)", code, stdout, stderr, err)
	}
	if _, _, stderr := runEnv(t, nil, "--data", dir, "cancel", "1"); !strings.HasPrefix(stderr, "onq: cancel requires a remote server") {
		t.Errorf("text: %q", stderr)
	}
}

// logs --follow stops with the reason when the history cannot be read any
// more, instead of looking like a quiet log.
func TestLogsFollowReportsAnUnreadableHistory(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	raw, err := sql.Open("sqlite", filepath.Join(dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	type result struct {
		code   int
		stderr string
	}
	done := make(chan result, 1)
	go func() {
		code, _, stderr := runEnv(t, nil, "--data", dir, "logs", "--follow")
		done <- result{code, stderr}
	}()
	time.Sleep(300 * time.Millisecond) // past the first read
	if _, err := raw.Exec("DROP TABLE events"); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.code != exit.Error || !strings.Contains(r.stderr, "onq: history: ") {
			t.Errorf("exit %d, stderr %q", r.code, r.stderr)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("logs --follow keeps running over a history it cannot read")
	}
}
