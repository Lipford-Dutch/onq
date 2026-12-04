package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// fixtureSecrets are the secrets the valid fixtures use; accept.sh sets the same.
var fixtureSecrets = map[string]string{
	"ONQ_SECRET_CHAT_WEBHOOK": "https://chat.example.com/hook",
	"ONQ_SECRET_API_TOKEN":    "token-for-tests-7f3a",
	"ONQ_SECRET_HOOK_TOKEN":   "hook-token-for-tests",
}

// runEnv runs the CLI with env as both Getenv and Environ.
func runEnv(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var o, e bytes.Buffer
	code := Run(args, Env{
		Stdout: &o, Stderr: &e,
		Getenv: func(k string) string { return env[k] },
		Environ: func() []string {
			var kv []string
			for k, v := range env {
				kv = append(kv, k+"="+v)
			}
			return kv
		},
		Version: "test",
	})
	return code, o.String(), e.String()
}

func repo(parts ...string) string {
	return filepath.Join(append([]string{"..", ".."}, parts...)...)
}

// golden compares got with testdata/golden/<name>, or rewrites it with -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := repo("testdata", "golden", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/cli -update to create it)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs\ngot:  %s\nwant: %s", name, got, want)
	}
}

func TestValidateGoldens(t *testing.T) {
	files, _ := filepath.Glob(repo("testdata", "workflows", "invalid", "*.yaml"))
	if len(files) < 15 {
		t.Fatalf("want at least 15 invalid fixtures, have %d", len(files))
	}
	env := withData(fixtureSecrets, dataDir(t))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".yaml")
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := runEnv(t, env, "validate", "--json", f)
			if code != exit.Invalid {
				t.Errorf("exit %d, want %d (%s)", code, exit.Invalid, stderr)
			}
			golden(t, filepath.Join("validate", name+".json"), stdout)
		})
	}
}

// withData returns env plus ONQ_DATA=dir.
func withData(env map[string]string, dir string) map[string]string {
	out := map[string]string{"ONQ_DATA": dir}
	for k, v := range env {
		out[k] = v
	}
	return out
}

