package cli

import (
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/winutil"
)

func waitGone(t *testing.T, pid int) {
	t.Helper()
	for i := 0; winutil.ProcessAlive(pid); i++ {
		if i > 150 {
			t.Fatalf("process %d is still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
