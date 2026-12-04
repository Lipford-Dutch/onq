package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

func agentsConfig(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(repo("testdata", "config", "agents.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAgentsList(t *testing.T) {
	dir := mcpData(t, agentsConfig(t), nil)
	code, stdout, stderr := runEnv(t, nil, "--data", dir, "agents", "list", "--json")
	if code != exit.OK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	golden(t, "agents-list.json", stdout)

	code, stdout, _ = runEnv(t, nil, "--data", dir, "agents", "list")
	want := "AGENT   KIND     RUNS                       MODEL\n" +
		"claude  command  claude -p                  -\n" +
		"hosted  url      https://api.openai.com/v1  gpt-4o-mini\n" +
		"local   url      http://127.0.0.1:11434/v1  llama3.2\n"
	if code != exit.OK || stdout != want {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	// A secret in the command is shown by name, never its value.
	secretCfg := "agents:\n  cli:\n    command: [my-agent, --token, \"${secrets.agent_token}\"]\n    env: {KEY: \"${secrets.agent_token}\"}\n"
	sdir := mcpData(t, secretCfg, nil)
	env := withData(map[string]string{"ONQ_SECRET_AGENT_TOKEN": "agent-token-5e1f"}, sdir)
	_, text, _ := runEnv(t, env, "agents", "list")
	_, js, _ := runEnv(t, env, "agents", "list", "--json")
	if strings.Contains(text+js, "agent-token-5e1f") || !strings.Contains(text, "my-agent --token ${secrets.agent_token}") {
		t.Errorf("text\n%s\njson\n%s", text, js)
	}

	empty := mcpData(t, "", nil)
	if code, stdout, _ := runEnv(t, nil, "--data", empty, "agents", "list"); code != exit.OK || !strings.Contains(stdout, "No agents yet. OnQ needs none") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	if code, stdout, _ := runEnv(t, nil, "--data", empty, "agents", "list", "--json"); code != exit.OK || stdout != `{"agents":[]}`+"\n" {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	for _, args := range [][]string{{"agents"}, {"agents", "show"}, {"agents", "list", "x"}} {
		if code, _, stderr := runEnv(t, nil, append([]string{"--data", dir}, args...)...); code != exit.Usage || !strings.Contains(stderr, "Usage: onq agents list") {
			t.Errorf("%v: exit %d %s", args, code, stderr)
		}
	}
	bad := mcpData(t, "agents:\n  a:\n    url: http://x\n", nil)
	if code, _, stderr := runEnv(t, nil, "--data", bad, "agents", "list"); code != exit.Invalid || !strings.Contains(stderr, "config.yaml: agents.a.model: is required with url") {
		t.Errorf("exit %d %s", code, stderr)
	}
	if code, _, stderr := runEnv(t, nil, "--data", bad, "validate"); code != exit.Invalid || !strings.Contains(stderr, "agents.a.model") {
		t.Errorf("exit %d %s", code, stderr)
	}
	_, help, _ := runEnv(t, nil, "help")
	if !strings.Contains(help, "agents list [--json]") {
		t.Errorf("help does not list agents:\n%s", help)
	}
}

// validate names the configured agents, or says none is configured.
func TestValidateUnknownAgent(t *testing.T) {
	wf := "name: W\non:\n  webhook:\n    path: /hooks/w\nsteps:\n  - name: ask\n    agent:\n      use: helper\n      prompt: hi\n"
	dir := mcpData(t, "", map[string]string{"w": wf})
	code, stdout, _ := runEnv(t, nil, "--data", dir, "validate")
	if code != exit.Invalid || !strings.Contains(stdout, `agent.use: agent "helper" is not in config.yaml, which names no agents; add one under agents (see docs/INSTALL.md)`) {
		t.Errorf("exit %d %s", code, stdout)
	}
	// run refuses before anything starts, as validate would.
	if code, _, stderr := runEnv(t, nil, "--data", dir, "run", "w"); code != exit.Invalid || !strings.Contains(stderr, `agent "helper" is not in config.yaml`) {
		t.Errorf("exit %d %s", code, stderr)
	}
}

// A command agent and a url agent run in a workflow, the next step reads
// their answers, and a secret each one is given and echoes back never
// reaches the run output, show or the database.
func TestRunAgentsSecretsRedacted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.Unmarshal(b, &req)
		answer := fmt.Sprintf(`{"echo": %q, "auth": %q}`, req.Messages[len(req.Messages)-1].Content, r.Header.Get("Authorization"))
		resp, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": answer}}}})
		w.Write(resp)
	}))
	defer api.Close()
	config := fmt.Sprintf(`agents:
  shell:
    command: [sh, -c, 'printf "%%s|%%s" "$(cat)" "$TOKEN"; echo "stderr $TOKEN" >&2']
    env: {TOKEN: "${secrets.cmd_token}"}
  api:
    url: %s/v1
    model: test
    api_key: api_token
`, api.URL)
	wf := `name: Ask
on:
  webhook:
    path: /hooks/ask
steps:
  - name: cmd
    agent:
      use: shell
      prompt: Say ${trigger.word}
  - name: http
    agent:
      use: api
      prompt: Rate it
      input: {word: "${trigger.word}"}
      json: true
  - name: show
    command:
      argv: [echo, "${steps.cmd.text} / ${steps.http.json.echo}"]
`
	dir := mcpData(t, config, map[string]string{"ask": wf})
	payload := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(payload, []byte(`{"word": "hello"}`), 0o644)
	env := withData(map[string]string{
		"ONQ_SECRET_CMD_TOKEN": "cmd-secret-1b2c3d",
		"ONQ_SECRET_API_TOKEN": "api-secret-9z8y7x",
	}, dir)
	var all strings.Builder
	code, stdout, stderr := runEnv(t, env, "run", "ask", "--payload", payload)
	all.WriteString(stdout + stderr)
	if code != exit.OK {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	for _, args := range [][]string{{"show", "1", "--json"}, {"show", "1"}, {"--json", "run", "ask", "--payload", payload}} {
		_, o, e := runEnv(t, env, args...)
		all.WriteString(o + e)
	}
	_, js, _ := runEnv(t, env, "show", "1", "--json")
	for _, want := range []string{
		`"text":"Say hello|•••• ${secrets.cmd_token}"`,
		`Rate it\n\n{\n  \"word\": \"hello\"\n}`,
		`"auth":"Bearer •••• ${secrets.api_token}"`,
		`Say hello|•••• ${secrets.cmd_token} / Rate it`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("show --json lacks %s\n%s", want, js)
		}
	}
	out := all.String()
	db, _ := filepath.Glob(filepath.Join(dir, "onq.db*"))
	if len(db) == 0 {
		t.Fatal("no database file")
	}
	for _, f := range db {
		b, _ := os.ReadFile(f)
		out += string(b)
	}
	for _, s := range []string{"cmd-secret-1b2c3d", "api-secret-9z8y7x"} {
		if strings.Contains(out, s) {
			t.Errorf("secret %q appears in output or the database", s)
		}
	}

	// A failing agent: its standard error, with the secret, is in the error, redacted.
	fail := strings.Replace(config, `echo "stderr $TOKEN" >&2'`, `echo "refused $TOKEN" >&2; exit 3'`, 1)
	os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(fail), 0o644)
	code, stdout, stderr = runEnv(t, env, "run", "ask", "--payload", payload)
	if code != exit.RunFailed || !strings.Contains(stdout+stderr, `agent "shell" exited with code 3: refused •••• ${secrets.cmd_token}`) || strings.Contains(stdout+stderr, "cmd-secret-1b2c3d") {
		t.Errorf("exit %d\n%s%s", code, stdout, stderr)
	}
}
