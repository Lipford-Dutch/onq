//go:build unix

package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
)

// A guard kills nothing until onq has ordered it into a group: not when it is
// started by hand, and not when its pipes close before the order. In both it
// leads a group with a bystander in it, as the first command of a shell's
// pipeline does.
func TestGuardWithoutAnOrderKillsNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		pipes bool
		code  int
	}{{"by hand", false, 2}, {"no order", true, 0}} {
		t.Run(c.name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pid")
			cmd := exec.Command("/bin/sh", "-c", `sleep 60 3<&- 4>&- & echo $! >"$1"; exec "$0" `+guardArg+` </dev/null`, os.Args[0], pidFile)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var orders *os.File
			if c.pipes {
				ordersR, w, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				answers, answersW, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer answers.Close()
				defer ordersR.Close()
				defer answersW.Close()
				orders = w
				cmd.ExtraFiles = []*os.File{ordersR, answersW}
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if orders != nil {
				orders.Close()
			}
			cmd.Wait()
			if code := cmd.ProcessState.ExitCode(); code != c.code {
				t.Errorf("the guard ended with %s, want exit status %d", cmd.ProcessState, c.code)
			}
			b, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatal(err)
			}
			pid, _ := strconv.Atoi(string(bytes.TrimSpace(b)))
			time.Sleep(100 * time.Millisecond)
			if pid == 0 || !alive(pid) {
				t.Errorf("the bystander %d was killed", pid)
			}
		})
	}
}

// When an idle server ends, what it started and the guard end too, with no
// next call or Close to notice it.
func TestServerExitEmptiesItsGroup(t *testing.T) {
	srv, log := stdioServer(t, "-spawn")
	m := NewManager(map[string]config.MCPServer{"s": srv}, nil)
	defer m.Close()
	if _, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "hi"}); err != nil {
		t.Fatal(err)
	}
	server := logged(t, log, "handshake")[0]
	if pgid, err := syscall.Getpgid(server); err != nil || pgid != server {
		t.Errorf("the server is in group %d (%v), want its own, %d", pgid, err, server)
	}
	if err := syscall.Kill(server, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	assertGone(t, log)
	for deadline := time.Now().Add(3 * time.Second); !errors.Is(syscall.Kill(-server, 0), syscall.ESRCH); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("something is left in the server's group")
		}
	}
	if _, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "again"}); err != nil {
		t.Errorf("the next call: %v", err)
	}
}

// A new server's guard that is lost is replaced at once. Only when the next
// one is lost right away too does the third wait.
func TestLostGuardIsReplacedAtOnce(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	stop, err := startGroup(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { stop(); cmd.Wait() }()
	// next returns the group's guard once there is one other than last.
	next := func(last int) int {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			out, err := exec.Command("ps", "-axo", "pid=,pgid=,args=").Output()
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(out), "\n") {
				var pid, pgid int
				if _, err := fmt.Sscan(line, &pid, &pgid); err == nil && pgid == cmd.Process.Pid && pid != last && strings.HasSuffix(strings.TrimSpace(line), " "+guardArg) {
					return pid
				}
			}
		}
		t.Fatal("no new guard")
		return 0
	}
	first := next(0)
	lost := time.Now()
	syscall.Kill(first, syscall.SIGKILL)
	second := next(first)
	if d := time.Since(lost); d >= time.Second {
		t.Errorf("the first guard was replaced after %s", d)
	}
	again := time.Now()
	syscall.Kill(second, syscall.SIGKILL)
	next(second)
	if d := time.Since(again); again.Sub(lost) < 900*time.Millisecond && d < time.Second {
		t.Errorf("the second guard, lost right away too, was replaced after only %s", d)
	}
}
