package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

// historyRuns is the sequence of runs behind the history goldens;
// scripts/accept.sh runs the same sequence under the same test clock.
var historyRuns = []struct {
	workflow string
	code     int
}{
	{"command-fails", exit.RunFailed},
	{"retry-fails", exit.RunFailed},
	{"secret-echo", exit.OK},
	{"early-stop", exit.OK},
}

// withClock adds the fixed test clock to env.
func withClock(env map[string]string) map[string]string {
	out := map[string]string{TestClockEnv: "2026-11-30T09:00:00Z"}
	for k, v := range env {
		out[k] = v
	}
	return out
}

func skipWithoutShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixtures use sh")
	}
}

func TestHistoryGoldens(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	env := withClock(fixtureSecrets)
	for _, r := range historyRuns {
		if code, stdout, stderr := runEnv(t, env, "--data", dir, "run", r.workflow); code != r.code {
			t.Fatalf("run %s exit %d, want %d\n%s%s", r.workflow, code, r.code, stdout, stderr)
		}
	}
	code, stdout, stderr := runEnv(t, env, "--data", dir, "runs", "--json")
	if code != exit.OK {
		t.Fatalf("runs exit %d: %s", code, stderr)
	}
	golden(t, "runs.json", stdout)
	for _, id := range []string{"2", "3"} {
		code, stdout, stderr = runEnv(t, env, "--data", dir, "show", id, "--json")
		if code != exit.OK {
			t.Fatalf("show %s exit %d: %s", id, code, stderr)
		}
		golden(t, "show-"+id+".json", stdout)
	}
	// Text output shows local time; the script sets TZ=UTC for the same goldens.
	local := time.Local
	time.Local = time.UTC
	defer func() { time.Local = local }()
	_, stdout, _ = runEnv(t, env, "--data", dir, "runs")
	golden(t, "runs.txt", stdout)
	_, stdout, _ = runEnv(t, env, "--data", dir, "show", "2")
	golden(t, "show-2.txt", stdout)
}

