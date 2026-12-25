package store

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/out"
)

// A start time can only be compared within one pid namespace. A run of another
// container is judged by its process id alone, unless the machine rebooted.
func TestRunsOfAnotherNamespace(t *testing.T) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Skip(err)
	}
	boot := strings.TrimSpace(string(b))
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		t.Skip(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	live, dead, own := os.Getppid(), cmd.Process.Pid, os.Getpid()
	for _, c := range []struct {
		name  string
		pid   int
		start string
		serve bool   // a new serve starts, not only a reader
		why   string // "" when the runs are left alone
	}{
		{"another namespace, live id", live, boot + "/pid:[1]/5", false, ""},
		{"another namespace, live id, serve", live, boot + "/pid:[1]/5", true, ""},
		{"another namespace, dead id", dead, boot + "/pid:[1]/5", false, fmt.Sprintf("process %d is gone", dead)},
		{"another namespace, own id", own, boot + "/pid:[1]/5", false, ""},
		{"another namespace, own id, serve", own, boot + "/pid:[1]/5", true, "earlier instance"},
		{"this namespace, another start", live, boot + "/" + ns + "/5", false, fmt.Sprintf("process %d is gone", live)},
		{"another boot", live, "another-boot/" + ns + "/5", false, fmt.Sprintf("process %d is gone", live)},
		{"another boot and namespace", live, "another-boot/pid:[1]/5", false, fmt.Sprintf("process %d is gone", live)},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			db := open(t, dir)
			twoRuns(t, db)
			if _, err := db.db.Exec(`UPDATE runs SET pid = ?, pid_start = ?`, c.pid, c.start); err != nil {
				t.Fatal(err)
			}
			db.Close()
			db = open(t, dir)
			if c.serve {
				if err := db.ReapOwn(); err != nil {
					t.Fatal(err)
				}
			}
			if c.why == "" {
				checkRuns(t, db, out.Running, "", out.Queued, "")
				return
			}
			checkRuns(t, db, out.Failed, "onq stopped before the run finished ("+c.why+")",
				out.Failed, "onq stopped before the run started ("+c.why+")")
		})
	}
}
