package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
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
	if code != exit.Invalid || !strings.Contains(stdout, "oldname.yaml: name: holds a control, bidirectional or invisible character (U+001B); use plain text (line 1)") {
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

// A re-run with a stored payload never hands a step a value the history
// did not keep (#85), and its plan says what it will really do (#89).
func TestRerunMaskedPayloadAndPlan(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	scratch := t.TempDir()
	flag, sent := filepath.Join(scratch, "flag"), filepath.Join(scratch, "hdr2out")
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(dir, "workflows", name+".yaml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file := func(name, text string) string {
		p := filepath.Join(scratch, name)
		os.WriteFile(p, []byte(text), 0o600)
		return p
	}
	// The report's hdr2.yaml: b fails until the flag exists, then send
	// passes the API key header on.
	write("hdr2", `name: Hdr2
on: {webhook: {path: /hooks/hdr2}}
steps:
  - name: b
    command: {argv: [test, -f, `+flag+`]}
  - name: send
    command: {argv: [sh, -c, 'echo "K=$0" >> `+sent+`', '${trigger.headers["x-api-key"]}']}
`)
	// A masked signature header nobody reads.
	write("quiet", `name: Quiet
on: {webhook: {path: /hooks/quiet}}
steps:
  - name: b
    command: {argv: [test, -f, `+flag+`]}
  - name: echo
    command: {argv: [echo, '${trigger.body.word}']}
`)
	write("each", `name: Each
on: {webhook: {path: /hooks/each}}
steps:
  - name: each
    for_each: ${trigger.body.items}
    command: {argv: [sh, -c, 'test $0 != c || test -f `+flag+`', '${item}']}
`)
	// What history stores for a webhook with a credential header.
	stored := file("stored.json", `{"headers":{"x-api-key":"•••• (not stored)","webhook-signature":"•••• (not stored)"},"body":{"word":"hi"}}`)
	for _, wf := range []string{"hdr2", "quiet"} {
		if code, o, e := runEnv(t, nil, "--data", dir, "run", wf, "--payload", stored); code != exit.RunFailed {
			t.Fatalf("run %s: %d %s%s", wf, code, o, e)
		}
	}
	os.WriteFile(flag, nil, 0o600)
	countRuns := func() int {
		_, stdout, _ := runEnv(t, nil, "--data", dir, "--json", "runs")
		return strings.Count(stdout, `"id":`)
	}

	refusal := `cannot re-run: step "send": its input uses a value the history did not keep (trigger.headers["x-api-key"]): re-run with a payload that has it (` + "`--payload <file>`)"
	for _, args := range [][]string{{"rerun", "1", "--check"}, {"rerun", "1"}, {"rerun", "1", "--all"}, {"rerun", "1", "--all", "--check"}} {
		before := countRuns()
		code, stdout, stderr := runEnv(t, nil, append([]string{"--data", dir}, args...)...)
		if code != exit.Invalid || !strings.Contains(stderr, refusal) {
			t.Errorf("%v: exit %d\nstdout %s\nstderr %s", args, code, stdout, stderr)
		}
		if countRuns() != before {
			t.Errorf("%v started a run", args)
		}
	}
	if b, _ := os.ReadFile(sent); len(b) > 0 {
		t.Fatalf("the masked value reached a step: %q", b)
	}
	// A new payload with the value runs, and says nothing about redaction.
	code, stdout, stderr := runEnv(t, nil, "--data", dir, "rerun", "1", "--payload", file("real.json", `{"headers":{"x-api-key":"realkey-ABCDEF-123"}}`))
	if b, _ := os.ReadFile(sent); code != exit.OK || string(b) != "K=realkey-ABCDEF-123\n" || strings.Contains(stdout, "stored redacted") {
		t.Errorf("rerun with a payload: %d %q\n%s%s", code, b, stdout, stderr)
	}
	// A masked header no step reads re-runs, with the note.
	code, stdout, stderr = runEnv(t, nil, "--data", dir, "rerun", "2")
	if code != exit.OK || !strings.Contains(stdout, "rerun of run 2 with its stored payload; secret values in it were stored redacted and stay so") {
		t.Errorf("quiet rerun: %d\n%s%s", code, stdout, stderr)
	}

	// The for_each plan.
	os.Remove(flag)
	if code, o, e := runEnv(t, nil, "--data", dir, "run", "each", "--payload", file("abc.json", `{"body":{"items":["a","b","c"]}}`)); code != exit.RunFailed {
		t.Fatalf("run each: %d %s%s", code, o, e)
	}
	id := strconv.Itoa(countRuns())
	// No mask in this payload: no note.
	code, stdout, _ = runEnv(t, nil, "--data", dir, "rerun", id, "--check")
	if code != exit.OK || !strings.Contains(stdout, "keeps items 0 and 1 of each and runs the others") {
		t.Errorf("check same list: %d\n%s", code, stdout)
	}
	code, stdout, _ = runEnv(t, nil, "--data", dir, "rerun", id, "--check", "--payload", file("def.json", `{"body":{"items":["d","e","f"]}}`))
	if code != exit.OK || !strings.Contains(stdout, "runs every item of each: its list differs from run "+id+"'s") || strings.Contains(stdout, "keeps") {
		t.Errorf("check other list: %d\n%s", code, stdout)
	}
	os.WriteFile(flag, nil, 0o600)
	code, stdout, _ = runEnv(t, nil, "--data", dir, "rerun", id)
	if code != exit.OK || strings.Contains(stdout, "stored redacted") {
		t.Errorf("rerun of a clean payload printed the redaction note: %d\n%s", code, stdout)
	}
}

// A refused resume does not first say it reuses the outputs it refuses.
func TestRerunCheckRefusedSaysNoReuse(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	os.WriteFile(filepath.Join(dir, "workflows", "leaky.yaml"), []byte(`name: Leaky
on: {webhook: {path: /hooks/leaky}}
steps:
  - name: plain
    command: {argv: [echo, hello]}
  - name: login
    command: {argv: [echo, "${secrets.api_token}"]}
  - name: b
    command: {argv: ["false"]}
`), 0o644)
	runEnv(t, fixtureSecrets, "--data", dir, "run", "leaky")
	code, stdout, stderr := runEnv(t, fixtureSecrets, "--data", dir, "rerun", "1", "--check")
	if code != exit.Invalid || strings.Contains(stdout, "login\n") || !strings.Contains(stdout, "reuses the stored output of plain\n") || !strings.Contains(stderr, `"login" (a secret in it was redacted)`) {
		t.Errorf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
}

// onq init's second line says --data only when ONQ_DATA does not already
// name the folder.
func TestInitTryItLine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	code, stdout, _ := run(t, map[string]string{"ONQ_DATA": dir}, false, "init", dir)
	if code != exit.OK || !strings.HasSuffix(stdout, "\nTry it: onq run hello\n") {
		t.Errorf("init with ONQ_DATA: %d\n%s", code, stdout)
	}
	other := filepath.Join(t.TempDir(), "other")
	code, stdout, _ = run(t, map[string]string{"ONQ_DATA": dir}, false, "init", other)
	if code != exit.OK || !strings.HasSuffix(stdout, "\nTry it: onq --data "+other+" run hello\n") {
		t.Errorf("init of another folder: %d\n%s", code, stdout)
	}
}

// --check refuses a step that transforms a masked value (N1) and lists an
// on_failure step that would read one (N8).
func TestRerunCheckByDependence(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	os.WriteFile(filepath.Join(dir, "workflows", "b64.yaml"), []byte(`name: B64
on: {webhook: {path: /hooks/b64}}
steps:
  - name: b
    command: {argv: ["false"]}
  - name: send
    command: {argv: [echo, '${"Basic " + base64.encode(bytes("user:" + trigger.headers["x-api-key"]))}']}
`), 0o644)
	os.WriteFile(filepath.Join(dir, "workflows", "onf.yaml"), []byte(`name: Onf
on: {webhook: {path: /hooks/onf}}
steps:
  - name: b
    command: {argv: ["false"]}
on_failure:
  - name: alert
    command: {argv: [echo, '${trigger.headers["x-api-key"]}']}
`), 0o644)
	p := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(p, []byte(`{"headers":{"x-api-key":"•••• (not stored)"}}`), 0o600)
	runEnv(t, nil, "--data", dir, "run", "b64", "--payload", p)
	runEnv(t, nil, "--data", dir, "run", "onf", "--payload", p)
	code, _, stderr := runEnv(t, nil, "--data", dir, "rerun", "1", "--check")
	if code != exit.Invalid || !strings.Contains(stderr, `step "send": its input uses a value the history did not keep (trigger.headers["x-api-key"])`) {
		t.Errorf("b64 --check: %d %s", code, stderr)
	}
	code, stdout, _ := runEnv(t, nil, "--data", dir, "rerun", "2", "--check")
	if code != exit.OK || !strings.Contains(stdout, `on_failure step "alert" would fail if a step fails: its input uses a value the history did not keep (trigger.headers["x-api-key"])`) {
		t.Errorf("onf --check: %d %s", code, stdout)
	}
}

// rerun --check treats the mark of a redacted secret as one only when that
// secret exists.
func TestRerunCheckSecretMark(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	os.WriteFile(filepath.Join(dir, "workflows", "note.yaml"), []byte(`name: Note
on: {webhook: {path: /hooks/note}}
steps:
  - name: b
    command: {argv: ["false"]}
  - name: say
    command: {argv: [echo, '${trigger.body.note}']}
`), 0o644)
	p := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(p, []byte(`{"body":{"note":"•••• ${secrets.foo}"}}`), 0o600)
	runEnv(t, nil, "--data", dir, "run", "note", "--payload", p)
	if code, _, stderr := runEnv(t, nil, "--data", dir, "rerun", "1", "--all", "--check"); code != exit.OK {
		t.Errorf("no secret foo: %d %s", code, stderr)
	}
	env := map[string]string{"ONQ_SECRET_FOO": "foo-value-long"}
	if code, _, stderr := runEnv(t, env, "--data", dir, "rerun", "1", "--all", "--check"); code != exit.Invalid || !strings.Contains(stderr, "(trigger.body.note)") {
		t.Errorf("with secret foo: %d %s", code, stderr)
	}
}
