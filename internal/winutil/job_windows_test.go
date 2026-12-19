package winutil

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestJobKillsDescendants(t *testing.T) {
	switch os.Getenv("ONQ_JOB_TEST") {
	case "grandchild":
		time.Sleep(30 * time.Second)
		return
	case "child":
		child := exec.Command(os.Args[0], "-test.run=^TestJobKillsDescendants$")
		child.Env = append(os.Environ(), "ONQ_JOB_TEST=grandchild")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("ONQ_JOB_PID"), []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			t.Fatal(err)
		}
		child.Wait()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "pid")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestJobKillsDescendants$")
	cmd.Env = append(os.Environ(), "ONQ_JOB_TEST=child", "ONQ_JOB_PID="+path)
	cmd.Stderr = os.Stderr
	stop, err := Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var pid uint32
	for pid == 0 {
		if ctx.Err() != nil {
			t.Fatal("child never reported grandchild PID")
		}
		time.Sleep(20 * time.Millisecond)
		b, _ := os.ReadFile(path)
		fmt.Sscan(string(b), &pid)
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	cancel()
	cmd.Wait()
	if state, err := windows.WaitForSingleObject(h, 3000); err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("grandchild survived cancellation: %d %v", state, err)
	}
}
