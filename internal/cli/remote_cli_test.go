package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

// TestC1LocalOnlyCommandsRefuseRemote verifies C1:
// Every command in specs is sorted (remote, local-only, indifferent), and
// local-only commands refuse with exit 2 without touching local files when
// --url, ONQ_URL, or --profile is in effect.
func TestC1LocalOnlyCommandsRefuseRemote(t *testing.T) {
	// Every command listed in specs must be explicitly classified here.
	classified := map[string]remoteMode{
		"serve":       modeLocalOnly,
		"init":        modeLocalOnly,
		"validate":    modeRemote,
		"list":        modeRemote,
		"run":         modeRemote,
		"runs":        modeRemote, // subcommand "runs prune" is local-only
		"show":        modeRemote,
		"rerun":       modeRemote,
		"cancel":      modeRemote,
		"pause":       modeRemote,
		"resume":      modeRemote,
		"push":        modeRemote,
		"pull":        modeRemote,
		"logs":        modeRemote,
		"tokens":      modeRemote,
		"secrets":     modeRemote, // subcommands "set" and "rm" are local-only
		"users":       modeLocalOnly,
		"mcp":         modeRemote, // subcommand "mcp serve" is local-only
		"agents":      modeRemote,
		"healthcheck": modeRemote,
		"version":     modeIndifferent,
		"help":        modeIndifferent,
	}
	for _, s := range specs {
		if want, ok := classified[s.name]; !ok {
			t.Errorf("command %q in specs is not sorted in TestC1LocalOnlyCommandsRefuseRemote", s.name)
		} else if s.remote != want {
			t.Errorf("command %q has remote mode %d, want %d", s.name, s.remote, want)
		}
	}
	for name := range classified {
		if !isCommand(name) {
			t.Errorf("command %q in test table is not in specs", name)
		}
	}

	// Set up a profile config file for --profile cases.
	cfgHome := t.TempDir()
	profDir := filepath.Join(cfgHome, "onq")
	if err := os.MkdirAll(profDir, 0o700); err != nil {
		t.Fatal(err)
	}
	profYAML := "profiles:\n  prod:\n    url: http://127.0.0.1:18560\n"
	if err := os.WriteFile(filepath.Join(profDir, "config.yaml"), []byte(profYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	data := t.TempDir()
	initTarget := filepath.Join(t.TempDir(), "should-not-exist")

	localOnlyCases := []struct {
		name     string
		args     []string
		wantCmd  string
		stdin    string
		checkDir string
	}{
		{"secrets set", []string{"secrets", "set", "api_key"}, "onq secrets set", "super-secret\n", filepath.Join(data, "secrets")},
		{"secrets rm", []string{"secrets", "rm", "api_key"}, "onq secrets rm", "", filepath.Join(data, "secrets")},
		{"users add", []string{"users", "add", "bob"}, "onq users", "longpassword1\n", filepath.Join(data, "users.yaml")},
		{"users list", []string{"users", "list"}, "onq users", "", filepath.Join(data, "users.yaml")},
		{"users rm", []string{"users", "rm", "bob"}, "onq users", "", filepath.Join(data, "users.yaml")},
		{"users passwd", []string{"users", "passwd", "bob"}, "onq users", "longpassword2\n", filepath.Join(data, "users.yaml")},
		{"users role", []string{"users", "role", "bob", "editor"}, "onq users", "", filepath.Join(data, "users.yaml")},
		{"runs prune", []string{"runs", "prune", "--older-than", "1d"}, "onq runs prune", "", filepath.Join(data, "onq.db")},
		{"init", []string{"init", initTarget}, "onq init", "", initTarget},
		{"serve", []string{"serve"}, "onq serve", "", filepath.Join(data, "onq.db")},
		{"mcp serve", []string{"mcp", "serve"}, "onq mcp serve", "", filepath.Join(data, "onq.db")},
		{"rerun --check", []string{"rerun", "1", "--check"}, "onq rerun --check", "", filepath.Join(data, "onq.db")},
	}

	modes := []struct {
		name      string
		env       map[string]string
		extraArgs []string
		wantHint  string
	}{
		{"ONQ_URL", map[string]string{"ONQ_URL": "http://127.0.0.1:18560", "ONQ_DATA": data}, nil, "ONQ_URL"},
		{"--url", map[string]string{"ONQ_DATA": data}, []string{"--url", "http://127.0.0.1:18560"}, "--url"},
		{"--profile", map[string]string{"XDG_CONFIG_HOME": cfgHome, "ONQ_DATA": data}, []string{"--profile", "prod"}, "--profile"},
	}

	for _, m := range modes {
		for _, tc := range localOnlyCases {
			t.Run(m.name+"/"+tc.name, func(t *testing.T) {
				var outBuf, errBuf bytes.Buffer
				args := append(append([]string{}, m.extraArgs...), tc.args...)
				code := Run(args, Env{
					Stdin:   strings.NewReader(tc.stdin),
					Stdout:  &outBuf,
					Stderr:  &errBuf,
					Getenv:  func(k string) string { return m.env[k] },
					Version: "test",
				})
				if code != exit.Usage {
					t.Errorf("exit %d, want %d (stdout=%q stderr=%q)", code, exit.Usage, outBuf.String(), errBuf.String())
				}
				errStr := errBuf.String()
				if !strings.Contains(errStr, tc.wantCmd) || !strings.Contains(errStr, "works only on the machine OnQ runs on") {
					t.Errorf("stderr %q does not explain that %q is local-only", errStr, tc.wantCmd)
				}
				if !strings.Contains(errStr, m.wantHint) {
					t.Errorf("stderr %q does not mention %q", errStr, m.wantHint)
				}
				if tc.checkDir != "" {
					if _, err := os.Stat(tc.checkDir); err == nil {
						t.Errorf("local path %s was created/touched despite remote refusal", tc.checkDir)
					}
				}
			})
		}
	}

	// Indifferent commands must succeed even with ONQ_URL set.
	for _, cmd := range []string{"version", "help"} {
		t.Run("indifferent/"+cmd, func(t *testing.T) {
			var outBuf, errBuf bytes.Buffer
			code := Run([]string{cmd}, Env{
				Stdout: &outBuf,
				Stderr: &errBuf,
				Getenv: func(k string) string {
					if k == "ONQ_URL" {
						return "http://127.0.0.1:18560"
					}
					return ""
				},
				Version: "1.2.3",
			})
			if code != exit.OK {
				t.Errorf("%s with ONQ_URL: exit %d, want 0 (stderr=%q)", cmd, code, errBuf.String())
			}
		})
	}
}

// TestC4ClientRequiresOnQAPI verifies C4:
// The remote client follows no redirects, requires application/json or
// application/problem+json, never prints an unparsed body, shows problem JSON
// detail sentences, and emits one JSON object on stderr with --json.
func TestC4ClientRequiresOnQAPI(t *testing.T) {
	// 1. HTML server returning 200 text/html (like a wrong URL or auth proxy).
	htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("<!doctype html><html><title>Log in</title></html>"))
	}))
	defer htmlSrv.Close()

	// 2. Redirect server (like v0.2.0 redirecting /api/v1/* to /login).
	redirectFollowed := false
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			redirectFollowed = true
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"runs":[]}`))
			return
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}))
	defer redirSrv.Close()

	// 3. Problem JSON server.
	probSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"type":"https://onq.dev/problems/forbidden","title":"Forbidden","status":403,"code":"FORBIDDEN","detail":"token \"t\" lacks required scope \"edit\""}`))
	}))
	defer probSrv.Close()

	// 4. Malformed JSON server with application/json header.
	badJSONSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`not-valid-json`))
	}))
	defer badJSONSrv.Close()

	runWithURL := func(url string, args ...string) (int, string, string) {
		return runEnv(t, nil, append([]string{"--url", url}, args...)...)
	}

	// HTML server: runs --json must fail with exit 1, empty stdout, and message naming URL, text/html, 200.
	code, stdout, stderr := runWithURL(htmlSrv.URL, "--json", "runs")
	if code != exit.Error {
		t.Errorf("html runs --json: exit %d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("html runs --json printed to stdout: %q", stdout)
	}
	var errObj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stderr)), &errObj); err != nil {
		t.Errorf("html runs --json stderr is not a JSON object: %q (%v)", stderr, err)
	} else {
		detail, _ := errObj["detail"].(string)
		if !strings.Contains(detail, htmlSrv.URL) || !strings.Contains(detail, "text/html") || !strings.Contains(detail, "200") {
			t.Errorf("html runs --json detail %q missing url/text/html/200", detail)
		}
	}

	// HTML server text mode: list must say did not answer as an OnQ 0.3 or later API.
	code, stdout, stderr = runWithURL(htmlSrv.URL, "list")
	if code != exit.Error || stdout != "" {
		t.Errorf("html list: exit %d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "did not answer as an OnQ 0.3 or later API") || !strings.Contains(stderr, "text/html") || !strings.Contains(stderr, "status 200") {
		t.Errorf("html list stderr %q missing expected message", stderr)
	}

	// Redirect server: must NOT follow redirect, exit 1, empty stdout.
	code, stdout, stderr = runWithURL(redirSrv.URL, "runs")
	if code != exit.Error || stdout != "" {
		t.Errorf("redirect runs: exit %d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if redirectFollowed {
		t.Error("client followed redirect to /login")
	}
	if !strings.Contains(stderr, "did not answer as an OnQ 0.3 or later API") || !strings.Contains(stderr, "303") {
		t.Errorf("redirect runs stderr %q missing expected message", stderr)
	}

	// Problem JSON: text mode prints detail sentence; --json prints one JSON object on stderr.
	code, stdout, stderr = runWithURL(probSrv.URL, "list")
	if code != exit.Error || stdout != "" {
		t.Errorf("problem list: exit %d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, `token "t" lacks required scope "edit"`) {
		t.Errorf("problem list stderr %q missing detail sentence", stderr)
	}

	code, stdout, stderr = runWithURL(probSrv.URL, "--json", "list")
	if code != exit.Error || stdout != "" {
		t.Errorf("problem list --json: exit %d stdout=%q stderr=%q", code, stdout, stderr)
	}
	errObj = nil
	if err := json.Unmarshal([]byte(strings.TrimSpace(stderr)), &errObj); err != nil {
		t.Errorf("problem list --json stderr is not a JSON object: %q (%v)", stderr, err)
	} else if d, _ := errObj["detail"].(string); !strings.Contains(d, `lacks required scope "edit"`) {
		t.Errorf("problem list --json detail %q missing detail", d)
	}

	// Malformed JSON: must never print unparsed body to stdout.
	code, stdout, stderr = runWithURL(badJSONSrv.URL, "--json", "runs")
	if code != exit.Error || stdout != "" {
		t.Errorf("bad json runs --json: exit %d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// startTestAPIServer starts an httptest.Server backed by an OnQ API handler
// over a real data folder with one admin token.
func startTestAPIServer(t *testing.T, dataDir string, sec secrets.Map, mcpServers map[string]config.MCPServer, agents map[string]config.Agent) (baseURL, adminToken string, cleanup func()) {
	t.Helper()
	return startScopedAPIServer(t, dataDir, sec, mcpServers, agents, tokens.CreateOptions{Name: "test-admin", Scopes: []tokens.Scope{tokens.ScopeAdmin}})
}

func startScopedAPIServer(t *testing.T, dataDir string, sec secrets.Map, mcpServers map[string]config.MCPServer, agents map[string]config.Agent, token tokens.CreateOptions) (string, string, func()) {
	t.Helper()
	wfDir := filepath.Join(dataDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db, Secrets: sec})
	svc.Start()
	files := wfiles.New(wfiles.Options{
		Dir:     wfDir,
		Secrets: func() (secrets.Store, error) { return sec, nil },
	})
	tokLive, err := tokens.OpenLive(filepath.Join(dataDir, tokens.FileName))
	if err != nil {
		svc.Stop(2 * time.Second)
		db.Close()
		t.Fatal(err)
	}
	var plain string
	_, err = tokLive.Update(func(s *tokens.Set) error {
		_, plain, err = s.Add(token)
		return err
	})
	if err != nil {
		svc.Stop(2 * time.Second)
		db.Close()
		t.Fatal(err)
	}
	apiH := api.New(api.Options{
		Version:    "0.3.0-test",
		DB:         db,
		Service:    svc,
		Files:      files,
		MCPServers: mcpServers,
		Agents:     agents,
		Tokens:     tokLive,
		Auth:       &tokens.Authenticator{Live: tokLive},
	})
	ts := httptest.NewServer(apiH)
	return ts.URL, plain, func() {
		ts.Close()
		svc.Stop(2 * time.Second)
		db.Close()
	}
}

func jsonKeys(t *testing.T, raw string) []string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("expected JSON object, got %q: %v", raw, err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func firstElementKeys(t *testing.T, raw, field string) []string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("expected JSON object, got %q: %v", raw, err)
	}
	arr, ok := m[field].([]any)
	if !ok || len(arr) == 0 {
		t.Fatalf("expected non-empty array at %q in %q", field, raw)
	}
	elem, ok := arr[0].(map[string]any)
	if !ok {
		t.Fatalf("expected object element in %q: %q", field, raw)
	}
	keys := make([]string, 0, len(elem))
	for k := range elem {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// TestC5LocalAndRemoteShapesMatch verifies C5:
// --json produces the same object keys local and remote for list, runs, show,
// run, rerun, validate, logs, secrets list, mcp list, and agents list, and text
// output uses the same columns and words ("ok", not "valid").
func TestC5LocalAndRemoteShapesMatch(t *testing.T) {
	dataDir := t.TempDir()
	wfDir := filepath.Join(dataDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wfYAML := `name: Shape Check
on:
  webhook:
    path: /hooks/shape
steps:
  - name: greet
    command:
      argv: [echo, hi]
`
	if err := os.WriteFile(filepath.Join(wfDir, "shape.yaml"), []byte(wfYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `mcp_servers:
  demo:
    url: http://127.0.0.1:18579/mcp
agents:
  bot:
    url: http://127.0.0.1:11434/v1
    model: llama3.2
`
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	sec := secrets.Map{"demo_key": "secret-val-123"}
	mcpSrvs := map[string]config.MCPServer{"demo": {URL: "http://127.0.0.1:18579/mcp"}}
	agents := map[string]config.Agent{"bot": {URL: "http://127.0.0.1:11434/v1", Model: "llama3.2"}}

	baseURL, tok, stop := startTestAPIServer(t, dataDir, sec, mcpSrvs, agents)
	defer stop()

	runLocal := func(args ...string) (int, string, string) {
		return runEnv(t, map[string]string{"ONQ_SECRET_DEMO_KEY": "secret-val-123"}, append([]string{"--data", dataDir}, args...)...)
	}
	runRemote := func(args ...string) (int, string, string) {
		return runEnv(t, map[string]string{"ONQ_TOKEN": tok}, append([]string{"--url", baseURL}, args...)...)
	}

	// First run locally and remotely so runs/show/rerun/logs have data.
	lc, lRun, le := runLocal("run", "shape", "--json")
	if lc != exit.OK {
		t.Fatalf("local run: code=%d err=%s", lc, le)
	}
	rc, rRun, re := runRemote("run", "shape", "--json")
	if rc != exit.OK {
		t.Fatalf("remote run: code=%d err=%s", rc, re)
	}
	if !reflect.DeepEqual(jsonKeys(t, lRun), jsonKeys(t, rRun)) {
		t.Errorf("run --json keys differ:\n  local:  %v\n  remote: %v", jsonKeys(t, lRun), jsonKeys(t, rRun))
	}
	if !reflect.DeepEqual(firstElementKeys(t, lRun, "steps"), firstElementKeys(t, rRun, "steps")) {
		t.Errorf("run --json step keys differ:\n  local:  %v\n  remote: %v", firstElementKeys(t, lRun, "steps"), firstElementKeys(t, rRun, "steps"))
	}

	// rerun
	lc, lRerun, le := runLocal("rerun", "1", "--all", "--json")
	if lc != exit.OK {
		t.Fatalf("local rerun: code=%d err=%s", lc, le)
	}
	rc, rRerun, re := runRemote("rerun", "1", "--all", "--json")
	if rc != exit.OK {
		t.Fatalf("remote rerun: code=%d err=%s", rc, re)
	}
	if !reflect.DeepEqual(jsonKeys(t, lRerun), jsonKeys(t, rRerun)) {
		t.Errorf("rerun --json keys differ:\n  local:  %v\n  remote: %v", jsonKeys(t, lRerun), jsonKeys(t, rRerun))
	}

	// Compare all other commands: list, runs, show, validate, logs, secrets list, mcp list, agents list.
	cmds := []struct {
		name      string
		args      []string
		listField string // if non-empty, also compare first element keys
	}{
		{"list", []string{"list", "--json"}, "workflows"},
		{"runs", []string{"runs", "--json"}, "runs"},
		{"show", []string{"show", "1", "--json"}, "steps"},
		{"validate-one", []string{"validate", "shape", "--json"}, ""},
		{"validate-all", []string{"validate", "--json"}, ""},
		{"logs", []string{"logs", "--json"}, "events"},
		{"secrets-list", []string{"secrets", "list", "--json"}, ""},
		{"mcp-list", []string{"mcp", "list", "--json"}, "servers"},
		{"agents-list", []string{"agents", "list", "--json"}, "agents"},
	}
	for _, tc := range cmds {
		t.Run(tc.name, func(t *testing.T) {
			lc, lo, le := runLocal(tc.args...)
			rc, ro, re := runRemote(tc.args...)
			if lc != exit.OK || rc != exit.OK {
				t.Fatalf("exit codes local=%d (%s) remote=%d (%s)", lc, le, rc, re)
			}
			lk, rk := jsonKeys(t, lo), jsonKeys(t, ro)
			if !reflect.DeepEqual(lk, rk) {
				t.Errorf("%s top-level keys differ:\n  local:  %v\n  remote: %v", tc.name, lk, rk)
			}
			if tc.listField != "" {
				lek, rek := firstElementKeys(t, lo, tc.listField), firstElementKeys(t, ro, tc.listField)
				if !reflect.DeepEqual(lek, rek) {
					t.Errorf("%s[%s][0] keys differ:\n  local:  %v\n  remote: %v", tc.name, tc.listField, lek, rek)
				}
			}
		})
	}

	// Check text output conventions: validate says "ok" (not "valid"), list/runs/agents headers match.
	_, lValTxt, _ := runLocal("validate", "shape")
	_, rValTxt, _ := runRemote("validate", "shape")
	if !strings.Contains(rValTxt, ": ok") || strings.Contains(rValTxt, ": valid") {
		t.Errorf("remote validate text = %q (local=%q), want ': ok'", rValTxt, lValTxt)
	}
	_, lListTxt, _ := runLocal("list")
	_, rListTxt, _ := runRemote("list")
	if strings.Split(lListTxt, "\n")[0] != strings.Split(rListTxt, "\n")[0] {
		t.Errorf("list header differs:\n  local:  %q\n  remote: %q", strings.Split(lListTxt, "\n")[0], strings.Split(rListTxt, "\n")[0])
	}
	_, lRunsTxt, _ := runLocal("runs")
	_, rRunsTxt, _ := runRemote("runs")
	if strings.Fields(strings.Split(lRunsTxt, "\n")[0])[0] != strings.Fields(strings.Split(rRunsTxt, "\n")[0])[0] ||
		!reflect.DeepEqual(strings.Fields(strings.Split(lRunsTxt, "\n")[0]), strings.Fields(strings.Split(rRunsTxt, "\n")[0])) {
		t.Errorf("runs header differs:\n  local:  %q\n  remote: %q", strings.Split(lRunsTxt, "\n")[0], strings.Split(rRunsTxt, "\n")[0])
	}
	_, lAgTxt, _ := runLocal("agents", "list")
	_, rAgTxt, _ := runRemote("agents", "list")
	if !reflect.DeepEqual(strings.Fields(strings.Split(lAgTxt, "\n")[0]), strings.Fields(strings.Split(rAgTxt, "\n")[0])) {
		t.Errorf("agents list header differs:\n  local:  %q\n  remote: %q", strings.Split(lAgTxt, "\n")[0], strings.Split(rAgTxt, "\n")[0])
	}
}

// TestC2RemoteRunWaitAndTimeouts verifies C2:
//   - --no-wait prints the run id and exits 0 immediately.
//   - --timeout prints "run <id> is still running: onq show <id>" and does NOT
//     exit 5 when the run is still running.
//   - A network error after the run id is known names the run id.
//   - A finished failed run exits 5.
func TestC2RemoteRunWaitAndTimeouts(t *testing.T) {
	dataDir := t.TempDir()
	wfDir := filepath.Join(dataDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	slowYAML := `name: Slow
on:
  webhook:
    path: /hooks/slow
steps:
  - name: nap
    command:
      argv: [sh, -c, "sleep 1.5; echo done"]
`
	if err := os.WriteFile(filepath.Join(wfDir, "slow.yaml"), []byte(slowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	baseURL, tok, stop := startTestAPIServer(t, dataDir, secrets.Map{}, nil, nil)
	defer stop()

	runRemote := func(url string, args ...string) (int, string, string) {
		return runEnv(t, map[string]string{"ONQ_TOKEN": tok}, append([]string{"--url", url}, args...)...)
	}

	// 1. --no-wait returns at once with exit 0 and prints the run id.
	start := time.Now()
	code, stdout, stderr := runRemote(baseURL, "run", "slow", "--no-wait")
	elapsed := time.Since(start)
	if code != exit.OK {
		t.Fatalf("--no-wait: exit %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if elapsed > 1*time.Second {
		t.Errorf("--no-wait took %v, expected immediate return", elapsed)
	}
	if !strings.Contains(stdout, "run 1") || !strings.Contains(stdout, "onq show 1") {
		t.Errorf("--no-wait stdout %q missing run id / show hint", stdout)
	}

	// 2. --timeout shorter than the run: does NOT exit 5, prints still-running message with id.
	code, stdout, stderr = runRemote(baseURL, "run", "slow", "--timeout", "250ms")
	if code == exit.RunFailed || code == exit.OK {
		t.Errorf("--timeout while running: exit %d, want non-zero non-5 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "is still running: onq show ") {
		t.Errorf("--timeout stdout %q missing 'is still running: onq show <id>'", stdout)
	}

	// 3. rerun --no-wait also works.
	code, stdout, stderr = runRemote(baseURL, "rerun", "1", "--all", "--no-wait")
	if code != exit.OK {
		t.Fatalf("rerun --no-wait: exit %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "onq show ") {
		t.Errorf("rerun --no-wait stdout %q missing show hint", stdout)
	}

	// 4. Network error after run id is known names the run id.
	origInit, origMax, origAttempts := sseReconnectInitial, sseReconnectMaxDelay, sseReconnectMaxAttempts
	sseReconnectInitial = 10 * time.Millisecond
	sseReconnectMaxDelay = 20 * time.Millisecond
	sseReconnectMaxAttempts = 2
	defer func() {
		sseReconnectInitial, sseReconnectMaxDelay, sseReconnectMaxAttempts = origInit, origMax, origAttempts
	}()
	var dropSrv *httptest.Server
	dropSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"run_id":77,"workflow":"slow","status":"running"}`))
			return
		}
		// Close connection abruptly on poll.
		hj, ok := w.(http.Hijacker)
		if ok {
			if conn, _, err := hj.Hijack(); err == nil {
				conn.Close()
				return
			}
		}
		dropSrv.CloseClientConnections()
	}))
	defer dropSrv.Close()

	code, stdout, stderr = runRemote(dropSrv.URL, "run", "slow", "--timeout", "2s")
	if code != exit.Error {
		t.Errorf("drop after id: exit %d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "77") {
		t.Errorf("drop after id stderr %q does not name run id 77", stderr)
	}
}

func pullServer(t *testing.T, text string) (string, map[string]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"slug": "hello", "text": text})
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	return dir, map[string]string{"ONQ_DATA": dir, "ONQ_URL": srv.URL}
}

func TestPullValidatesBeforeWriting(t *testing.T) {
	for _, tc := range []struct{ name, text, problem string }{
		{"malformed", "name: [broken\n", "not valid YAML"},
		{"unknown field", "unexpected: true\n" + string(sampleWorkflow), "unknown key"},
		{"bad step with missing secret", "name: W\non:\n  webhook: {path: /hooks/w, secret: missing}\nsteps: []\n", "at least one step"},
		{"valid", string(sampleWorkflow), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, env := pullServer(t, tc.text)
			for _, dest := range []string{"default", "out", "force"} {
				t.Run(dest, func(t *testing.T) {
					path := filepath.Join(dir, "workflows", "hello.yaml")
					args := []string{"pull", "hello"}
					if dest != "default" {
						path = filepath.Join(dir, dest+".yaml")
						args = append(args, "--out", path)
					}
					if dest == "force" {
						args = append(args, "--force")
						for _, f := range []string{path, sidecarPath(path)} {
							if err := os.WriteFile(f, []byte("original"), 0o600); err != nil {
								t.Fatal(err)
							}
						}
					}
					code, _, stderr := runEnv(t, env, args...)
					if tc.problem != "" {
						if code != exit.Invalid || !strings.Contains(stderr, tc.problem) || !strings.Contains(stderr, filepath.Base(path)) {
							t.Errorf("exit %d, stderr %q, want validation error %q", code, stderr, tc.problem)
						}
						for _, f := range []string{path, sidecarPath(path)} {
							got, err := os.ReadFile(f)
							if dest == "force" {
								if err != nil || string(got) != "original" {
									t.Errorf("changed %s", f)
								}
							} else if !os.IsNotExist(err) {
								t.Errorf("want no %s, got %v", f, err)
							}
						}
						return
					}
					got, err := os.ReadFile(path)
					sc, ok := readSidecar(path)
					if code != exit.OK || err != nil || string(got) != wfiles.SetEnabled(tc.text, false) || !ok || sc.Slug != "hello" || sc.Hash != sha256Hex([]byte(tc.text)) {
						t.Errorf("exit %d, stderr %q, file error %v, sidecar %+v", code, stderr, err, sc)
					}
				})
			}
		})
	}
}

func TestPullWarnsAboutLocalReferences(t *testing.T) {
	const src = `name: Remote
on:
  webhook:
    path: /hooks/hello
    secret: hook_key
steps:
  - name: ask
    agent:
      use: helper
      prompt: "${secrets.message}"
on_failure:
  - name: alert
    mcp:
      server: alerts
      tool: send
`
	dir, env := pullServer(t, src)
	path := filepath.Join(dir, "copy.yaml")
	code, stdout, stderr := runEnv(t, env, "pull", "hello", "--out", path, "--json")
	if code != exit.OK || !json.Valid([]byte(stdout)) {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	for _, want := range []string{"warning", "hook_key", "message", "helper", "alerts"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("missing %q in %q", want, stderr)
		}
	}
	got, err := os.ReadFile(path)
	sc, ok := readSidecar(path)
	if err != nil || string(got) != wfiles.SetEnabled(src, false) || !ok || sc.Hash != sha256Hex([]byte(src)) {
		t.Errorf("workflow or sidecar missing or changed: %v, %+v", err, sc)
	}
	// Local validation still requires those references.
	if code, _, _ := runEnv(t, nil, "--data", dir, "validate", path); code != exit.Invalid {
		t.Errorf("validate exit %d, want 4", code)
	}

	env["ONQ_SECRET_HOOK_KEY"] = "local-hook-value"
	env["ONQ_SECRET_MESSAGE"] = "local-message-value"
	cfg := "agents:\n  helper:\n    command: [helper]\nmcp_servers:\n  alerts:\n    command: [alerts]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runEnv(t, env, "pull", "hello"); code != exit.OK || stderr != "" {
		t.Errorf("configured pull: exit %d, stderr %q", code, stderr)
	}
}

func TestPullRejectsUnsafeSlugBeforeRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request: %s", r.URL)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	env := map[string]string{"ONQ_DATA": t.TempDir(), "ONQ_URL": srv.URL}
	for _, slug := range []string{
		"", "/", "\\", "../outside", "dir/work", "dir\\work", "..", "a..b", ".hidden", "/absolute", strings.Repeat("a", 129),
		"a\x1bb", "a\nb", "a\tb", "a\x7fb", "a\u0085b", "a\u202eb", "a\u200bb", "a\ufeffb", "a\u2066b",
		"C:", "C:x", "file:part", "name ", "name.", "CON", "nul", "com1", "aux.txt", "PrN", "Nul .txt",
		"com9.file", "Lpt1", "LPT9.log", "com¹", "lpt².txt", "COM³", "ConIn$", "conout$.txt",
	} {
		if code, _, stderr := runEnv(t, env, "pull", slug); code != exit.Usage || !strings.Contains(stderr, "slug") {
			t.Errorf("pull %q: exit %d, stderr %q", slug, code, stderr)
		}
	}
}

func TestPullExistingNames(t *testing.T) {
	dir, env := pullServer(t, string(sampleWorkflow))
	for _, slug := range []string{"Old Name", "auxiliary", "com10", "lpt1a", "a.b", "café"} {
		if code, _, stderr := runEnv(t, env, "pull", slug); code != exit.OK {
			t.Errorf("pull %q: exit %d, stderr %q", slug, code, stderr)
		}
		if _, err := os.Stat(filepath.Join(dir, "workflows", slug+".yaml")); err != nil {
			t.Error(err)
		}
	}
}

// The names Windows refuses in a file are refused for the default
// destination before any request, and still work with --out.
func TestPullRefusesWindowsCharacters(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"text": string(sampleWorkflow)})
	}))
	defer srv.Close()
	dir := t.TempDir()
	env := map[string]string{"ONQ_DATA": dir, "ONQ_URL": srv.URL}
	for i, c := range []string{"?", "*", "<", ">", "|", `"`} {
		slug := "a" + c + "b"
		requests = 0
		if code, _, stderr := runEnv(t, env, "pull", slug, "--force"); code != exit.Usage || !strings.Contains(stderr, "--out") || requests != 0 {
			t.Errorf("pull %q: exit %d, %d requests, stderr %q", slug, code, requests, stderr)
		}
		if _, err := os.Stat(filepath.Join(dir, "workflows")); !os.IsNotExist(err) {
			t.Errorf("pull %q made the workflows folder: %v", slug, err)
		}
		path := filepath.Join(dir, strconv.Itoa(i)+".yaml")
		code, _, stderr := runEnv(t, env, "pull", slug, "--out", path)
		if sc, _ := readSidecar(path); code != exit.OK || sc.Slug != slug {
			t.Errorf("pull %q --out: exit %d, stderr %q, sidecar %+v", slug, code, stderr, sc)
		}
		// Windows itself agrees that no file can have the name.
		if runtime.GOOS == "windows" {
			if err := os.WriteFile(filepath.Join(dir, slug+".yaml"), nil, 0o600); err == nil {
				t.Errorf("Windows wrote a file named %q", slug+".yaml")
			}
		}
	}
}

// Two slugs whose files are one file on this disk: the second pull changes
// nothing. Links stand in for a disk that ignores case or Unicode form, and
// on such a disk (macOS, Windows) the names themselves do.
func TestPullKeepsOtherWorkflowsFile(t *testing.T) {
	names := [][2]string{{"hello", "Hello"}, {"caf\u00e9", "cafe\u0301"}}
	for _, linked := range []bool{true, false} {
		for _, n := range names {
			t.Run(fmt.Sprintf("linked=%v/%+q", linked, n[0]), func(t *testing.T) {
				first, second := n[0], n[1]
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					text := string(sampleWorkflow)
					if strings.HasSuffix(r.URL.Path, "/"+second) {
						text += "# another workflow\n"
					}
					json.NewEncoder(w).Encode(map[string]string{"text": text})
				}))
				defer srv.Close()
				dir := t.TempDir()
				env := map[string]string{"ONQ_DATA": dir, "ONQ_URL": srv.URL}
				path := func(slug string) string { return filepath.Join(dir, "workflows", slug+".yaml") }
				if code, _, stderr := runEnv(t, env, "pull", first); code != exit.OK {
					t.Fatalf("first pull: exit %d, %s", code, stderr)
				}
				_, err := os.Stat(path(second))
				if same := err == nil; linked == same {
					t.Skipf("this disk takes %+q and %+q for one name: %v", first, second, same)
				}
				if linked {
					for _, l := range [][2]string{{path(first), path(second)}, {sidecarPath(path(first)), sidecarPath(path(second))}} {
						if err := os.Link(l[0], l[1]); err != nil {
							t.Skip(err)
						}
					}
				}
				before, _ := os.ReadFile(path(second))
				side, _ := os.ReadFile(sidecarPath(path(second)))
				code, _, stderr := runEnv(t, env, "pull", second)
				if code != exit.Error || !strings.Contains(stderr, "--out") || !strings.Contains(stderr, first) {
					t.Errorf("second pull: exit %d, stderr %q", code, stderr)
				}
				after, _ := os.ReadFile(path(second))
				sideAfter, _ := os.ReadFile(sidecarPath(path(second)))
				if string(before) != string(after) || string(side) != string(sideAfter) || len(side) == 0 {
					t.Errorf("the second pull changed the first workflow or its sync file: %s", sideAfter)
				}
				if code, _, stderr := runEnv(t, env, "pull", first); code != exit.OK {
					t.Errorf("pulling %+q again: exit %d, %s", first, code, stderr)
				}
				if code, _, stderr := runEnv(t, env, "pull", second, "--out", filepath.Join(dir, "other.yaml")); code != exit.OK {
					t.Errorf("--out: exit %d, %s", code, stderr)
				}
				if code, _, stderr := runEnv(t, env, "pull", second, "--force"); code != exit.OK {
					t.Errorf("--force: exit %d, %s", code, stderr)
				}
				if sc, _ := readSidecar(path(second)); sc.Slug != second {
					t.Errorf("after --force the sync file names %+q", sc.Slug)
				}
			})
		}
	}
}

// A sync file whose workflow is gone holds nothing to protect.
func TestPullOverStaleSyncFile(t *testing.T) {
	dir, env := pullServer(t, string(sampleWorkflow))
	path := filepath.Join(dir, "workflows", "hello.yaml")
	if err := writeSidecar(path, syncSidecar{Slug: "Hello", Hash: "x"}); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runEnv(t, env, "pull", "hello"); code != exit.OK {
		t.Errorf("exit %d, %s", code, stderr)
	}
}

func TestPullRollbackNamesBackup(t *testing.T) {
	dir := t.TempDir()
	stage, err := os.MkdirTemp(dir, ".onq-pull-*")
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(stage, "previous")
	if err := os.WriteFile(backup, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restorePullSidecar(backup, dir); err == nil || !strings.Contains(err.Error(), "The original is at "+backup) {
		t.Errorf("missing recovery path in %v", err)
	}
	if got, err := os.ReadFile(backup); err != nil || string(got) != "original" {
		t.Errorf("backup %q, %v", got, err)
	}
}

func TestPullWriteFailureLeavesBothFilesAlone(t *testing.T) {
	for _, blocked := range []string{"workflow", "sidecar"} {
		for _, exists := range []bool{false, true} {
			t.Run(blocked+"/existing="+strconv.FormatBool(exists), func(t *testing.T) {
				dir, env := pullServer(t, string(sampleWorkflow))
				path := filepath.Join(dir, "hello.yaml")
				bad, other := path, sidecarPath(path)
				if blocked == "sidecar" {
					bad, other = other, bad
				}
				if err := os.Mkdir(bad, 0o755); err != nil {
					t.Fatal(err)
				}
				wantFiles := 1
				if exists {
					wantFiles++
					if err := os.WriteFile(other, []byte("original"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if code, _, stderr := runEnv(t, env, "pull", "hello", "--out", path, "--force"); code != exit.Error {
					t.Errorf("exit %d, stderr %q", code, stderr)
				}
				got, err := os.ReadFile(other)
				if exists && (err != nil || string(got) != "original") || !exists && !os.IsNotExist(err) {
					t.Errorf("changed %s: %q, %v", other, got, err)
				}
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != wantFiles {
					t.Errorf("unexpected files: %v, %v", entries, err)
				}
			})
		}
	}
}

// TestC3PushPullGuards verifies C3:
// - pull writes atomically and records a sidecar ignored by validate/serve.
// - pull refuses to overwrite local edits without --force, succeeds with --force.
// - push with sidecar sends If-Match and refuses on 412 when remote changed.
// - push without sidecar creates new slug, refuses existing slug without --force.
// - push --force overwrites and updates the sidecar.
func TestC3PushPullGuards(t *testing.T) {
	srvDir := t.TempDir()
	wfDir := filepath.Join(srvDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	v1 := `name: Alpha v1
on:
  webhook:
    path: /hooks/alpha
steps:
  - name: say
    command:
      argv: [echo, v1]
`
	if err := os.WriteFile(filepath.Join(wfDir, "alpha.yaml"), []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	baseURL, tok, stop := startTestAPIServer(t, srvDir, secrets.Map{}, nil, nil)
	defer stop()

	localData := t.TempDir()
	localWFDir := filepath.Join(localData, "workflows")
	if err := os.MkdirAll(localWFDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localAlpha := filepath.Join(localWFDir, "alpha.yaml")

	runRemote := func(args ...string) (int, string, string) {
		return runEnv(t, map[string]string{"ONQ_TOKEN": tok, "ONQ_DATA": localData}, append([]string{"--url", baseURL}, args...)...)
	}

	// 1. Initial pull into a local data folder's workflows/ dir.
	code, _, stderr := runRemote("pull", "alpha")
	if code != exit.OK {
		t.Fatalf("initial pull: code=%d stderr=%s", code, stderr)
	}

	// Prove local data folder holding the sidecar still validates and lists cleanly.
	var vo, ve bytes.Buffer
	if vc := Run([]string{"--data", localData, "validate"}, Env{Stdout: &vo, Stderr: &ve, Getenv: func(string) string { return "" }, Version: "test"}); vc != exit.OK {
		t.Fatalf("local validate with sidecar failed: code=%d out=%s err=%s", vc, vo.String(), ve.String())
	}

	// 2. Edit local file -> pull without --force must refuse and keep local edit.
	edited := strings.ReplaceAll(v1, "v1", "local-edit")
	if err := os.WriteFile(localAlpha, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runRemote("pull", "alpha")
	if code == exit.OK {
		t.Fatalf("pull over local edit succeeded without --force")
	}
	if !strings.Contains(stderr, "--force") {
		t.Errorf("pull refusal stderr %q should mention --force", stderr)
	}
	gotLocal, _ := os.ReadFile(localAlpha)
	if string(gotLocal) != edited {
		t.Errorf("local edit was overwritten on refused pull")
	}

	// 3. Push with matching sidecar succeeds and updates sidecar.
	code, _, stderr = runRemote("push", localAlpha)
	if code != exit.OK {
		t.Fatalf("push after pull: code=%d stderr=%s", code, stderr)
	}

	// 4. Simulate someone else modifying remote alpha -> stale push must get 412 and refuse.
	vRemote := strings.ReplaceAll(v1, "v1", "remote-edit")
	otherFile := filepath.Join(t.TempDir(), "other.yaml")
	if err := os.WriteFile(otherFile, []byte(vRemote), 0o644); err != nil {
		t.Fatal(err)
	}
	// First: pushing otherFile (no sidecar) to existing slug "alpha" without --force must refuse.
	code, _, stderr = runRemote("push", otherFile, "--slug", "alpha")
	if code == exit.OK {
		t.Fatalf("push without sidecar to existing slug succeeded without --force")
	}
	if !strings.Contains(stderr, "--force") {
		t.Errorf("push no-sidecar refusal stderr %q should mention --force", stderr)
	}
	// With --force it overwrites remote.
	code, _, stderr = runRemote("push", otherFile, "--slug", "alpha", "--force")
	if code != exit.OK {
		t.Fatalf("push --force: code=%d stderr=%s", code, stderr)
	}

	// Now localAlpha's sidecar is stale -> push without --force must fail with conflict message.
	localEdit2 := strings.ReplaceAll(v1, "v1", "stale-local")
	if err := os.WriteFile(localAlpha, []byte(localEdit2), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runRemote("push", localAlpha)
	if code == exit.OK {
		t.Fatalf("stale push succeeded without --force")
	}
	if !strings.Contains(strings.ToLower(stderr), "changed") {
		t.Errorf("stale push stderr %q should say remote changed", stderr)
	}

	// 5. Push without sidecar to a brand-new slug creates it.
	newFile := filepath.Join(t.TempDir(), "beta.yaml")
	betaYAML := strings.ReplaceAll(v1, "/hooks/alpha", "/hooks/beta")
	if err := os.WriteFile(newFile, []byte(betaYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runRemote("push", newFile)
	if code != exit.OK {
		t.Fatalf("push new slug without sidecar: code=%d stderr=%s", code, stderr)
	}

	// 6. pull --force overwrites local edits.
	code, _, stderr = runRemote("pull", "alpha", "--force")
	if code != exit.OK {
		t.Fatalf("pull --force: code=%d stderr=%s", code, stderr)
	}
	gotAfterForce, _ := os.ReadFile(localAlpha)
	if string(gotAfterForce) != wfiles.SetEnabled(vRemote, false) {
		t.Errorf("pull --force did not overwrite with remote content")
	}
}

// TestC6LogsNewestAndFollowReconnect verifies C6:
//   - Without --after, logs shows the newest N events in ascending order (local and remote)
//     and prints a closing hint on stderr when older events exist.
//   - --follow reconnects with Last-Event-ID when the stream drops, prints one line
//     on stderr on drop and reconnect, and exits 1 when it gives up or gets 401/403.
func TestC6LogsNewestAndFollowReconnect(t *testing.T) {
	dataDir := t.TempDir()
	wfDir := filepath.Join(dataDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 75; i++ {
		if _, err := db.AppendEvent("run.finished", "alpha", int64(i), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	baseURL, tok, stop := startTestAPIServer(t, dataDir, secrets.Map{}, nil, nil)
	defer stop()

	checkNewest := func(name string, args ...string) {
		t.Helper()
		code, o, e := runEnv(t, map[string]string{"ONQ_TOKEN": tok}, args...)
		if code != exit.OK {
			t.Fatalf("%s: exit %d, stderr=%q", name, code, e)
		}
		var parsed struct {
			Events []store.Event `json:"events"`
		}
		if err := json.Unmarshal([]byte(o), &parsed); err != nil {
			t.Fatalf("%s: bad json %q: %v", name, o, err)
		}
		if len(parsed.Events) != 10 {
			t.Fatalf("%s: got %d events, want 10", name, len(parsed.Events))
		}
		if parsed.Events[0].Seq != 66 || parsed.Events[9].Seq != 75 {
			t.Errorf("%s: got seq range %d..%d, want 66..75 (newest 10 ascending)", name, parsed.Events[0].Seq, parsed.Events[9].Seq)
		}
		if !strings.Contains(strings.ToLower(e), "older") {
			t.Errorf("%s: stderr %q missing closing hint about older events", name, e)
		}
	}

	checkNewest("local", "--data", dataDir, "logs", "--limit", "10", "--json")
	checkNewest("remote", "--url", baseURL, "logs", "--limit", "10", "--json")

	// Test --follow reconnect with Last-Event-ID and 401 refusal.
	origInit, origMax, origAttempts := sseReconnectInitial, sseReconnectMaxDelay, sseReconnectMaxAttempts
	sseReconnectInitial = 10 * time.Millisecond
	sseReconnectMaxDelay = 20 * time.Millisecond
	sseReconnectMaxAttempts = 2
	defer func() {
		sseReconnectInitial, sseReconnectMaxDelay, sseReconnectMaxAttempts = origInit, origMax, origAttempts
	}()
	var lastIDs []string
	connCount := 0
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer bad" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"status":401,"code":"UNAUTHORIZED","detail":"invalid or expired token"}`))
			return
		}
		connCount++
		lastIDs = append(lastIDs, r.Header.Get("Last-Event-ID"))
		fl, _ := w.(http.Flusher)
		switch connCount {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("id: 10\nevent: run.started\ndata: {\"seq\":10,\"type\":\"run.started\",\"workflow\":\"a\",\"run_id\":1,\"created_at\":\"2026-12-21T00:00:00Z\"}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			// Drop connection abruptly (EOF).
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("id: 11\nevent: run.finished\ndata: {\"seq\":11,\"type\":\"run.finished\",\"workflow\":\"a\",\"run_id\":1,\"created_at\":\"2026-12-21T00:00:01Z\"}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			// Drop again, and subsequent attempts fail with 503 until client gives up.
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"status":503,"detail":"server restarting"}`))
		}
	}))
	defer sseSrv.Close()

	// 401 refusal exits 1 immediately with a sentence on stderr.
	var o401, e401 bytes.Buffer
	code := Run([]string{"--url", sseSrv.URL, "logs", "--follow", "--after", "1"}, Env{
		Stdout: &o401,
		Stderr: &e401,
		Getenv: func(k string) string {
			if k == "ONQ_TOKEN" {
				return "bad"
			}
			return ""
		},
		Version: "test",
	})
	if code != exit.Error || !strings.Contains(e401.String(), "invalid or expired token") {
		t.Errorf("401 follow: code=%d stderr=%q", code, e401.String())
	}

	// Reconnect test: receives seq 10, drops, reconnects with Last-Event-ID: 10, receives seq 11, then gives up with exit 1.
	var oF, eF bytes.Buffer
	code = Run([]string{"--url", sseSrv.URL, "logs", "--follow", "--after", "9"}, Env{
		Stdout: &oF,
		Stderr: &eF,
		Getenv: func(k string) string {
			if k == "ONQ_TOKEN" {
				return "good"
			}
			return ""
		},
		Version: "test",
	})
	if code != exit.Error {
		t.Errorf("follow give-up: code=%d, want 1 (stdout=%q stderr=%q)", code, oF.String(), eF.String())
	}
	if !strings.Contains(oF.String(), "#10") || !strings.Contains(oF.String(), "#11") {
		t.Errorf("follow stdout %q missing events #10 and #11", oF.String())
	}
	if len(lastIDs) < 2 || lastIDs[1] != "10" {
		t.Errorf("reconnect Last-Event-ID headers = %v, want second request to send '10'", lastIDs)
	}
	if !strings.Contains(eF.String(), "disconnected") || !strings.Contains(eF.String(), "reconnected") {
		t.Errorf("follow stderr %q missing disconnect/reconnect lines", eF.String())
	}
}

// TestC7HelpExpires verifies C7:
//   - onq <command> --help and -h exit 0 for every command in specs.
//   - local-only and indifferent commands do not list remote flags in their help.
//   - help never prints (default "...") taken from the caller's environment/flags.
//   - tokens create --expires <past> is refused.
func TestC7HelpExpires(t *testing.T) {
	// 1. Every command --help and -h exits 0, hides remote flags if local-only/indifferent,
	// and leaks no caller env values into (default "...").
	env := map[string]string{
		"ONQ_URL":  "http://secret-env-host.invalid:9999",
		"ONQ_DATA": "/secret-env-data-dir",
	}
	for _, s := range specs {
		for _, flagName := range []string{"--help", "-h"} {
			t.Run("help/"+s.name+"/"+flagName, func(t *testing.T) {
				var o, e bytes.Buffer
				code := Run([]string{s.name, flagName}, Env{
					Stdout:  &o,
					Stderr:  &e,
					Getenv:  func(k string) string { return env[k] },
					Version: "1.2.3",
				})
				if code != exit.OK {
					t.Errorf("%s %s: exit %d, want 0 (stdout=%q stderr=%q)", s.name, flagName, code, o.String(), e.String())
				}
				combined := o.String() + e.String()
				if strings.Contains(combined, "secret-env-host.invalid") || strings.Contains(combined, "secret-env-data-dir") {
					t.Errorf("%s %s leaked env value in help output: %q", s.name, flagName, combined)
				}
				if s.remote == modeLocalOnly || s.remote == modeIndifferent {
					if s.name != "help" && (strings.Contains(combined, "-url") || strings.Contains(combined, "-profile") || strings.Contains(combined, "-token-env")) {
						t.Errorf("local-only/indifferent command %q help lists remote flags: %q", s.name, combined)
					}
				}
			})
		}
	}

	// Also check pre-command --url does not appear as (default "...") in subcommand --help.
	{
		var o, e bytes.Buffer
		code := Run([]string{"--url", "http://127.0.0.1:18570", "list", "--help"}, Env{
			Stdout:  &o,
			Stderr:  &e,
			Getenv:  func(string) string { return "" },
			Version: "test",
		})
		if code != exit.OK {
			t.Errorf("--url ... list --help: exit %d, want 0", code)
		}
		if strings.Contains(o.String()+e.String(), `default "http://127.0.0.1:18570"`) {
			t.Errorf("list --help printed caller --url as default: %q", o.String()+e.String())
		}
	}

	// 2. tokens create --expires <past> is refused.
	{
		dataDir := t.TempDir()
		var o, e bytes.Buffer
		code := Run([]string{"--data", dataDir, "tokens", "create", "old", "--expires", "2020-01-01T00:00:00Z"}, Env{
			Stdout:  &o,
			Stderr:  &e,
			Getenv:  func(string) string { return "" },
			Version: "test",
		})
		if code != exit.Usage {
			t.Errorf("tokens create past --expires: exit %d, want 2 (stdout=%q stderr=%q)", code, o.String(), e.String())
		}
		if !strings.Contains(strings.ToLower(e.String()), "past") {
			t.Errorf("tokens create past --expires stderr %q should say past", e.String())
		}
	}

}

// TestRemoteDocCommands runs every `onq ...` command line shown in docs/REMOTE.md
// against a live test OnQ API server so the doc cannot drift from the CLI.
func TestRemoteDocCommands(t *testing.T) {
	docBytes, err := os.ReadFile(repo("docs", "REMOTE.md"))
	if err != nil {
		t.Fatal(err)
	}
	srvDir := t.TempDir()
	wfDir := filepath.Join(srvDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	helloYAML := `name: Hello
on:
  webhook:
    path: /hooks/hello
steps:
  - name: say
    command:
      argv: [echo, hi]
`
	if err := os.WriteFile(filepath.Join(wfDir, "hello.yaml"), []byte(helloYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	baseURL, tok, stop := startTestAPIServer(t, srvDir, secrets.Map{}, nil, nil)
	defer stop()

	cfgHome := t.TempDir()
	profDir := filepath.Join(cfgHome, "onq")
	if err := os.MkdirAll(profDir, 0o700); err != nil {
		t.Fatal(err)
	}
	profYAML := "default_profile: prod\nprofiles:\n  prod:\n    url: " + baseURL + "\n    token_env: ONQ_PROD_TOKEN\n"
	if err := os.WriteFile(filepath.Join(profDir, "config.yaml"), []byte(profYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	workFile := filepath.Join(t.TempDir(), "hello.yaml")
	dataDir := t.TempDir()
	before, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	inText := false
	ran := 0
	for _, line := range strings.Split(string(docBytes), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "```text" {
			inText = true
			continue
		}
		if trim == "```" {
			inText = false
			continue
		}
		if !inText || !strings.HasPrefix(trim, "onq ") {
			continue
		}
		// Skip blocking --follow stream (covered by TestC6LogsNewestAndFollowReconnect).
		if strings.Contains(trim, "--follow") {
			continue
		}
		fields := strings.Fields(trim)[1:]
		for i, f := range fields {
			switch f {
			case "https://onq.example.com":
				fields[i] = baseURL
			case "./hello.yaml":
				fields[i] = workFile
			}
		}
		var o, e bytes.Buffer
		code := Run(fields, Env{
			Stdout: &o,
			Stderr: &e,
			Getenv: func(k string) string {
				switch k {
				case "ONQ_URL":
					return baseURL
				case "ONQ_DATA":
					return dataDir
				case "ONQ_TOKEN", "MY_ONQ_TOKEN", "ONQ_PROD_TOKEN":
					return tok
				case "XDG_CONFIG_HOME":
					return cfgHome
				}
				return ""
			},
			Version: "test",
		})
		if code != exit.OK {
			t.Errorf("docs/REMOTE.md command %q failed: exit %d (stdout=%q stderr=%q)", trim, code, o.String(), e.String())
		}
		ran++
	}
	if after, err := os.ReadDir("."); err != nil || len(after) != len(before) {
		t.Errorf("the commands wrote into the source folder: %v, %v", after, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "workflows", "hello.yaml")); err != nil {
		t.Errorf("pull without --out: %v", err)
	}
	if ran < 15 {
		t.Fatalf("expected at least 15 command lines in docs/REMOTE.md, ran %d", ran)
	}
}

// TestR1CancelledRunRemoteAndLocal verifies merge reconciliation with PR #79:
// cancelled run exits 5 remotely, show --json carries cancelled_by, runs and
// show match local width/wording, and --status cancelled works remotely.
func TestR1CancelledRunRemoteAndLocal(t *testing.T) {
	dataDir := t.TempDir()
	wfDir := filepath.Join(dataDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wfYAML := "name: Slow Cancel\non:\n  webhook:\n    path: /hooks/sc\nsteps:\n  - name: s\n    command:\n      argv: [echo, hi]\n"
	if err := os.WriteFile(filepath.Join(wfDir, "sc.yaml"), []byte(wfYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	rec := db.Recorder(nil, store.Meta{Trigger: "manual"})
	if _, err := rec.Reserve("sc", map[string]any{}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := rec.Cancel(time.Now().UTC(), "keith"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	baseURL, tok, stop := startTestAPIServer(t, dataDir, secrets.Map{}, nil, nil)
	defer stop()

	runLocal := func(args ...string) (int, string, string) {
		return runEnv(t, nil, append([]string{"--data", dataDir}, args...)...)
	}
	runRemote := func(args ...string) (int, string, string) {
		return runEnv(t, map[string]string{"ONQ_TOKEN": tok}, append([]string{"--url", baseURL}, args...)...)
	}

	// show --json keys match including cancelled_by
	lc, lShowJSON, le := runLocal("show", "1", "--json")
	rc, rShowJSON, re := runRemote("show", "1", "--json")
	if lc != exit.OK || rc != exit.OK {
		t.Fatalf("show --json: local=%d (%s) remote=%d (%s)", lc, le, rc, re)
	}
	if !reflect.DeepEqual(jsonKeys(t, lShowJSON), jsonKeys(t, rShowJSON)) {
		t.Errorf("cancelled show --json keys differ:\n  local:  %v\n  remote: %v", jsonKeys(t, lShowJSON), jsonKeys(t, rShowJSON))
	}
	if !strings.Contains(rShowJSON, `"cancelled_by":"keith"`) {
		t.Errorf("remote show --json missing cancelled_by: %s", rShowJSON)
	}

	// show text matches local: "by keith" and no "error" line
	_, lShowTxt, _ := runLocal("show", "1")
	_, rShowTxt, _ := runRemote("show", "1")
	if !strings.Contains(rShowTxt, "cancelled by keith") {
		t.Errorf("remote show text %q missing 'cancelled by keith'", rShowTxt)
	}
	if strings.Contains(rShowTxt, "\nerror ") {
		t.Errorf("remote show text %q should hide error line for cancelled run (local=%q)", rShowTxt, lShowTxt)
	}

	// runs --status cancelled matches local header width
	_, lRunsTxt, _ := runLocal("runs", "--status", "cancelled")
	rc, rRunsTxt, re := runRemote("runs", "--status", "cancelled")
	if rc != exit.OK {
		t.Fatalf("remote runs --status cancelled: code=%d err=%s", rc, re)
	}
	if strings.Split(lRunsTxt, "\n")[0] != strings.Split(rRunsTxt, "\n")[0] {
		t.Errorf("cancelled runs header differs:\n  local:  %q\n  remote: %q", strings.Split(lRunsTxt, "\n")[0], strings.Split(rRunsTxt, "\n")[0])
	}

	// Remote run ending cancelled exits 5
	cancelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"run_id":5,"workflow":"sc","status":"running"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"id":5,"workflow":"sc","trigger":"api","status":"cancelled","cancelled_by":"keith","started":"2026-12-21T00:00:00Z","duration_ms":10,"error":"","steps":[]}`))
	}))
	defer cancelSrv.Close()
	var co, ce bytes.Buffer
	cc := Run([]string{"--url", cancelSrv.URL, "run", "sc"}, Env{Stdout: &co, Stderr: &ce, Getenv: func(string) string { return "" }, Version: "test"})
	if cc != exit.RunFailed {
		t.Errorf("remote cancelled run: exit %d, want 5 (stdout=%q stderr=%q)", cc, co.String(), ce.String())
	}
}

// TestR1TargetPrecedenceAndDefaultProfile verifies Finding #1:
// flags > env > default_profile; --data means local and beats ONQ_URL and
// default_profile; --data + --url/--profile is exit 2; default_profile never
// blocks local-only commands.
func TestR1TargetPrecedenceAndDefaultProfile(t *testing.T) {
	srvDir := t.TempDir()
	wfDir := filepath.Join(srvDir, "workflows")
	os.MkdirAll(wfDir, 0o755)
	os.WriteFile(filepath.Join(wfDir, "remote-only.yaml"), []byte("name: Remote\non:\n  webhook:\n    path: /hooks/r\nsteps:\n  - name: s\n    command:\n      argv: [echo, r]\n"), 0o644)
	baseURL, tok, stop := startTestAPIServer(t, srvDir, secrets.Map{}, nil, nil)
	defer stop()

	localDir := t.TempDir()
	os.MkdirAll(filepath.Join(localDir, "workflows"), 0o755)
	os.WriteFile(filepath.Join(localDir, "workflows", "local-only.yaml"), []byte("name: Local\non:\n  webhook:\n    path: /hooks/l\nsteps:\n  - name: s\n    command:\n      argv: [echo, l]\n"), 0o644)

	cfgHome := t.TempDir()
	os.MkdirAll(filepath.Join(cfgHome, "onq"), 0o700)
	profYAML := "default_profile: prod\nprofiles:\n  prod:\n    url: " + baseURL + "\n    token_env: P_TOK\n"
	os.WriteFile(filepath.Join(cfgHome, "onq", "config.yaml"), []byte(profYAML), 0o600)

	baseEnv := map[string]string{"XDG_CONFIG_HOME": cfgHome, "P_TOK": tok}

	// 1. --data with --url or --profile -> exit 2.
	for _, args := range [][]string{
		{"--data", localDir, "--url", baseURL, "list"},
		{"--data", localDir, "--profile", "prod", "list"},
		{"list", "--data", localDir, "--url", baseURL},
	} {
		code, _, stderr := runEnv(t, baseEnv, args...)
		if code != exit.Usage || !strings.Contains(stderr, "--data") {
			t.Errorf("%v: exit %d stderr=%q, want exit 2 mentioning --data", args, code, stderr)
		}
	}

	// 2. default_profile alone: remote-capable command goes remote.
	code, outStr, errStr := runEnv(t, baseEnv, "list", "--json")
	if code != exit.OK || !strings.Contains(outStr, `"remote-only"`) {
		t.Errorf("default_profile list: code=%d out=%q err=%q", code, outStr, errStr)
	}

	if code, _, stderr := runEnv(t, baseEnv, "--profile", "missing", "list"); code == exit.OK || !strings.Contains(stderr, filepath.Join(cfgHome, "onq", "config.yaml")) {
		t.Errorf("unknown profile: exit %d, stderr=%q", code, stderr)
	}

	// 3. default_profile + --data: local wins for list and run!
	code, outStr, errStr = runEnv(t, baseEnv, "--data", localDir, "list", "--json")
	if code != exit.OK || !strings.Contains(outStr, `"local-only"`) || strings.Contains(outStr, `"remote-only"`) {
		t.Errorf("--data vs default_profile list: code=%d out=%q err=%q", code, outStr, errStr)
	}
	code, outStr, errStr = runEnv(t, baseEnv, "--data", localDir, "run", "local-only", "--json")
	if code != exit.OK || !strings.Contains(outStr, `"local-only"`) {
		t.Errorf("--data vs default_profile run: code=%d out=%q err=%q", code, outStr, errStr)
	}

	// 4. default_profile + ONQ_DATA: local wins for list.
	envWithData := map[string]string{"XDG_CONFIG_HOME": cfgHome, "P_TOK": tok, "ONQ_DATA": localDir}
	code, outStr, errStr = runEnv(t, envWithData, "list", "--json")
	if code != exit.OK || !strings.Contains(outStr, `"local-only"`) {
		t.Errorf("ONQ_DATA vs default_profile list: code=%d out=%q err=%q", code, outStr, errStr)
	}

	// 5. default_profile never blocks local-only commands: cover EVERY local-only form
	// without --data (point XDG_DATA_HOME/HOME to a temp dir so nothing real is touched).
	fakeHome := t.TempDir()
	localOnlyEnv := map[string]string{
		"XDG_CONFIG_HOME": cfgHome,
		"XDG_DATA_HOME":   filepath.Join(fakeHome, "data"),
		"HOME":            fakeHome,
		"P_TOK":           tok,
	}
	runLocalOnly := func(stdin string, args ...string) (int, string, string) {
		var o, e bytes.Buffer
		code := Run(args, Env{
			Stdin:   strings.NewReader(stdin),
			Stdout:  &o,
			Stderr:  &e,
			Getenv:  func(k string) string { return localOnlyEnv[k] },
			Version: "test",
		})
		return code, o.String(), e.String()
	}
	initDir := filepath.Join(t.TempDir(), "fresh")
	if code, _, errStr := runLocalOnly("", "init", initDir); code != exit.OK {
		t.Errorf("init with default_profile: code=%d err=%q, want 0", code, errStr)
	}
	// serve without --data: fails with exit 3 (missing workflows dir), NOT exit 2 (remote refusal).
	if code, _, errStr := runLocalOnly("", "serve"); code != exit.NotFound {
		t.Errorf("serve (no --data) with default_profile: code=%d err=%q, want 3", code, errStr)
	}
	// mcp serve without --data: fails with exit 3 (missing workflows dir), NOT exit 2.
	if code, _, errStr := runLocalOnly("", "mcp", "serve"); code != exit.NotFound {
		t.Errorf("mcp serve with default_profile: code=%d err=%q, want 3", code, errStr)
	}
	// secrets set & rm without --data: run locally.
	if code, _, errStr := runLocalOnly("my-secret-val\n", "secrets", "set", "local_k"); code != exit.OK {
		t.Errorf("secrets set with default_profile: code=%d err=%q, want 0", code, errStr)
	}
	if code, _, errStr := runLocalOnly("", "secrets", "rm", "local_k"); code != exit.OK {
		t.Errorf("secrets rm with default_profile: code=%d err=%q, want 0", code, errStr)
	}
	// runs prune without --data: runs locally.
	if code, _, errStr := runLocalOnly("", "runs", "prune", "--older-than", "1d"); code != exit.OK {
		t.Errorf("runs prune with default_profile: code=%d err=%q, want 0", code, errStr)
	}
	// users add without --data: runs locally.
	if code, _, errStr := runLocalOnly("longpassword123\n", "users", "add", "alice"); code != exit.OK {
		t.Errorf("users add with default_profile: code=%d err=%q, want 0", code, errStr)
	}
	// rerun --check with only default_profile: must NOT hit the remote server; returns local exit 3 (no run 1).
	if code, outStr, errStr := runLocalOnly("", "rerun", "1", "--check"); code != exit.NotFound {
		t.Errorf("rerun --check with default_profile: code=%d out=%q err=%q, want 3 (local not found, never remote)", code, outStr, errStr)
	}

	// 6. ONQ_URL + --data: local wins (even for local-only commands!).
	envWithURL := map[string]string{"ONQ_URL": baseURL, "ONQ_TOKEN": tok}
	code, outStr, errStr = runEnv(t, envWithURL, "--data", localDir, "list", "--json")
	if code != exit.OK || !strings.Contains(outStr, `"local-only"`) {
		t.Errorf("--data vs ONQ_URL list: code=%d out=%q err=%q", code, outStr, errStr)
	}
	code, _, errStr = runEnv(t, envWithURL, "--data", localDir, "users", "list")
	if code != exit.OK {
		t.Errorf("--data vs ONQ_URL users list: code=%d err=%q, want 0", code, errStr)
	}

	// 7. ONQ_URL without --data: local-only refuses and mentions --data <dir> and unset ONQ_URL.
	code, _, errStr = runEnv(t, envWithURL, "users", "list")
	if code != exit.Usage || !strings.Contains(errStr, "--data") || !strings.Contains(errStr, "unset ONQ_URL") {
		t.Errorf("ONQ_URL users list: code=%d err=%q", code, errStr)
	}
}

// TestR1PushPulledUnderOtherName verifies Finding #2:
// pull hello --out loc/h.yaml, edit, push loc/h.yaml updates hello (with If-Match)
// and does not create a second workflow named h.
func TestR1PushPulledUnderOtherName(t *testing.T) {
	srvDir := t.TempDir()
	wfDir := filepath.Join(srvDir, "workflows")
	os.MkdirAll(wfDir, 0o755)
	v1 := "name: Hello\non:\n  webhook:\n    path: /hooks/hello\nsteps:\n  - name: s\n    command:\n      argv: [echo, v1]\n"
	os.WriteFile(filepath.Join(wfDir, "hello.yaml"), []byte(v1), 0o644)
	baseURL, tok, stop := startTestAPIServer(t, srvDir, secrets.Map{}, nil, nil)
	defer stop()

	runRemote := func(args ...string) (int, string, string) {
		return runEnv(t, map[string]string{"ONQ_TOKEN": tok}, append([]string{"--url", baseURL}, args...)...)
	}

	renamed := filepath.Join(t.TempDir(), "h.yaml")
	if code, _, errStr := runRemote("pull", "hello", "--out", renamed); code != exit.OK {
		t.Fatalf("pull: code=%d err=%s", code, errStr)
	}
	v2 := strings.ReplaceAll(v1, "v1", "v2")
	os.WriteFile(renamed, []byte(v2), 0o644)

	code, outStr, errStr := runRemote("push", renamed)
	if code != exit.OK {
		t.Fatalf("push renamed: code=%d err=%s", code, errStr)
	}
	if !strings.Contains(outStr, "Updated workflow hello.") {
		t.Errorf("push stdout %q should say Updated workflow hello.", outStr)
	}
	// Verify no second workflow "h" was created on the server.
	if _, err := os.Stat(filepath.Join(wfDir, "h.yaml")); err == nil {
		t.Fatal("push created duplicate workflow h.yaml instead of updating hello.yaml")
	}
	got, _ := os.ReadFile(filepath.Join(wfDir, "hello.yaml"))
	if string(got) != v2 {
		t.Errorf("hello.yaml was not updated: got %q", string(got))
	}
}

// TestR1RemoteLogsOver500Events verifies Finding #3:
// remote logs returns the newest events even when there are more than 500.
func TestR1RemoteLogsOver500Events(t *testing.T) {
	dataDir := t.TempDir()
	os.MkdirAll(filepath.Join(dataDir, "workflows"), 0o755)
	db, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 550; i++ {
		if _, err := db.AppendEvent("run.finished", "alpha", int64(i), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, limit := range []int{20, 501, 550} {
		events, older, err := fetchNewestLocalEvents(db, "alpha", limit)
		if err != nil || older != (limit < 550) || len(events) != limit ||
			events[0].Seq != int64(551-limit) || events[limit-1].Seq != 550 {
			t.Errorf("local tail %d: got %d events, older=%v, err=%v", limit, len(events), older, err)
		}
	}
	db.Close()

	baseURL, tok, stop := startTestAPIServer(t, dataDir, secrets.Map{}, nil, nil)
	defer stop()

	var o, e bytes.Buffer
	code := Run([]string{"--url", baseURL, "logs", "--limit", "20", "--json"}, Env{
		Stdout: &o, Stderr: &e,
		Getenv: func(k string) string {
			if k == "ONQ_TOKEN" {
				return tok
			}
			return ""
		},
		Version: "test",
	})
	if code != exit.OK {
		t.Fatalf("remote logs >500: code=%d err=%q", code, e.String())
	}
	var parsed struct {
		Events []store.Event `json:"events"`
	}
	if err := json.Unmarshal(o.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Events) != 20 || parsed.Events[0].Seq != 531 || parsed.Events[19].Seq != 550 {
		t.Errorf("got %d events (%d..%d), want 20 events (531..550)", len(parsed.Events), parsed.Events[0].Seq, parsed.Events[len(parsed.Events)-1].Seq)
	}
}

// TestR1CtrlCAndPollBackoff verifies Findings #4 and #5:
// - Ctrl-C while waiting exits 130 and says run continues on server.
// - Transient poll errors are retried with backoff before succeeding.
func TestR1CtrlCAndPollBackoff(t *testing.T) {
	// Finding #4: Ctrl-C exits 130.
	hangSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"run_id":42,"workflow":"slow","status":"running"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"id":42,"workflow":"slow","trigger":"api","status":"running","started":"2026-12-21T00:00:00Z","steps":[]}`))
	}))
	defer hangSrv.Close()

	origNotify := notifySignalContext
	notifySignalContext = func(parent context.Context, _ ...os.Signal) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(parent)
		go func() {
			time.Sleep(80 * time.Millisecond)
			cancel()
		}()
		return ctx, cancel
	}
	defer func() { notifySignalContext = origNotify }()

	var o, e bytes.Buffer
	code := Run([]string{"--url", hangSrv.URL, "run", "slow"}, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
	if code != exit.Interrupted {
		t.Errorf("Ctrl-C wait: exit %d, want 130 (stdout=%q stderr=%q)", code, o.String(), e.String())
	}
	if !strings.Contains(o.String(), "stopped waiting; run 42 continues on the server: onq show 42") {
		t.Errorf("Ctrl-C stdout %q missing expected message", o.String())
	}
	notifySignalContext = origNotify

	// Finding #5: transient poll errors retry with backoff and finish ok.
	origInit, origMax, origAttempts := sseReconnectInitial, sseReconnectMaxDelay, sseReconnectMaxAttempts
	sseReconnectInitial = 10 * time.Millisecond
	sseReconnectMaxDelay = 20 * time.Millisecond
	sseReconnectMaxAttempts = 4
	defer func() {
		sseReconnectInitial, sseReconnectMaxDelay, sseReconnectMaxAttempts = origInit, origMax, origAttempts
	}()
	polls := 0
	flakySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"run_id":88,"workflow":"w","status":"running"}`))
			return
		}
		polls++
		if polls <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"status":503,"detail":"restarting"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"id":88,"workflow":"w","trigger":"api","status":"ok","started":"2026-12-21T00:00:00Z","duration_ms":5,"steps":[]}`))
	}))
	defer flakySrv.Close()

	o.Reset()
	e.Reset()
	code = Run([]string{"--url", flakySrv.URL, "run", "w"}, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
	if code != exit.OK {
		t.Errorf("poll retry: exit %d, want 0 (polls=%d stdout=%q stderr=%q)", code, polls, o.String(), e.String())
	}
	if polls < 3 {
		t.Errorf("expected >=3 polls, got %d", polls)
	}
}

// TestR1HealthcheckSubcommandHelpJSONErrorsAndRedaction verifies Findings #6, #7, #8, #9, #10.
func TestR1HealthcheckSubcommandHelpJSONErrorsAndRedaction(t *testing.T) {
	// Finding #6: healthcheck honours ONQ_URL, --profile, default_profile.
	hzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true,"version":"0.4.0-test"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer hzSrv.Close()

	cfgHome := t.TempDir()
	os.MkdirAll(filepath.Join(cfgHome, "onq"), 0o700)
	os.WriteFile(filepath.Join(cfgHome, "onq", "config.yaml"), []byte("default_profile: h\nprofiles:\n  h:\n    url: "+hzSrv.URL+"\n"), 0o600)

	for name, env := range map[string]map[string]string{
		"ONQ_URL":         {"ONQ_URL": hzSrv.URL},
		"default_profile": {"XDG_CONFIG_HOME": cfgHome},
	} {
		var o, e bytes.Buffer
		code := Run([]string{"healthcheck"}, Env{Stdout: &o, Stderr: &e, Getenv: func(k string) string { return env[k] }, Version: "test"})
		if code != exit.OK || !strings.Contains(o.String(), "healthy: onq 0.4.0-test") {
			t.Errorf("healthcheck via %s: code=%d out=%q err=%q", name, code, o.String(), e.String())
		}
	}
	{
		var o, e bytes.Buffer
		code := Run([]string{"--profile", "h", "healthcheck"}, Env{Stdout: &o, Stderr: &e, Getenv: func(k string) string {
			if k == "XDG_CONFIG_HOME" {
				return cfgHome
			}
			return ""
		}, Version: "test"})
		if code != exit.OK || !strings.Contains(o.String(), "healthy: onq 0.4.0-test") {
			t.Errorf("healthcheck via --profile: code=%d out=%q err=%q", code, o.String(), e.String())
		}
	}

	// Finding #7: secrets set/rm and mcp serve hide remote flags in help; remote secrets list empty wording.
	for _, args := range [][]string{
		{"secrets", "set", "-h"},
		{"secrets", "rm", "-h"},
		{"mcp", "serve", "-h"},
	} {
		var o, e bytes.Buffer
		code := Run(args, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
		if code != exit.OK {
			t.Errorf("%v: exit %d, want 0", args, code)
		}
		if strings.Contains(o.String()+e.String(), "-url") || strings.Contains(o.String()+e.String(), "-profile") {
			t.Errorf("%v help should not list remote flags: %q", args, o.String()+e.String())
		}
	}
	{
		srvDir := t.TempDir()
		baseURL, tok, stop := startTestAPIServer(t, srvDir, secrets.Map{}, nil, nil)
		defer stop()
		var o, e bytes.Buffer
		code := Run([]string{"--url", baseURL, "secrets", "list"}, Env{Stdout: &o, Stderr: &e, Getenv: func(k string) string {
			if k == "ONQ_TOKEN" {
				return tok
			}
			return ""
		}, Version: "test"})
		if code != exit.OK || !strings.Contains(o.String(), "on the server") {
			t.Errorf("empty remote secrets list: code=%d out=%q err=%q", code, o.String(), e.String())
		}
		// Finding #10: empty logs prints "No events yet."
		o.Reset()
		e.Reset()
		code = Run([]string{"--url", baseURL, "logs"}, Env{Stdout: &o, Stderr: &e, Getenv: func(k string) string {
			if k == "ONQ_TOKEN" {
				return tok
			}
			return ""
		}, Version: "test"})
		if code != exit.OK || !strings.Contains(o.String(), "No events yet.") {
			t.Errorf("empty remote logs: code=%d out=%q err=%q", code, o.String(), e.String())
		}
		o.Reset()
		e.Reset()
		code = Run([]string{"--data", srvDir, "logs"}, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
		if code != exit.OK || !strings.Contains(o.String(), "No events yet.") {
			t.Errorf("empty local logs: code=%d out=%q err=%q", code, o.String(), e.String())
		}
	}

	// Finding #8: uniform --json error object locally and for invalid URL (no status when non-HTTP).
	{
		d := t.TempDir()
		var o, e bytes.Buffer
		code := Run([]string{"--data", d, "--json", "show", "9999"}, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
		if code != exit.NotFound {
			t.Errorf("local --json show 9999: code=%d, want 3", code)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(e.String())), &obj); err != nil {
			t.Errorf("local --json show 9999 stderr not JSON: %q (%v)", e.String(), err)
		} else {
			if _, hasStatus := obj["status"]; hasStatus {
				t.Errorf("local error should omit status: %v", obj)
			}
			if obj["code"] != "NOT_FOUND" || obj["detail"] == "" {
				t.Errorf("unexpected local error object: %v", obj)
			}
		}

		o.Reset()
		e.Reset()
		code = Run([]string{"--url", "not-a-url", "--json", "list"}, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
		if code != exit.Usage {
			t.Errorf("invalid URL --json: code=%d, want 2", code)
		}
		obj = nil
		if err := json.Unmarshal([]byte(strings.TrimSpace(e.String())), &obj); err != nil {
			t.Errorf("invalid URL --json stderr not JSON: %q (%v)", e.String(), err)
		} else if _, hasStatus := obj["status"]; hasStatus {
			t.Errorf("invalid URL error should omit status: %v", obj)
		}
	}

	// Finding #9: credentials in URL are redacted in errors.
	{
		htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>nope</html>"))
		}))
		defer htmlSrv.Close()
		credURL := strings.Replace(htmlSrv.URL, "http://", "http://user:TOPSECRET99@", 1)
		var o, e bytes.Buffer
		code := Run([]string{"--url", credURL, "list"}, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
		if code != exit.Error {
			t.Errorf("credURL list: code=%d, want 1", code)
		}
		if strings.Contains(e.String(), "TOPSECRET99") {
			t.Errorf("URL password leaked in error: %q", e.String())
		}
	}
}

type chanWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
	ch  chan string
}

func (w *chanWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.buf.Write(p)
	s := w.buf.String()
	w.mu.Unlock()
	select {
	case w.ch <- s:
	default:
	}
	return len(p), nil
}

// TestR2ServeJSONStreamsStderrImmediately verifies Round 2 Finding #2:
// --json does not buffer stderr; `serve --json` writes its listening line
// immediately while still running.
func TestR2ServeJSONStreamsStderrImmediately(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cw := &chanWriter{ch: make(chan string, 16)}
	done := make(chan int, 1)
	dataDir := t.TempDir()
	os.MkdirAll(filepath.Join(dataDir, "workflows"), 0o755)
	go func() {
		done <- Run([]string{"--data", dataDir, "--json", "serve", "--listen", "127.0.0.1:0", "--stop-on-stdin-eof"}, Env{
			Stdin:   pr,
			Stdout:  &bytes.Buffer{},
			Stderr:  cw,
			Getenv:  func(string) string { return "" },
			Version: "test",
		})
	}()

	defer pr.Close()
	defer func() {
		pw.Close()
		<-done
	}()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case s := <-cw.ch:
			if strings.Contains(s, "event=listening") {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for unbuffered event=listening on stderr")
		}
	}
}

// TestR2RemoteLogsTailAndPageCap verifies Round 2 Finding #3:
//   - Against a server supporting ?tail=<n> (120,000 events), returns the newest
//     events in 1 request with has_more hint.
//   - Against a server without ?tail support (120,000 events), hits the page cap
//     and exits 1 with a sentence naming --after instead of returning stale events.
func TestR2RemoteLogsTailAndPageCap(t *testing.T) {
	const total = 120000
	newStub := func(supportTail bool) (*httptest.Server, *int) {
		reqs := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqs++
			q := r.URL.Query()
			w.Header().Set("Content-Type", "application/json")
			if supportTail && q.Get("tail") != "" {
				n, _ := strconv.Atoi(q.Get("tail"))
				if n <= 0 || n > 500 {
					n = 50
				}
				start := total - n + 1
				events := make([]store.Event, 0, n)
				for i := start; i <= total; i++ {
					events = append(events, store.Event{Seq: int64(i), Type: "run.finished", Workflow: "w", RunID: int64(i), CreatedAt: time.Unix(1700000000, 0).UTC()})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"events": events, "has_more": start > 1, "tail": true})
				return
			}
			after, _ := strconv.Atoi(q.Get("after"))
			limit, _ := strconv.Atoi(q.Get("limit"))
			if limit <= 0 {
				limit = 100
			}
			events := make([]store.Event, 0, limit)
			for i := after + 1; i <= total && len(events) < limit; i++ {
				events = append(events, store.Event{Seq: int64(i), Type: "run.finished", Workflow: "w", RunID: int64(i), CreatedAt: time.Unix(1700000000, 0).UTC()})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"events": events, "has_more": after+len(events) < total})
		}))
		return srv, &reqs
	}

	// 1. With ?tail support: 1 request, seq 119998..120000, exit 0.
	srvTail, reqsTail := newStub(true)
	defer srvTail.Close()
	var o, e bytes.Buffer
	code := Run([]string{"--url", srvTail.URL, "logs", "--limit", "3", "--json"}, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
	if code != exit.OK {
		t.Fatalf("tail logs: exit %d stderr=%q", code, e.String())
	}
	if *reqsTail != 1 {
		t.Errorf("tail logs made %d requests, want 1", *reqsTail)
	}
	var parsed struct {
		Events []store.Event `json:"events"`
	}
	if err := json.Unmarshal(o.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Events) != 3 || parsed.Events[0].Seq != 119998 || parsed.Events[2].Seq != 120000 {
		t.Errorf("tail logs got %+v, want seq 119998..120000", parsed.Events)
	}
	if !strings.Contains(strings.ToLower(e.String()), "older") {
		t.Errorf("tail logs stderr %q missing older events hint", e.String())
	}

	// 2. Without ?tail support: hits 100,000-event page cap, exits 1 with --after hint.
	srvNoTail, _ := newStub(false)
	defer srvNoTail.Close()
	o.Reset()
	e.Reset()
	code = Run([]string{"--url", srvNoTail.URL, "logs", "--limit", "3"}, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
	if code != exit.Error {
		t.Errorf("no-tail cap: exit %d, want 1 (stdout=%q stderr=%q)", code, o.String(), e.String())
	}
	if o.String() != "" {
		t.Errorf("no-tail cap printed stale events to stdout: %q", o.String())
	}
	if !strings.Contains(e.String(), "--after 100000") {
		t.Errorf("no-tail cap stderr %q should mention --after 100000", e.String())
	}
}

// TestR2PushCreateUpdateAndSidecar verifies Round 2 Finding #4:
// - 201 prints "Created workflow X (new on the server)." and JSON has created:true.
// - 200 prints "Updated workflow X." and JSON has created:false.
// - --slug push does not move the file's sidecar off the original pulled slug.
func TestR2PushCreateUpdateAndSidecar(t *testing.T) {
	srvDir := t.TempDir()
	wfDir := filepath.Join(srvDir, "workflows")
	os.MkdirAll(wfDir, 0o755)
	v1 := "name: Orig\non:\n  webhook:\n    path: /hooks/orig\nsteps:\n  - name: s\n    command:\n      argv: [echo, v1]\n"
	os.WriteFile(filepath.Join(wfDir, "orig.yaml"), []byte(v1), 0o644)
	baseURL, tok, stop := startTestAPIServer(t, srvDir, secrets.Map{}, nil, nil)
	defer stop()

	runRemote := func(args ...string) (int, string, string) {
		return runEnv(t, map[string]string{"ONQ_TOKEN": tok}, append([]string{"--url", baseURL}, args...)...)
	}

	localFile := filepath.Join(t.TempDir(), "orig.yaml")
	if code, _, errStr := runRemote("pull", "orig", "--out", localFile); code != exit.OK {
		t.Fatalf("pull: %d %s", code, errStr)
	}

	// Push to a new slug with --slug copy -> 201 Created, does NOT move sidecar off "orig".
	copyYAML := strings.ReplaceAll(v1, "/hooks/orig", "/hooks/copy")
	os.WriteFile(localFile, []byte(copyYAML), 0o644)
	code, outStr, errStr := runRemote("push", localFile, "--slug", "copy")
	if code != exit.OK || !strings.Contains(outStr, "Created workflow copy (new on the server).") {
		t.Fatalf("push create: code=%d out=%q err=%q", code, outStr, errStr)
	}
	// JSON create check.
	newFile := filepath.Join(t.TempDir(), "fresh.yaml")
	os.WriteFile(newFile, []byte(strings.ReplaceAll(v1, "/hooks/orig", "/hooks/fresh")), 0o644)
	code, outStr, errStr = runRemote("push", newFile, "--json")
	if code != exit.OK || !strings.Contains(outStr, `"created":true`) {
		t.Fatalf("push create --json: code=%d out=%q err=%q", code, outStr, errStr)
	}

	// Next plain push of localFile must STILL update "orig", NOT "copy"!
	origV2 := strings.ReplaceAll(v1, "v1", "v2")
	os.WriteFile(localFile, []byte(origV2), 0o644)
	code, outStr, errStr = runRemote("push", localFile, "--json")
	if code != exit.OK || !strings.Contains(outStr, `"slug":"orig"`) || !strings.Contains(outStr, `"created":false`) {
		t.Fatalf("plain push after --slug: code=%d out=%q err=%q", code, outStr, errStr)
	}
}

// TestR2TimeoutJSONLastPolledAndShowBadID verifies Round 2 Findings #5 and #6:
// - run --timeout --json prints the last polled state (status "running", non-empty started).
// - show abc exits 2 with USAGE both locally and remotely.
func TestR2TimeoutJSONLastPolledAndShowBadID(t *testing.T) {
	// Finding #5: run --timeout --json prints last polled state.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"run_id":329,"workflow":"mid","status":"queued"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"id":329,"workflow":"mid","trigger":"api","status":"running","started":"2026-12-21T15:00:00Z","steps":[]}`))
	}))
	defer srv.Close()

	var o, e bytes.Buffer
	code := Run([]string{"--url", srv.URL, "run", "mid", "--timeout", "150ms", "--json"}, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
	if code != exit.TimedOut {
		t.Fatalf("timeout --json: exit %d, want 6 (out=%q err=%q)", code, o.String(), e.String())
	}
	var got runJSON
	if err := json.Unmarshal(o.Bytes(), &got); err != nil {
		t.Fatalf("timeout --json invalid: %q (%v)", o.String(), err)
	}
	if got.Status != "running" || got.Started != "2026-12-21T15:00:00Z" {
		t.Errorf("timeout --json got status=%q started=%q, want running and 2026-12-21T15:00:00Z", got.Status, got.Started)
	}

	// Finding #6: show abc exits 2 with USAGE both locally and remotely.
	for name, args := range map[string][]string{
		"local":  {"--data", t.TempDir(), "show", "abc", "--json"},
		"remote": {"--url", srv.URL, "show", "abc", "--json"},
	} {
		o.Reset()
		e.Reset()
		c := Run(args, Env{Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" }, Version: "test"})
		if c != exit.Usage {
			t.Errorf("%s show abc: exit %d, want 2 (err=%q)", name, c, e.String())
		}
		var errObj cliErrorJSON
		if err := json.Unmarshal([]byte(strings.TrimSpace(e.String())), &errObj); err != nil || errObj.Code != "USAGE" {
			t.Errorf("%s show abc stderr = %q, want JSON USAGE error", name, e.String())
		}
	}
}
