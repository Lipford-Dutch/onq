package cli

import (
	"encoding/json"
	"fmt"
	"github.com/Lipford-Dutch/onq/internal/users"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/mcp/mcpfake"
)

var fakeBin string

func TestMain(m *testing.M) {
	// A test that must kill onq runs it as a process of its own.
	if data := os.Getenv("ONQ_TEST_MCP_SERVE"); data != "" {
		os.Exit(Run([]string{"--data", data, "mcp", "serve"}, Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv, Environ: os.Environ}))
	}
	if data := os.Getenv("ONQ_TEST_RERUN"); data != "" {
		os.Exit(Run([]string{"--data", data, "rerun", "1"}, Env{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv, Environ: os.Environ}))
	}
	users.SetTestCost(1000) // logins in these tests need not be slow
	dir, err := os.MkdirTemp("", "onq-cli-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeBin, err = mcpfake.Build(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// mcpData makes a data folder whose config.yaml holds config and whose
// workflows folder holds the given files.
func mcpData(t *testing.T, config string, workflows map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range workflows {
		if err := os.WriteFile(filepath.Join(dir, "workflows", name+".yaml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// stdioConfig names the fake as server "fake", logging to log.
func stdioConfig(log string) string {
	return fmt.Sprintf("mcp_servers:\n  fake:\n    command: [%q, -log, %q]\n", fakeBin, log)
}

func echoChain(t *testing.T) string {
	b, err := os.ReadFile(repo("testdata", "workflows", "mcp", "echo-chain.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMCPListGolden(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	dir := mcpData(t, stdioConfig(log), nil)
	code, stdout, stderr := runEnv(t, nil, "--data", dir, "mcp", "list", "fake", "--json")
	if code != exit.OK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	golden(t, "mcp-list-fake.json", stdout)

	code, stdout, _ = runEnv(t, nil, "--data", dir, "mcp", "list", "fake")
	want := "echo\n  Returns the text it is given.\n  text   string   required  some text\n  times  integer  optional\n"
	if code != exit.OK || !strings.HasPrefix(stdout, want) || !strings.Contains(stdout, "fail\n  Always reports an error.\n  no arguments\n") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
}

func TestMCPListServers(t *testing.T) {
	dir := dataDir(t)
	code, stdout, _ := runEnv(t, nil, "--data", dir, "mcp", "list", "--json")
	want := `{"servers":[{"name":"files","transport":"stdio","command":["npx","-y","@modelcontextprotocol/server-filesystem","/srv/shared"],"url":""},{"name":"tracker","transport":"http","command":[],"url":"https://mcp.example.com/mcp"}]}` + "\n"
	if code != exit.OK || stdout != want {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	code, stdout, _ = runEnv(t, nil, "--data", dir, "mcp", "list")
	if code != exit.OK || !strings.Contains(stdout, "tracker  http       https://mcp.example.com/mcp") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	empty := mcpData(t, "", nil)
	if code, stdout, _ := runEnv(t, nil, "--data", empty, "mcp", "list"); code != exit.OK || !strings.Contains(stdout, "No MCP servers yet") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	cases := []struct {
		args   []string
		code   int
		stderr string
	}{
		{[]string{"mcp"}, exit.Usage, "Usage: onq mcp list"},
		{[]string{"mcp", "show"}, exit.Usage, "Usage: onq mcp list"},
		{[]string{"mcp", "list", "nope"}, exit.NotFound, `MCP server "nope" is not in config.yaml`},
	}
	for _, c := range cases {
		if code, _, stderr := runEnv(t, nil, append([]string{"--data", dir}, c.args...)...); code != c.code || !strings.Contains(stderr, c.stderr) {
			t.Errorf("%v: exit %d %s", c.args, code, stderr)
		}
	}
	broken := mcpData(t, "mcp_servers:\n  gone:\n    command: [/no/such/onq-server]\n", nil)
	if code, _, stderr := runEnv(t, nil, "--data", broken, "mcp", "list", "gone"); code != exit.Error || !strings.Contains(stderr, `MCP server "gone" did not start`) {
		t.Errorf("exit %d %s", code, stderr)
	}
}

func TestMCPConfigErrors(t *testing.T) {
	cases := []struct{ config, want string }{
		{"mcp_servers:\n  Bad:\n    url: http://x\n", `mcp_servers.Bad: "Bad" must be lowercase`},
		{"mcp_servers:\n  a:\n    url: http://x\n    command: [x]\n", "mcp_servers.a: a server has command or url, not both"},
		{"mcp_servers:\n  a: {}\n", "mcp_servers.a: needs command"},
		{"mcp_servers:\n  a:\n    url: ftp://x\n", `mcp_servers.a.url: "ftp://x" is not an http or https URL`},
		{"mcp_servers:\n  a:\n    url: http://x\n    headers: {A: \"${trigger.x}\"}\n", "mcp_servers.a.headers.A: ${trigger.x} is not allowed here"},
		{"mcp_servers:\n  a:\n    command: [x]\n    env: {1A: y}\n", `mcp_servers.a.env.1A: "1A" is not a variable name`},
		{"mcp_servers:\n  a:\n    command: [x]\n    headers: {A: b}\n", "headers are for a url"},
		{"mcp_servers:\n  a:\n    url: http://x\n    timeout: 3s\n", "timeout"},
	}
	for _, c := range cases {
		dir := mcpData(t, c.config, nil)
		code, _, stderr := runEnv(t, nil, "--data", dir, "validate")
		if code != exit.Invalid || !strings.Contains(stderr, c.want) {
			t.Errorf("%q: exit %d %s", c.config, code, stderr)
		}
	}
}

// The step over stdio: two steps share one session, the next step reads
// the output, and the server is gone after the run.
func TestRunMCPStdio(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	twice := strings.Replace(echoChain(t), "  - name: shout", "  - name: again\n    mcp:\n      server: fake\n      tool: structured\n      arguments: { n: 4 }\n  - name: shout", 1)
	twice = strings.Replace(twice, `"heard: ${steps.say.text}"`, `"heard: ${steps.say.text} ${string(steps.again.structured.double)}"`, 1)
	dir := mcpData(t, stdioConfig(log), map[string]string{"echo-chain": twice})
	payload := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(payload, []byte(`{"word": "hi"}`), 0o644)
	code, stdout, stderr := runEnv(t, nil, "--data", dir, "--json", "run", "echo-chain", "--payload", payload)
	if code != exit.OK {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	var res struct {
		Steps []struct {
			Output map[string]any `json:"output"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatal(err)
	}
	say := res.Steps[0].Output
	if say["text"] != "hi hi" || say["is_error"] != false || say["structured"] != nil {
		t.Errorf("say output %v", say)
	}
	if got := res.Steps[2].Output["stdout"]; got != "heard: hi hi 8\n" {
		t.Errorf("shout stdout %q", got)
	}
	b, _ := os.ReadFile(log)
	if n := strings.Count(string(b), "handshake "); n != 1 {
		t.Errorf("%d handshakes in one run, want 1:\n%s", n, b)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var pid int
		if _, err := fmt.Sscanf(line, "start %d", &pid); err == nil {
			waitGone(t, pid)
		}
	}
}

// The step over streamable HTTP, with a header taken from a secret: the
// header reaches the server and the value is in no output.
func TestRunMCPHTTPSecretHeader(t *testing.T) {
	fake := &mcpfake.Fake{}
	ts := httptest.NewServer(fake.Handler())
	defer ts.Close()
	config := fmt.Sprintf("mcp_servers:\n  remote:\n    url: %s\n    headers:\n      %s: ${secrets.fake_token}\n", ts.URL, mcpfake.TokenHeader)
	wf := `name: Header
on:
  webhook:
    path: /hooks/h
steps:
  - name: check
    mcp:
      server: remote
      tool: needs_header
  - name: echo
    mcp:
      server: remote
      tool: echo
      arguments:
        text: ${steps.check.text}
`
	dir := mcpData(t, config, map[string]string{"header": wf})
	env := map[string]string{"ONQ_SECRET_FAKE_TOKEN": "tok-5150-secret"}
	code, stdout, stderr := runEnv(t, env, "--data", dir, "--json", "run", "header")
	if code != exit.OK {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	if fake.LastToken() != "tok-5150-secret" {
		t.Errorf("the server saw %q", fake.LastToken())
	}
	if strings.Contains(stdout+stderr, "tok-5150") {
		t.Errorf("the secret is in the output:\n%s", stdout)
	}
	if !strings.Contains(stdout, `"text":"got a token of 15 characters"`) {
		t.Errorf("output:\n%s", stdout)
	}
	if fake.Handshakes() != 1 {
		t.Errorf("%d handshakes, want 1", fake.Handshakes())
	}

	// Without the secret, validate and run both say so before anything runs.
	code, stdout, _ = runEnv(t, nil, "--data", dir, "validate")
	if code != exit.Invalid || !strings.Contains(stdout, `step "check": mcp.server: MCP server "remote" uses secret "fake_token", which is not defined (line 8)`) {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	if code, _, stderr := runEnv(t, nil, "--data", dir, "run", "header"); code != exit.Invalid || !strings.Contains(stderr, "fake_token") {
		t.Errorf("exit %d\n%s", code, stderr)
	}
}

// A tool error fails the step with the tool's text and the run exits 5.
func TestRunMCPToolError(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	wf := strings.Replace(echoChain(t), "tool: echo", "tool: fail", 1)
	dir := mcpData(t, stdioConfig(log), map[string]string{"echo-chain": wf})
	payload := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(payload, []byte(`{"word": "hi"}`), 0o644)
	code, stdout, _ := runEnv(t, nil, "--data", dir, "run", "echo-chain", "--payload", payload)
	if code != exit.RunFailed || !strings.Contains(stdout, "failed   say") || !strings.Contains(stdout, "the tool failed on purpose") || strings.Contains(stdout, "shout") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
}

func TestValidateOnline(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	step := func(tool, args string) string {
		return "name: W\non:\n  webhook:\n    path: /hooks/w\nsteps:\n  - name: s\n    mcp:\n      server: fake\n      tool: " + tool + "\n" + args
	}
	cases := []struct {
		name, wf, want string
	}{
		{"ok", step("echo", "      arguments:\n        text: ${trigger.x}\n        times: 2\n"), ""},
		{"missing tool", step("ecko", ""), `mcp.tool: MCP server "fake" has no tool "ecko" (did you mean "echo"?); its tools are echo, exit, fail, flaky, needs_header, sleep and structured (line 9)`},
		{"missing required", step("echo", "      arguments:\n        times: 2\n"), `mcp.arguments: argument "text" is required (line 11)`},
		{"no arguments at all", step("echo", ""), `mcp.arguments: argument "text" is required (line 8)`},
		{"unknown argument", step("echo", "      arguments:\n        text: a\n        txet: b\n"), `mcp.arguments.txet: unknown argument "txet" (did you mean "text"?); the tool takes text and times (line 12)`},
		{"wrong literal type", step("echo", "      arguments:\n        text: a\n        times: two\n"), `mcp.arguments.times: must be a number, not text (line 12)`},
		{"wrong expression type", step("echo", "      arguments:\n        text: ${1 + 2}\n"), `mcp.arguments.text: must be text, not a number (line 11)`},
		{"whole map expression", step("echo", "      arguments: ${trigger.args}\n"), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := mcpData(t, stdioConfig(log), map[string]string{"w": c.wf})
			// Offline, only the server is checked.
			if code, stdout, _ := runEnv(t, nil, "--data", dir, "validate"); code != exit.OK {
				t.Errorf("offline: exit %d\n%s", code, stdout)
			}
			code, stdout, _ := runEnv(t, nil, "--data", dir, "validate", "--online", "w")
			if c.want == "" {
				if code != exit.OK {
					t.Errorf("exit %d\n%s", code, stdout)
				}
				return
			}
			if code != exit.Invalid || !strings.Contains(stdout, "w.yaml: step \"s\": "+c.want) {
				t.Errorf("exit %d\n%s\nwant %s", code, stdout, c.want)
			}
		})
	}
	// A server that will not start is an error naming it.
	dir := mcpData(t, "mcp_servers:\n  fake:\n    command: [/no/such/onq-server]\n", map[string]string{"w": step("echo", "")})
	if code, stdout, _ := runEnv(t, nil, "--data", dir, "validate", "--online"); code != exit.Invalid || !strings.Contains(stdout, `mcp.server: MCP server "fake" did not start`) {
		t.Errorf("exit %d\n%s", code, stdout)
	}
}

// A secret in a server's header and in its URL is absent from run and show
// output, from error text and from the database file.
func TestMCPSecretsNotInHistory(t *testing.T) {
	fake := &mcpfake.Fake{}
	ts := httptest.NewServer(fake.Handler())
	defer ts.Close()
	gone := httptest.NewServer(nil)
	gone.Close()
	config := fmt.Sprintf("mcp_servers:\n  remote:\n    url: %s\n    headers:\n      %s: ${secrets.fake_token}\n  down:\n    url: %s/${secrets.path_token}\n", ts.URL, mcpfake.TokenHeader, gone.URL)
	wf := "name: Leak\non:\n  webhook:\n    path: /hooks/leak\nsteps:\n  - name: check\n    mcp:\n      server: remote\n      tool: needs_header\n  - name: down\n    mcp:\n      server: down\n      tool: echo\n      arguments: { text: x }\n"
	dir := mcpData(t, config, map[string]string{"leak": wf})
	env := withData(map[string]string{
		"ONQ_SECRET_FAKE_TOKEN": "hdr-secret-77aa31",
		"ONQ_SECRET_PATH_TOKEN": "url-secret-4c9e0d",
	}, dir)
	var all strings.Builder
	code, stdout, stderr := runEnv(t, env, "--json", "run", "leak")
	all.WriteString(stdout + stderr)
	if code != exit.RunFailed || fake.LastToken() != "hdr-secret-77aa31" {
		t.Fatalf("exit %d, token %q\n%s%s", code, fake.LastToken(), stdout, stderr)
	}
	for _, args := range [][]string{{"show", "1", "--json"}, {"show", "1"}, {"run", "leak"}} {
		_, o, e := runEnv(t, env, args...)
		all.WriteString(o + e)
	}
	out := all.String()
	if !strings.Contains(out, `MCP server \"down\" did not start`) || !strings.Contains(out, "•••• ${secrets.path_token}") {
		t.Errorf("the error does not name the server with the secret redacted:\n%s", out)
	}
	db, _ := filepath.Glob(filepath.Join(dir, "onq.db*"))
	for _, f := range db {
		b, _ := os.ReadFile(f)
		out += string(b)
	}
	if len(db) == 0 {
		t.Fatal("no database file")
	}
	for _, s := range []string{"hdr-secret-77aa31", "url-secret-4c9e0d"} {
		if strings.Contains(out, s) {
			t.Errorf("secret %q appears in output or the database", s)
		}
	}
}

// retry: a tool error is tried again. timeout: an attempt on the sleeping
// tool is stopped, its stdio server killed, and the next attempt starts a
// fresh one.
func TestMCPRetryAndTimeout(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fake.log")
	wf := `name: Retry
on:
  webhook:
    path: /hooks/r
steps:
  - name: flaky
    retry: { attempts: 2 }
    mcp:
      server: fake
      tool: flaky
  - name: slow
    retry: { attempts: 2 }
    timeout: 1s
    mcp:
      server: fake
      tool: sleep
      arguments: { seconds: 30 }
`
	dir := mcpData(t, stdioConfig(log), map[string]string{"retry": wf})
	env := withData(map[string]string{TestClockEnv: "2026-11-30T09:00:00Z"}, dir)
	code, stdout, stderr := runEnv(t, env, "--json", "run", "retry")
	if code != exit.RunFailed {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	var res struct {
		Steps []struct {
			Name    string         `json:"name"`
			Status  string         `json:"status"`
			Attempt int            `json:"attempt"`
			Output  map[string]any `json:"output"`
			Error   string         `json:"error"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatal(err)
	}
	var flaky, slow []string
	for _, s := range res.Steps {
		line := fmt.Sprintf("%d %s %v %s", s.Attempt, s.Status, s.Output["text"], s.Error)
		if s.Name == "flaky" {
			flaky = append(flaky, line)
		} else {
			slow = append(slow, line)
		}
	}
	if len(flaky) != 2 || !strings.HasPrefix(flaky[0], "1 failed not yet: try again") || !strings.HasPrefix(flaky[1], "2 ok worked on call 2") {
		t.Errorf("flaky attempts %q", flaky)
	}
	if len(slow) != 2 || !strings.HasPrefix(slow[0], "1 failed") || !strings.HasPrefix(slow[1], "2 failed") {
		t.Errorf("slow attempts %q", slow)
	}
	b, _ := os.ReadFile(log)
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var pid int
		if _, err := fmt.Sscanf(line, "start %d", &pid); err == nil {
			pids = append(pids, pid)
		}
	}
	// One server for flaky and the first slow attempt, a fresh one for the second.
	if len(pids) != 2 || strings.Count(string(b), "handshake ") != 2 {
		t.Errorf("want 2 servers started:\n%s", b)
	}
	for _, pid := range pids {
		waitGone(t, pid)
	}
}
