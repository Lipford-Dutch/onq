package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadText(t *testing.T, body string) (Config, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(dir)
}

func TestLoadAgents(t *testing.T) {
	c, err := loadText(t, "agents:\n  claude:\n    command: [claude, -p]\n    env: {ANTHROPIC_API_KEY: \"${secrets.anthropic}\"}\n  local:\n    url: http://127.0.0.1:11434/v1\n    model: llama3.2\n    api_key: local_key\n    headers: {X-Team: ops}\n")
	if err != nil {
		t.Fatal(err)
	}
	if a := c.Agents["claude"]; a.Kind() != "command" || a.Env["ANTHROPIC_API_KEY"] != "${secrets.anthropic}" {
		t.Errorf("claude = %+v", a)
	}
	if a := c.Agents["local"]; a.Kind() != "url" || a.Model != "llama3.2" || a.APIKey != "local_key" || a.Headers["X-Team"] != "ops" {
		t.Errorf("local = %+v", a)
	}
}

func TestAgentErrors(t *testing.T) {
	cases := []struct{ config, want string }{
		{"agents:\n  Bad:\n    command: [x]\n", `agents.Bad: "Bad" must be lowercase`},
		{"agents:\n  a:\n    command: [x]\n    url: http://x\n    model: m\n", "agents.a: an agent has command or url, not both"},
		{"agents:\n  a: {}\n", "agents.a: needs command (a program that reads the prompt on standard input"},
		{"agents:\n  a:\n    command: [\"\"]\n", "agents.a.command[0]: must name a program to run"},
		{"agents:\n  a:\n    url: http://x\n", "agents.a.model: is required with url"},
		{"agents:\n  a:\n    command: [x]\n    model: m\n", "agents.a: model, api_key and headers are for a url; a command agent takes env"},
		{"agents:\n  a:\n    command: [x]\n    api_key: k\n", "agents.a: model, api_key and headers are for a url"},
		{"agents:\n  a:\n    url: http://x\n    model: m\n    env: {A: b}\n", "agents.a: env is for a command; a url agent takes model, api_key and headers"},
		{"agents:\n  a:\n    command: [x]\n    env: {1A: y}\n", `agents.a.env.1A: "1A" is not a variable name`},
		{"agents:\n  a:\n    command: [x]\n    env: {A: \"${trigger.x}\"}\n", "agents.a.env.A: ${trigger.x} is not allowed here"},
		{"agents:\n  a:\n    command: [x, \"${secrets.k\"]\n", "agents.a.command[1]: \"${secrets.k\" has ${ with no closing }"},
		{"agents:\n  a:\n    url: ftp://x\n    model: m\n", `agents.a.url: "ftp://x" is not an http or https URL`},
		{"agents:\n  a:\n    url: http://x\n    model: m\n    headers: {A: \"${steps.x}\"}\n", "agents.a.headers.A: ${steps.x} is not allowed here"},
		{"agents:\n  a:\n    url: http://x\n    model: m\n    api_key: \"${secrets.k}\"\n", "agents.a.api_key: names a secret; write k, not ${secrets.k}"},
		{"agents:\n  a:\n    url: http://x\n    model: m\n    api_key: sk-abc123\n", "agents.a.api_key: must be the name of a secret"},
		{"agents:\n  a:\n    url: http://x\n    model: m\n    timeout: 3s\n", "timeout"},
		{"agents:\n  a:\n    url: http://x\n    model: m\n    api_key: k\n    headers: {authorization: \"Bearer x\"}\n", "agents.a.headers.authorization: api_key sends the Authorization header; use api_key or the header, not both"},
		{"agents:\n  a:\n    url: http://x\n    model: m\n    api_key: k\n    headers: {AUTHORIZATION: x}\n", "agents.a.headers.AUTHORIZATION: api_key sends"},
		{"agents:\n  a: [x]\n", "line 2"},
	}
	for _, c := range cases {
		_, err := loadText(t, c.config)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), FileName+": ") {
			t.Errorf("%q: error %v, want %q", c.config, err, c.want)
		}
	}
}
