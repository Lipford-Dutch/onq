//go:build unix

package steps

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
)

// A cancelled or timed-out step kills the agent and everything it started.
func TestAgentCancelKillsProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	agents := map[string]config.Agent{"slow": shAgent("sleep 31 & echo $! > "+pidFile+"; wait", nil)}
	ctx, cancel := context.WithCancel(agentCtx(agents, nil))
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
	_, err := (&Agent{MaxAnswer: 1024}).Run(ctx, map[string]any{"use": "slow", "prompt": "go"})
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
