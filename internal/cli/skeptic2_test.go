package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

// A refused `secrets set` leaves nothing behind: no data folder, no lock.
func TestSecretsSetRefusedCreatesNothing(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home, "LocalAppData": filepath.Join(home, "AppData", "Local")}
	for _, c := range []struct{ name, value string }{
		{"zz", "v"}, // too short
		{"zz", ""},  // empty
		{"Bad-Name", "longenough-value"},
	} {
		var o, e bytes.Buffer
		code := Run([]string{"secrets", "set", c.name}, Env{
			Stdin: strings.NewReader(c.value), Stdout: &o, Stderr: &e,
			Getenv: func(k string) string { return env[k] },
		})
		if code == exit.OK {
			t.Fatalf("secrets set %s accepted %q", c.name, c.value)
		}
		entries, _ := os.ReadDir(home)
		if len(entries) != 0 {
			var names []string
			filepath.Walk(home, func(p string, _ os.FileInfo, _ error) error { names = append(names, p); return nil })
			t.Fatalf("secrets set %s %q left %v", c.name, c.value, names)
		}
	}
}

// `onq help <command>` prints that command's usage, not the general help.
func TestHelpCommand(t *testing.T) {
	code, stdout, _ := run(t, nil, false, "help", "tokens")
	if code != exit.OK || !strings.HasPrefix(stdout, "Usage: onq tokens create|list|revoke") || !strings.Contains(stdout, "-scopes") {
		t.Errorf("help tokens: exit %d\n%s", code, stdout)
	}
	if strings.Contains(stdout, "Commands:") {
		t.Errorf("help tokens printed the general help:\n%s", stdout)
	}
	if code, _, stderr := run(t, nil, false, "help", "nope"); code != exit.Usage || !strings.Contains(stderr, `unknown command "nope"`) {
		t.Errorf("help nope: exit %d %s", code, stderr)
	}
}

// One token and one idempotency key start one run, over REST and MCP alike.
func TestIdempotencyKeySharedByRESTAndMCP(t *testing.T) {
	skipWithoutShell(t)
	data := webData(t)
	tokLive, err := tokens.OpenLive(filepath.Join(data, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var plain string
	if _, err := tokLive.Update(func(s *tokens.Set) error {
		_, plain, err = s.Add(tokens.CreateOptions{Name: "runner", Scopes: []tokens.Scope{tokens.ScopeRun}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"ONQ_SECRET_MCP_TOKEN": "serve-mcp-token-9988"}
	for k, v := range fixtureSecrets {
		env[k] = v
	}
	base, _, stop := startServe(t, data, env)
	defer stop()

	req, _ := http.NewRequest("POST", base+"/api/v1/workflows/hi/run", strings.NewReader(`{"payload":{"body":{"word":"x"}}}`))
	req.Header.Set("Authorization", "Bearer "+plain)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "k1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var rest struct {
		RunID int64 `json:"run_id"`
	}
	json.NewDecoder(resp.Body).Decode(&rest)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || rest.RunID == 0 {
		t.Fatalf("REST run: %d %+v", resp.StatusCode, rest)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "idem-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:             base + "/mcp",
		HTTPClient:           &http.Client{Transport: bearerRT{token: plain}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("MCP connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{
		Name:      "run_workflow",
		Arguments: map[string]any{"slug": "hi", "payload": map[string]any{"body": map[string]any{"word": "x"}}, "idempotency_key": "k1"},
	})
	if err != nil || res.IsError {
		t.Fatalf("run_workflow: %v %+v", err, res)
	}
	var mcpOut struct {
		RunID int64 `json:"run_id"`
	}
	b, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(b, &mcpOut)
	if mcpOut.RunID != rest.RunID {
		t.Fatalf("MCP with the same key started run %d, REST run %d", mcpOut.RunID, rest.RunID)
	}
}

// A name with control or bidirectional characters is refused, and what a
// run's error holds prints escaped in runs and show, never raw.
func TestControlCharactersInCLI(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	os.WriteFile(filepath.Join(dir, "workflows", "hostile.yaml"), []byte("name: Hostile\non: {webhook: {path: /hooks/hostile}}\nsteps:\n  - name: echo\n    command: {argv: [sh, -c, 'printf \"\\033[31mRED \\342\\200\\256evil\\007\" >&2; exit 3']}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "workflows", "oldname.yaml"), []byte("name: \"old \\u001b[31mname \\u202eevil\"\non: {webhook: {path: /hooks/old}}\nsteps:\n  - name: s\n    stop: ok\n"), 0o644)
	code, stdout, _ := runEnv(t, nil, "--data", dir, "validate", "oldname")
	if code != exit.Invalid || !strings.Contains(stdout, "oldname.yaml: name: holds a control or bidirectional character (U+001B); use plain text (line 1)") {
		t.Fatalf("validate oldname: %d %s", code, stdout)
	}
	runEnv(t, nil, "--data", dir, "run", "hostile")
	var all strings.Builder
	for _, args := range [][]string{{"list"}, {"runs"}, {"show", "1"}} {
		_, stdout, stderr := runEnv(t, nil, append([]string{"--data", dir}, args...)...)
		all.WriteString(stdout + stderr)
		if args[0] == "show" && !strings.Contains(stdout, `\u001b[31mRED \u202eevil\u0007`) {
			t.Errorf("show does not print the error escaped:\n%s", stdout)
		}
	}
	for _, raw := range []string{"\x1b", "\x07", "\u202e"} {
		if strings.Contains(all.String(), raw) {
			t.Errorf("CLI output holds %q raw:\n%s", raw, all.String())
		}
	}
}