// dataDir makes a data folder holding the valid fixtures and the config
// that names the MCP servers and agents they use.
func dataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var cfg []byte
	for _, name := range []string{"mcp-servers.yaml", "agents.yaml"} {
		b, err := os.ReadFile(repo("testdata", "config", name))
		if err != nil {
			t.Fatal(err)
		}
		cfg = append(cfg, b...)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(repo("testdata", "workflows", "valid", "*.yaml"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wfDir, filepath.Base(f)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestListGolden(t *testing.T) {
	code, stdout, stderr := runEnv(t, fixtureSecrets, "--data", dataDir(t), "list", "--json")
	if code != exit.OK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	golden(t, "list.json", stdout)
}

func TestValidateAll(t *testing.T) {
	dir := dataDir(t)
	code, stdout, _ := runEnv(t, fixtureSecrets, "--data", dir, "validate")
	if code != exit.OK || strings.Count(stdout, ": ok\n") < 9 {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	// Without the secrets, the workflows that use them are invalid.
	code, stdout, _ = runEnv(t, nil, "--data", dir, "validate")
	if code != exit.Invalid || !strings.Contains(stdout, `step "post": http.url: secret "chat_webhook" is not defined`) {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	// A config.yaml with an unknown key is an error.
	os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("colour: blue\n"), 0o644)
	if code, _, stderr := runEnv(t, fixtureSecrets, "--data", dir, "validate"); code != exit.Invalid || !strings.Contains(stderr, "colour") {
		t.Errorf("exit %d %s", code, stderr)
	}
}

func TestValidateText(t *testing.T) {
	code, stdout, _ := runEnv(t, fixtureSecrets, "validate", repo("testdata", "workflows", "invalid", "undefined-secret.yaml"))
	want := "undefined-secret.yaml: step \"post\": http.url: secret \"chat\" is not defined (line 9)\nfailed: 1 error\n"
	if code != exit.Invalid || stdout != want {
		t.Errorf("exit %d\n%q\nwant\n%q", code, stdout, want)
	}
}

func TestCommandErrors(t *testing.T) {
	dir := dataDir(t)
	cases := []struct {
		name   string
		args   []string
		code   int
		stderr string
	}{
		{"unknown slug", []string{"--data", dir, "run", "nope"}, exit.NotFound, `no workflow "nope"`},
		{"no data folder", []string{"--data", filepath.Join(dir, "missing"), "list"}, exit.NotFound, "onq init"},
		{"run needs a workflow", []string{"run"}, exit.Usage, "Usage: onq run"},
		{"validate takes one", []string{"validate", "a", "b"}, exit.Usage, "Usage: onq validate"},
		{"init needs a dir", []string{"init"}, exit.Usage, "Usage: onq init"},
		{"run an invalid workflow", []string{"run", repo("testdata", "workflows", "invalid", "no-step-kind.yaml")}, exit.Invalid, "has no kind"},
		{"bad payload", []string{"--data", dir, "run", "early-stop", "--payload", repo("go.mod")}, exit.Error, "not valid JSON"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, _, stderr := runEnv(t, fixtureSecrets, c.args...)
			if code != c.code || !strings.Contains(stderr, c.stderr) {
				t.Errorf("exit %d stderr %q, want %d and %q", code, stderr, c.code, c.stderr)
			}
		})
	}
}

func TestInitThenRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the sample uses echo")
	}
	dir := filepath.Join(t.TempDir(), "data")
	code, stdout, stderr := runEnv(t, nil, "init", dir)
	if code != exit.OK || !strings.Contains(stdout, "hello.yaml") {
		t.Fatalf("init exit %d: %s %s", code, stdout, stderr)
	}
	if code, _, stderr := runEnv(t, nil, "init", dir); code != exit.Error || !strings.Contains(stderr, "already a data folder") {
		t.Errorf("second init exit %d %s", code, stderr)
	}
	if code, stdout, _ := runEnv(t, nil, "--data", dir, "validate"); code != exit.OK {
		t.Errorf("sample does not validate:\n%s", stdout)
	}
	code, stdout, stderr = runEnv(t, nil, "--data", dir, "run", "hello")
	if code != exit.OK {
		t.Fatalf("run exit %d\n%s%s", code, stdout, stderr)
	}
	for _, want := range []string{"ok       greet", "skipped  nothing_said", "ok       repeat", "run hello: ok in "} {
		if !strings.Contains(stdout, want) {
			t.Errorf("run output lacks %q:\n%s", want, stdout)
		}
	}
}

func TestRunJSONAndRedaction(t *testing.T) {
	dir := dataDir(t)
	code, stdout, stderr := runEnv(t, fixtureSecrets, "--data", dir, "--json", "run", "secret-echo")
	if code != exit.OK {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, fixtureSecrets["ONQ_SECRET_API_TOKEN"]) {
		t.Errorf("the secret appears in run output:\n%s", stdout)
	}
	var res struct {
		Status string `json:"status"`
		Steps  []struct {
			Name   string         `json:"name"`
			Status string         `json:"status"`
			Output map[string]any `json:"output"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatal(err)
	}
	if res.Status != "ok" || len(res.Steps) != 3 {
		t.Fatalf("%+v", res)
	}
	if got := res.Steps[0].Output["stdout"]; got != "token is •••• ${secrets.api_token}\n" {
		t.Errorf("stdout = %q", got)
	}
	if got := res.Steps[1].Output["stdout"]; got != "env token is •••• ${secrets.api_token}\n" {
		t.Errorf("stdout = %q", got)
	}
}

func TestRunFailedAndPayload(t *testing.T) {
	dir := dataDir(t)
	code, stdout, _ := runEnv(t, fixtureSecrets, "--data", dir, "run", "command-fails")
	if code != exit.RunFailed || !strings.Contains(stdout, "failed   fails") || !strings.Contains(stdout, "exit code 3: going wrong") || strings.Contains(stdout, "never") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	payload := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(payload, []byte(`{"body": {"kind": "lead", "name": "Ann"}}`), 0o644)
	code, stdout, _ = runEnv(t, fixtureSecrets, "--data", dir, "run", "early-stop", "--payload", payload)
	if code != exit.OK || !strings.Contains(stdout, "skipped  not_a_lead") || !strings.Contains(stdout, "ok       greet") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	code, stdout, _ = runEnv(t, fixtureSecrets, "--data", dir, "run", "early-stop")
	if code != exit.OK || !strings.Contains(stdout, "stopped the run: not a lead") || !strings.Contains(stdout, "run early-stop: skipped") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
}

func TestEmptySecretIsUndefined(t *testing.T) {
	env := map[string]string{"ONQ_SECRET_CHAT": ""}
	code, stdout, _ := runEnv(t, env, "validate", repo("testdata", "workflows", "invalid", "undefined-secret.yaml"))
	if code != exit.Invalid || !strings.Contains(stdout, `secret "chat" is not defined`) {
		t.Errorf("exit %d\n%s", code, stdout)
	}
}

// Times in --json are UTC whatever the machine's zone.
func TestRunJSONTimesAreUTC(t *testing.T) {
	saved := time.Local
	time.Local = time.FixedZone("EST", -5*3600)
	defer func() { time.Local = saved }()
	code, stdout, stderr := runEnv(t, fixtureSecrets, "--data", dataDir(t), "--json", "run", "early-stop")
	if code != exit.OK {
		t.Fatalf("exit %d %s", code, stderr)
	}
	var res struct {
		Started string `json:"started"`
	}
	json.Unmarshal([]byte(stdout), &res)
	if ts, err := time.Parse(time.RFC3339, res.Started); err != nil || !strings.HasSuffix(res.Started, "Z") || ts.IsZero() {
		t.Errorf("started = %q, want RFC 3339 in UTC", res.Started)
	}
}

// The config init writes is valid as written, and valid with every
// commented example switched on, so the example keys are real ones.
func TestSampleConfigLoads(t *testing.T) {
	for _, uncomment := range []bool{false, true} {
		var lines []string
		for _, l := range strings.Split(sampleConfig, "\n") {
			if uncomment && (strings.HasPrefix(l, "#   ") || strings.HasPrefix(l, "# mcp_servers:") ||
				strings.HasPrefix(l, "# listen:") || strings.HasPrefix(l, "# max_") || strings.HasPrefix(l, "# shutdown_grace:")) {
				l = strings.TrimPrefix(l, "# ")
			}
			lines = append(lines, l)
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := config.Load(dir)
		if err != nil {
			t.Fatalf("uncommented=%v: %v", uncomment, err)
		}
		if uncomment && (c.ListenAddr() != config.DefaultListen || c.MCPServers["everything"].Command == nil) {
			t.Errorf("the example keys were not read: %+v", c)
		}
	}
}
