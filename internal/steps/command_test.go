package steps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func skipOnWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX tools")
	}
}

func TestCommandRun(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("ONQ_SECRET_HIDDEN", "must-not-leak")
	dir := t.TempDir()
	c := &Command{MaxOutput: 1024}
	cases := []struct {
		name     string
		in       map[string]any
		wantErr  string
		wantCode int64
		stdout   string
		stderr   string
	}{
		{"argv passed unchanged, no shell", map[string]any{
			"argv": []any{"printf", "%s|", "a b", `c"d`, "'e'", "$HOME", "*"},
		}, "", 0, `a b|c"d|'e'|$HOME|*|`, ""},
		{"shell line", map[string]any{"shell": "echo $((1+2)) | tr 3 x"}, "", 0, "x\n", ""},
		{"exit code fails", map[string]any{"argv": []any{"sh", "-c", "echo oops >&2; exit 3"}}, "exit code 3: oops", 3, "", "oops\n"},
		{"exit code allowed", map[string]any{"argv": []any{"sh", "-c", "exit 4"}, "allow_failure": true}, "", 4, "", ""},
		{"working directory", map[string]any{"argv": []any{"pwd", "-P"}, "dir": dir}, "", 0, "", ""},
		{"environment", map[string]any{
			"shell": `echo "$GREETING:${ONQ_SECRET_HIDDEN:-unset}"`, "env": map[string]any{"GREETING": "hi"},
		}, "", 0, "hi:unset\n", ""},
		{"output over the cap", map[string]any{"shell": "head -c 2000 /dev/zero"}, "stdout is over the 1 KiB limit", 0, "", ""},
		{"no such program", map[string]any{"argv": []any{"onq-no-such-program"}}, "not found", 0, "", ""},
		{"argv item not text", map[string]any{"argv": []any{"echo", int64(1)}}, "argv[1]: must be text", 0, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := c.Run(context.Background(), tc.in)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("error: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("error %v, want %q", err, tc.wantErr)
			}
			out, _ := raw.(map[string]any)
			if out == nil {
				return
			}
			if out["exit_code"] != tc.wantCode {
				t.Errorf("exit_code = %v, want %d", out["exit_code"], tc.wantCode)
			}
			if tc.stdout != "" && out["stdout"] != tc.stdout {
				t.Errorf("stdout = %q, want %q", out["stdout"], tc.stdout)
			}
			if tc.stderr != "" && out["stderr"] != tc.stderr {
				t.Errorf("stderr = %q, want %q", out["stderr"], tc.stderr)
			}
			if tc.name == "working directory" {
				want, _ := filepath.EvalSymlinks(dir)
				if got := strings.TrimSpace(out["stdout"].(string)); got != want {
					t.Errorf("pwd = %q, want %q", got, want)
				}
			}
		})
	}
}

func TestCommandCancelledKillsProcess(t *testing.T) {
	skipOnWindows(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := (&Command{MaxOutput: 1024}).Run(ctx, map[string]any{"argv": []any{"sleep", "30"}})
	if err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("error %v, want stopped", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s; the process was not killed", d)
	}
}

func TestStop(t *testing.T) {
	k, _ := Lookup("stop")
	out, err := k.Run(context.Background(), "not a lead")
	if !errors.Is(err, ErrStop) {
		t.Fatalf("error %v, want ErrStop", err)
	}
	if out.(map[string]any)["reason"] != "not a lead" {
		t.Errorf("out = %v", out)
	}
}

func TestCheckMap(t *testing.T) {
	cfg := &Node{Kind: MapNode, Line: 1, Keys: []string{"url", "nope", "headers"}, Map: map[string]*Node{
		"url":     {Value: int64(3), Line: 2},
		"nope":    {Value: "x", Line: 3},
		"headers": {Kind: MapNode, Line: 4, Keys: []string{"A"}, Map: map[string]*Node{"A": {Value: true, Line: 5}}},
	}}
	errs := (&HTTP{}).Check(cfg)
	var got []string
	for _, e := range errs {
		got = append(got, e.Field+": "+e.Message)
	}
	want := []string{
		"url: must be text, not a number; put it in quotes",
		`nope: unknown key "nope"; the keys are allow_failure, form, headers, json, method and url`,
		"headers.A: must be text, not true or false; put it in quotes",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// alive reports whether pid still runs, waiting up to two seconds for it
// to go; a killed process may take a moment to be reaped.
func alive(pid int) bool {
	for i := 0; i < 40; i++ {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

// A cancelled step kills everything it started, not only its first process.
func TestCommandCancelKillsProcessGroup(t *testing.T) {
	skipOnWindows(t)
	for _, form := range []string{"shell", "argv"} {
		t.Run(form, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pid")
			line := "sleep 31 & echo $! > " + pidFile + "; wait"
			in := map[string]any{"shell": line}
			if form == "argv" {
				in = map[string]any{"argv": []any{"sh", "-c", line}}
			}
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				for i := 0; i < 100; i++ {
					if b, _ := os.ReadFile(pidFile); len(b) > 0 {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				cancel()
			}()
			start := time.Now()
			_, err := (&Command{MaxOutput: 1024}).Run(ctx, in)
			if err == nil || !strings.Contains(err.Error(), "stopped") {
				t.Fatalf("error %v, want stopped", err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("took %s", d)
			}
			b, _ := os.ReadFile(pidFile)
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatalf("no pid written: %q", b)
			}
			if alive(pid) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("background process %d outlived the cancelled step", pid)
			}
		})
	}
}

// A process the step left running in the background is killed when the
// step ends, and does not hold the step open.
func TestCommandLeavesNothingBehind(t *testing.T) {
	skipOnWindows(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	start := time.Now()
	_, err := (&Command{MaxOutput: 1024}).Run(context.Background(), map[string]any{
		"shell": "sleep 31 & echo $! > " + pidFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid == 0 || alive(pid) {
		if pid > 0 {
			syscall.Kill(pid, syscall.SIGKILL)
		}
		t.Errorf("background process %d outlived the step", pid)
	}
}
