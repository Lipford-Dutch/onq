//go:build unix

package cli

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// guards lists the pids of the guards in process group id.
func guards(t *testing.T, id int) []int {
	t.Helper()
	out, err := exec.Command("ps", "-axo", "pid=,pgid=,args=").Output()
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, line := range strings.Split(string(out), "\n") {
		var pid, pgid int
		if _, err := fmt.Sscan(line, &pid, &pgid); err == nil && pgid == id && strings.HasSuffix(strings.TrimSpace(line), " __mcp-guard") {
			pids = append(pids, pid)
		}
	}
	return pids
}

// A guard that is killed is replaced, so killing onq after it still leaves
// no server.
func TestMCPServeReplacesALostGuard(t *testing.T) {
	cmd, pids := blockedServe(t)
	first := guards(t, pids[0])
	if len(first) != 1 {
		t.Fatalf("guards of the server %d: %v, want one", pids[0], first)
	}
	syscall.Kill(first[0], syscall.SIGKILL)
	waitFor(t, "a new guard", func() bool {
		now := guards(t, pids[0])
		return len(now) == 1 && now[0] != first[0]
	})
	for _, pid := range pids {
		if syscall.Kill(pid, 0) != nil {
			t.Errorf("losing the guard stopped process %d", pid)
		}
	}
	cmd.Process.Kill()
	cmd.Wait()
	for _, pid := range pids {
		waitGone(t, pid)
	}
}
