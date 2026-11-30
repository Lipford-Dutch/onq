//go:build unix

package cli

import (
	"syscall"
	"testing"
	"time"
)

// waitGone fails unless process pid exits within a few seconds.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	for i := 0; syscall.Kill(pid, 0) == nil; i++ {
		if i > 150 {
			t.Fatalf("process %d is still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