func TestRetriesInRunAndShow(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	env := withClock(fixtureSecrets)
	code, stdout, _ := runEnv(t, env, "--data", dir, "run", "retry-fails")
	if code != exit.RunFailed {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{
		"failed   flaky   0.01s  attempt 1 of 3  exit code 1: still down",
		"attempt 3 of 3",
		"run retry-fails: failed in 6.07s (onq show 1)",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("run output lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "never") {
		t.Error("a step after the failure ran")
	}
	_, stdout, _ = runEnv(t, env, "--data", dir, "show", "1")
	for _, want := range []string{"run 1  retry-fails  failed", "attempt 2 of 3", `error    step "flaky": exit code 1: still down`} {
		if !strings.Contains(stdout, want) {
			t.Errorf("show output lacks %q:\n%s", want, stdout)
		}
	}
}

func TestRunsShowRerun(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	env := withClock(fixtureSecrets)
	payload := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(payload, []byte(`{"kind":"lead","note":"key token-for-tests-7f3a"}`), 0o600)
	if code, out, errs := runEnv(t, env, "--data", dir, "run", "early-stop", "--payload", payload); code != exit.OK {
		t.Fatalf("run: %d %s%s", code, out, errs)
	}
	runEnv(t, env, "--data", dir, "run", "command-fails")

	cases := []struct {
		name   string
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{"runs", []string{"runs"}, exit.OK, "failed     2  command-fails  ", ""},
		{"runs of one workflow", []string{"runs", "early-stop"}, exit.OK, "early-stop", ""},
		{"runs limit", []string{"runs", "--limit", "1"}, exit.OK, "command-fails", ""},
		{"runs bad limit", []string{"runs", "--limit", "0"}, exit.Usage, "", "Usage: onq runs"},
		{"runs of a workflow with none", []string{"runs", "nope"}, exit.OK, "No runs of nope yet", ""},
		{"show", []string{"show", "1"}, exit.OK, `payload  {"kind":"lead","note":"key •••• ${secrets.api_token}"}`, ""},
		{"show unknown", []string{"show", "99"}, exit.NotFound, "", "no run 99"},
		{"show not a number", []string{"show", "abc"}, exit.Usage, "", "not a run id"},
		{"show needs an id", []string{"show"}, exit.Usage, "", "Usage: onq show"},
		{"rerun unknown", []string{"rerun", "99"}, exit.NotFound, "", "no run 99"},
		{"rerun", []string{"rerun", "1"}, exit.OK, "rerun of run 1 with its stored payload; secret values in it were stored redacted", ""},
		{"rerun a failed run", []string{"rerun", "2"}, exit.RunFailed, "(onq show 4)", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := runEnv(t, env, append([]string{"--data", dir}, c.args...)...)
			if code != c.code || !strings.Contains(stdout, c.stdout) || !strings.Contains(stderr, c.stderr) {
				t.Errorf("exit %d (want %d)\nstdout %s\nstderr %s", code, c.code, stdout, stderr)
			}
		})
	}
	_, stdout, _ := runEnv(t, env, "--data", dir, "--json", "show", "3")
	if !strings.Contains(stdout, `"rerun_of":1`) || !strings.Contains(stdout, `"note":"key •••• ${secrets.api_token}"`) {
		t.Errorf("rerun of 1 is not marked, or its payload is not the stored one:\n%s", stdout)
	}
	_, stdout, _ = runEnv(t, env, "--data", dir, "runs")
	if !strings.Contains(stdout, "manual, rerun of 1") {
		t.Errorf("runs does not say which run was re-run:\n%s", stdout)
	}
}

// TestSecretNowhere plants a secret from the secrets file in a command's
// output, a URL, a header and a JSON body, and looks for it everywhere.
func TestSecretNowhere(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	const value = "file-secret-Q7v9x"
	wf := `name: Leak
on: {webhook: {path: /hooks/leak}}
steps:
  - name: echo
    command:
      shell: echo "out $V"; echo "err $V" >&2
      env: {V: "${secrets.planted}"}
  - name: call
    timeout: 2s
    http:
      method: POST
      url: http://127.0.0.1:1/x?key=${secrets.planted}
      headers: {Authorization: "Bearer ${secrets.planted}"}
      json: {token: "${secrets.planted}"}
`
	os.WriteFile(filepath.Join(dir, "workflows", "leak.yaml"), []byte(wf), 0o644)
	var stdin bytes.Buffer
	stdin.WriteString(value + "\n")
	var o, e bytes.Buffer
	code := Run([]string{"--data", dir, "secrets", "set", "planted"}, Env{
		Stdin: &stdin, Stdout: &o, Stderr: &e, Getenv: func(string) string { return "" },
	})
	if code != exit.OK {
		t.Fatalf("secrets set: %d %s", code, e.String())
	}
	var all strings.Builder
	for _, args := range [][]string{
		{"run", "leak"}, {"--json", "run", "leak"}, {"show", "1"}, {"--json", "show", "1"}, {"runs"}, {"--json", "runs"}, {"secrets", "list"},
	} {
		_, stdout, stderr := runEnv(t, nil, append([]string{"--data", dir}, args...)...)
		fmt.Fprintf(&all, "%s\n%s\n", stdout, stderr)
	}
	if !strings.Contains(all.String(), "•••• ${secrets.planted}") {
		t.Errorf("no redaction mark in the output:\n%s", all.String())
	}
	files, _ := filepath.Glob(filepath.Join(dir, "onq.db*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		all.Write(b)
	}
	if strings.Contains(all.String(), value) {
		t.Errorf("the secret appears in output or the database")
	}
}

func TestSecretsCommand(t *testing.T) {
	dir := t.TempDir()
	set := func(name, value string, env map[string]string) (int, string, string) {
		var o, e bytes.Buffer
		code := Run([]string{"--data", dir, "secrets", "set", name}, Env{
			Stdin: strings.NewReader(value), Stdout: &o, Stderr: &e, Getenv: func(k string) string { return env[k] },
		})
		return code, o.String(), e.String()
	}
	if code, _, stderr := set("api_key", "a-long-value\r\n", nil); code != exit.OK {
		t.Fatalf("set: %d %s", code, stderr)
	}
	f, err := secrets.OpenFile(filepath.Join(dir, secrets.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := f.Get("api_key"); v != "a-long-value" {
		t.Errorf("stored %q; the line end should be dropped", v)
	}
	cases := []struct {
		name, value string
		code        int
		stderr      string
	}{
		{"Bad-Name", "a-long-value", exit.Usage, "not a secret name"},
		{"short", "abc", exit.Error, "at least 8"},
		{"empty", "\n", exit.Error, "empty"},
	}
	for _, c := range cases {
		if code, _, stderr := set(c.name, c.value, nil); code != c.code || !strings.Contains(stderr, c.stderr) {
			t.Errorf("set %s: exit %d %s", c.name, code, stderr)
		}
	}
	if _, _, stderr := set("shadowed", "file-value-1", map[string]string{"ONQ_SECRET_SHADOWED": "x"}); !strings.Contains(stderr, "environment wins") {
		t.Errorf("no note that the environment wins: %q", stderr)
	}
	code, stdout, _ := runEnv(t, map[string]string{"ONQ_SECRET_FROM_ENV": "environment-value"}, "--data", dir, "secrets", "list")
	if code != exit.OK || stdout != "api_key\nfrom_env\nshadowed\n" {
		t.Errorf("list: %d %q", code, stdout)
	}
	if strings.Contains(stdout, "a-long-value") {
		t.Error("list printed a value")
	}
	code, stdout, _ = runEnv(t, nil, "--data", dir, "--json", "secrets", "list")
	if code != exit.OK || stdout != `{"secrets":["api_key","shadowed"]}`+"\n" {
		t.Errorf("list --json: %q", stdout)
	}
	if code, _, _ := runEnv(t, nil, "--data", dir, "secrets", "rm", "api_key"); code != exit.OK {
		t.Errorf("rm: %d", code)
	}
	if code, _, stderr := runEnv(t, nil, "--data", dir, "secrets", "rm", "api_key"); code != exit.NotFound || !strings.Contains(stderr, `no secret "api_key"`) {
		t.Errorf("rm twice: %d %s", code, stderr)
	}
	for _, args := range [][]string{{"secrets"}, {"secrets", "set"}, {"secrets", "set", "a", "value-on-the-command-line"}, {"secrets", "nope"}} {
		if code, _, _ := runEnv(t, nil, append([]string{"--data", dir}, args...)...); code != exit.Usage {
			t.Errorf("%v: exit %d, want usage", args, code)
		}
	}
	if runtime.GOOS != "windows" {
		os.Chmod(filepath.Join(dir, secrets.FileName), 0o640)
		code, _, stderr := runEnv(t, nil, "--data", dir, "secrets", "list")
		if code != exit.Error || !strings.Contains(stderr, "chmod 600") {
			t.Errorf("a group-readable file was used: %d %s", code, stderr)
		}
		code, _, _ = runEnv(t, fixtureSecrets, "--data", dir, "validate", repo("testdata", "workflows", "valid", "early-stop.yaml"))
		if code != exit.Error {
			t.Errorf("validate used a group-readable secrets file: exit %d", code)
		}
	}
}

func TestRerunResume(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	marker := filepath.Join(dir, "count")
	wf := `name: Resume
on: {webhook: {path: /hooks/resume}}
steps:
  - name: charge
    command:
      argv: [sh, -c, 'echo x >> "$1"; printf paid', sh, "` + marker + `"]
  - name: optional
    if: ${trigger.mode == "never"}
    command: {argv: [echo, skipped]}
  - name: finish
    if: ${steps.charge.ran && !steps.optional.ran}
    command:
      argv: [sh, -c, 'test "$1" = paid-good', sh, "${steps.charge.stdout}-${trigger.mode}"]
`
	if err := os.WriteFile(filepath.Join(dir, "workflows", "resume.yaml"), []byte(wf), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "payload.json")
	run := func(want int, args ...string) string {
		t.Helper()
		code, stdout, stderr := runEnv(t, nil, append([]string{"--data", dir}, args...)...)
		if code != want {
			t.Fatalf("%v: exit %d: %s %s", args, code, stdout, stderr)
		}
		return stdout
	}
	for _, mode := range []string{"bad", "good"} {
		if err := os.WriteFile(path, []byte(`{"mode":"`+mode+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if mode == "bad" {
			run(exit.RunFailed, "run", "resume", "--payload", path)
		}
	}
	run(exit.Invalid, "rerun", "1", "--from", "missing")
	run(exit.OK, "rerun", "1", "--payload", path)
	got := run(exit.OK, "show", "2", "--json")
	for _, v := range []string{`"rerun_of":1`, `"status":"reused"`, `"status":"skipped"`, `"paid-good"`} {
		if !strings.Contains(got, v) {
			t.Fatalf("missing %s in %s", v, got)
		}
	}
	run(exit.OK, "rerun", "2", "--from", "finish")
	if b, err := os.ReadFile(marker); err != nil || string(b) != "x\n" {
		t.Fatalf("repeated charge: %q %v", b, err)
	}
}
