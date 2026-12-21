package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

// lockedBuffer is a stderr that serve's goroutines may write while a test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// startServe runs serve on a free port and returns its address, its log,
// and a function that stops it and returns its exit code.
func startServe(t *testing.T, data string, env map[string]string) (string, *lockedBuffer, func() int) {
	t.Helper()
	return startServeOn(t, data, env, "127.0.0.1:0")
}

// startServeOn is startServe listening on listen. The address it returns
// is always reachable on this machine.
func startServeOn(t *testing.T, data string, env map[string]string, listen string) (string, *lockedBuffer, func() int) {
	t.Helper()
	logs := &lockedBuffer{}
	c := &Context{Args: []string{"--listen", listen}, DataFlag: data, Env: testEnv(env, logs)}
	sigs := make(chan os.Signal, 2)
	codes := make(chan int, 1)
	go func() { codes <- c.serve(sigs) }()
	addr := regexp.MustCompile(`event=listening addr=(\S+)`)
	var m []string
	deadline := time.Now().Add(10 * time.Second)
	for m = addr.FindStringSubmatch(logs.String()); m == nil; m = addr.FindStringSubmatch(logs.String()) {
		select {
		case code := <-codes:
			t.Fatalf("serve exited %d: %s", code, logs)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not start: %s", logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopped := false
	stop := func() int {
		if stopped {
			return exit.OK
		}
		stopped = true
		sigs <- os.Interrupt
		code := <-codes
		close(sigs)
		return code
	}
	t.Cleanup(func() { stop() })
	addrPort := m[1]
	if _, port, err := net.SplitHostPort(addrPort); err == nil && !strings.HasPrefix(addrPort, "127.") {
		addrPort = "127.0.0.1:" + port
	}
	return "http://" + addrPort, logs, stop
}

func testEnv(env map[string]string, stderr io.Writer) Env {
	return Env{
		Stdout: io.Discard, Stderr: stderr,
		Getenv: func(k string) string { return env[k] },
		Environ: func() []string {
			var kv []string
			for k, v := range env {
				kv = append(kv, k+"="+v)
			}
			return kv
		},
		Version: "test",
	}
}

func TestServe(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	hook := "name: Hook\non:\n  webhook:\n    path: /hooks/hi\n    secret: hook_token\nsteps:\n  - name: say\n    command:\n      argv: [echo, \"${trigger.body.word}\"]\n"
	os.WriteFile(filepath.Join(data, "workflows", "hi.yaml"), []byte(hook), 0o644)
	os.WriteFile(filepath.Join(data, "workflows", "bad.yaml"), []byte("name: Bad\n"), 0o644)
	base, logs, stop := startServe(t, data, fixtureSecrets)

	resp, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	var health map[string]any
	json.NewDecoder(resp.Body).Decode(&health)
	resp.Body.Close()
	if resp.StatusCode != 200 || health["version"] != "test" || health["workflows"] != 1.0 || health["invalid"] != 1.0 || health["status"] != "degraded" || health["ok"] != true || len(health) != 7 {
		t.Fatalf("healthz %d %v", resp.StatusCode, health)
	}
	if !strings.Contains(logs.String(), `event=invalid workflow=bad`) {
		t.Errorf("the invalid workflow was not logged: %s", logs)
	}

	post := func(secret string) *http.Response {
		req, _ := http.NewRequest("POST", base+"/hooks/hi", strings.NewReader(`{"word":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-OnQ-Secret", secret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if r := post("wrong"); r.StatusCode != 401 {
		t.Errorf("wrong secret: %d", r.StatusCode)
	}
	if r := post(fixtureSecrets["ONQ_SECRET_HOOK_TOKEN"]); r.StatusCode != 202 {
		t.Fatalf("right secret: %d", r.StatusCode)
	}

	// A second serve on the same data folder refuses and names the first.
	second := &lockedBuffer{}
	c := &Context{Args: []string{"--listen", "127.0.0.1:0"}, DataFlag: data, Env: testEnv(fixtureSecrets, second)}
	if code := c.serve(make(chan os.Signal)); code != exit.Error || !strings.Contains(second.String(), fmt.Sprintf("process %d", os.Getpid())) {
		t.Errorf("second serve: exit %d, %s", code, second)
	}

	// onq run beside a running serve is allowed, and runs shows both.
	waitRuns := func(n int) string {
		var stdout string
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			_, stdout, _ = runEnv(t, fixtureSecrets, "--data", data, "runs", "--json")
			if strings.Count(stdout, `"status":"ok"`) == n {
				return stdout
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("want %d ok runs: %s", n, stdout)
		return ""
	}
	waitRuns(1)
	payload := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(payload, []byte(`{"body": {"word": "by hand"}}`), 0o644)
	if code, _, stderr := runEnv(t, fixtureSecrets, "--data", data, "run", "hi", "--payload", payload); code != exit.OK {
		t.Fatalf("run beside serve: %d %s", code, stderr)
	}
	out := waitRuns(2)
	if resp, body := get(t, browser(), base+"/metrics"); resp.StatusCode != 200 || !strings.Contains(body, `onq_runs_total{status="ok"} 1`) || !strings.Contains(body, "onq_workflows_invalid 1") {
		t.Errorf("metrics %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(out, `"trigger":"webhook"`) || !strings.Contains(out, `"trigger":"manual"`) {
		t.Errorf("runs: %s", out)
	}

	if code := stop(); code != exit.OK {
		t.Errorf("stop exited %d", code)
	}
	log := logs.String()
	if !strings.Contains(log, "event=stopping signal=interrupt") || !strings.Contains(log, "event=stopped") {
		t.Errorf("log: %s", log)
	}
	if strings.Contains(log, fixtureSecrets["ONQ_SECRET_HOOK_TOKEN"]) || strings.Contains(log, "hello") {
		t.Errorf("a secret or a payload is in the log: %s", log)
	}
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		if !regexp.MustCompile(`^time=\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z event=[a-z-]+( |$)`).MatchString(line) {
			t.Errorf("log line not in the key=value form: %q", line)
		}
	}
	// The lock went with it: serve starts again.
	_, _, stop = startServe(t, data, fixtureSecrets)
	stop()
}

func TestServeNeedsWorkflowsFolder(t *testing.T) {
	logs := &lockedBuffer{}
	c := &Context{Args: []string{"--listen", "127.0.0.1:0"}, DataFlag: t.TempDir(), Env: testEnv(nil, logs)}
	if code := c.serve(make(chan os.Signal)); code != exit.NotFound {
		t.Errorf("exit %d: %s", code, logs)
	}
}

// serve gives runs the agents in config.yaml, and validates agent steps
// against them: a webhook run asks the agent, and a workflow naming an
// agent that is not configured is invalid.
func TestServeAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	os.WriteFile(filepath.Join(data, "config.yaml"), []byte("agents:\n  upper:\n    command: [tr, a-z, A-Z]\n"), 0o644)
	ask := "name: Ask\non:\n  webhook:\n    path: /hooks/ask\nsteps:\n  - name: ask\n    agent:\n      use: upper\n      prompt: ${trigger.body.word}\n"
	os.WriteFile(filepath.Join(data, "workflows", "ask.yaml"), []byte(ask), 0o644)
	os.WriteFile(filepath.Join(data, "workflows", "other.yaml"), []byte(strings.Replace(ask, "use: upper", "use: lower", 1)), 0o644)
	base, logs, _ := startServe(t, data, nil)
	resp, err := http.Post(base+"/hooks/ask", "application/json", strings.NewReader(`{"word":"quiet words"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 202 {
		t.Fatalf("status %d: %s", resp.StatusCode, logs)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, stdout, _ := runEnv(t, nil, "--data", data, "show", "1", "--json")
		if strings.Contains(stdout, `"text":"QUIET WORDS"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent step did not answer: %s\n%s", stdout, logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "event=invalid workflow=other") {
		t.Errorf("the workflow naming an unknown agent was not refused: %s", logs)
	}
}

func TestServeStopsOnStdinEOF(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "workflows"), 0o700); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	c := &Context{Args: []string{"--listen", "127.0.0.1:0", "--stop-on-stdin-eof"}, DataFlag: dir, Env: testEnv(nil, logs)}
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()
	c.Env.Stdin = r
	sigs := make(chan os.Signal)
	defer close(sigs)
	codes := make(chan int, 1)
	go func() { codes <- c.serve(sigs) }()
	go func() { w.Write([]byte("still running")); w.Close() }()
	select {
	case code := <-codes:
		if code != exit.OK || !strings.Contains(logs.String(), "stdin-eof") || !strings.Contains(logs.String(), "event=stopped") {
			t.Fatalf("exit %d: %s", code, logs)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("serve did not stop: %s", logs)
	}
}

func TestServeLockReopens(t *testing.T) {
	dir := t.TempDir()
	release, err := lockDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := lockDataDir(dir); err == nil {
		second()
		release()
		t.Fatal("second serve acquired a live lock")
	}
	release()
	release, err = lockDataDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestMetricsAuthAndHealth(t *testing.T) {
	data := t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "workflows"), 0755); err != nil {
		t.Fatal(err)
	}
	const token = "private-scrape-token"
	base, _, stop := startServe(t, data, map[string]string{"ONQ_SECRET_WEB_PASSWORD": "test-password", "ONQ_SECRET_MCP_TOKEN": token})
	defer stop()
	c := browser()
	if resp, body := get(t, c, base+"/healthz"); resp.StatusCode != 200 || !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("health %d %s", resp.StatusCode, body)
	}
	if resp, _ := get(t, c, base+"/metrics"); resp.StatusCode != 401 {
		t.Fatalf("without token: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest("GET", base+"/metrics", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" || bytes.Contains(body, []byte(token)) {
		t.Fatalf("metrics %d %s", resp.StatusCode, body)
	}
	for _, line := range []string{"# TYPE onq_runs_total counter", `onq_runs_total{status="failed"} 0`, "onq_runs_in_progress 0", "onq_workflows_loaded 0", "# TYPE onq_uptime_seconds gauge"} {
		if !strings.Contains(string(body), line+"\n") {
			t.Errorf("missing %q in %s", line, body)
		}
	}
}

func TestServeNetworkPoll(t *testing.T) {
	data := t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "workflows"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), []byte("network: {allow_private: false}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "workflows", "sensitive.yaml"), []byte(`name: Sensitive
on:
  poll:
    url: http://127.0.0.1:8377/private
    every: 10s
    items: ${response.body.items}
steps:
  - name: done
    stop: ok
`), 0600); err != nil {
		t.Fatal(err)
	}
	base, logs, stop := startServe(t, data, nil)
	defer stop()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if strings.Contains(logs.String(), "network policy blocked") {
			_, body := get(t, browser(), base+"/healthz")
			if !strings.Contains(body, `"poll_errors":1`) || !strings.Contains(body, `"status":"degraded"`) || strings.Contains(body, "sensitive") || strings.Contains(body, "private") || strings.Contains(body, "blocked") {
				t.Fatal(body)
			}
			if code, _, stderr := runEnv(t, nil, "healthcheck", "--url", base); code != exit.OK {
				t.Fatal(stderr)
			}
			return
		}
	}
	t.Fatal(logs.String())
}

func TestServeGitSecretsWarning(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	data := t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "workflows"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), []byte("git_commit_on_save: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = data
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	_, logs, stop := startServe(t, data, nil)
	stop()
	if !strings.Contains(logs.String(), "git-warning") || !strings.Contains(logs.String(), ".gitignore") {
		t.Fatalf("expected git-warning in serve logs, got:\n%s", logs.String())
	}

	// Once secrets is ignored, serve emits no git-warning.
	if err := os.WriteFile(filepath.Join(data, ".gitignore"), []byte("secrets\n"), 0644); err != nil {
		t.Fatal(err)
	}
	_, logs2, stop2 := startServe(t, data, nil)
	stop2()
	if strings.Contains(logs2.String(), "git-warning") {
		t.Fatalf("unexpected git-warning when secrets is in .gitignore:\n%s", logs2.String())
	}
}
