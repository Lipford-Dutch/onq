package store

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

// needStartTimes skips where OnQ cannot tell when a process started.
func needStartTimes(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		t.Skip("no process start times on " + runtime.GOOS)
	}
}

// twoRuns stores run 1, running its first step, and run 2, queued, both owned
// by this process.
func twoRuns(t *testing.T, db *DB) {
	t.Helper()
	red := secrets.NewRedactor(secrets.Map{})
	busy := db.Recorder(red, Meta{Trigger: "webhook"})
	res := &engine.Result{Workflow: "w", Started: time.Now()}
	busy.RunStarted(res)
	busy.StepStarted(res, engine.StepResult{Name: "slow", Kind: "command", Attempt: 1, Attempts: 3, Started: time.Now()})
	if err := busy.Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Recorder(red, Meta{Trigger: "webhook"}).ReserveQueued("w", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// checkRuns checks the statuses and errors of the runs twoRuns stored, and
// that nothing was added to them.
func checkRuns(t *testing.T, db *DB, busyStatus, busyError, queuedStatus, queuedError string) {
	t.Helper()
	for i, want := range []struct{ status, err string }{{busyStatus, busyError}, {queuedStatus, queuedError}} {
		run, err := db.Get(int64(i + 1))
		if err != nil {
			t.Fatal(err)
		}
		if run.Status != want.status || run.Error != want.err || run.Finished.IsZero() != (want.err == "") {
			t.Errorf("run %d: %s, error %q, finished %v; want %s, %q", run.ID, run.Status, run.Error, run.Finished, want.status, want.err)
		}
		if steps := 1 - i; len(run.Steps) != steps {
			t.Errorf("run %d has %d steps, want %d", run.ID, len(run.Steps), steps)
		} else if steps == 1 && (run.Steps[0].Status != want.status || run.Steps[0].Error != want.err) {
			t.Errorf("the step of run %d: %s, error %q; want %s, %q", run.ID, run.Steps[0].Status, run.Steps[0].Error, want.status, want.err)
		}
	}
	if runs, err := db.List(Filter{}); err != nil || len(runs) != 2 {
		t.Errorf("%d runs, %v; want the 2 stored", len(runs), err)
	}
}

// setPID gives every run to process pid, keeping the start time stored for
// this one: what is left when pid was this process's id and is now another's.
func setPID(t *testing.T, db *DB, pid int) {
	t.Helper()
	if _, err := db.db.Exec(`UPDATE runs SET pid = ?`, pid); err != nil {
		t.Fatal(err)
	}
}

// A run whose process id now belongs to another live program is failed. The
// parent of the test process is that program.
func TestReusedProcessID(t *testing.T) {
	needStartTimes(t)
	dir := t.TempDir()
	db := open(t, dir)
	twoRuns(t, db)
	setPID(t, db, os.Getppid())
	db.Close()
	db = open(t, dir)
	gone := fmt.Sprintf("(process %d is gone)", os.Getppid())
	checkRuns(t, db, out.Failed, "onq stopped before the run finished "+gone, out.Failed, "onq stopped before the run started "+gone)
}

// A new serve can have the old one's id, as in a container, where it is always
// process 1. Opening the history leaves runs under its own id alone; ReapOwn,
// which only serve calls, fails them.
func TestReusedOwnProcessID(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir)
	twoRuns(t, db)
	if _, err := db.db.Exec(`UPDATE runs SET pid_start = 'another start'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db = open(t, dir)
	checkRuns(t, db, out.Running, "", out.Queued, "")
	if err := db.ReapOwn(); err != nil {
		t.Fatal(err)
	}
	checkRuns(t, db, out.Failed, "onq stopped before the run finished (earlier instance)",
		out.Failed, "onq stopped before the run started (earlier instance)")
}

// The runs of another onq that is still working are left alone, by opening
// the history and by a serve starting, until that onq is gone.
func TestLiveProcessKeepsItsRuns(t *testing.T) {
	if dir := os.Getenv("ONQ_STORE_OWNER"); dir != "" {
		twoRuns(t, open(t, dir))
		fmt.Println("stored")
		io.Copy(io.Discard, os.Stdin)
		return
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLiveProcessKeepsItsRuns$")
	cmd.Env = append(os.Environ(), "ONQ_STORE_OWNER="+dir)
	stdin, err := cmd.StdinPipe() // held open: the copy ends by itself if this process goes
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	sc := bufio.NewScanner(stdout)
	if !sc.Scan() || sc.Text() != "stored" {
		t.Fatalf("the copy said %q, want stored", sc.Text())
	}
	db := open(t, dir)
	if err := db.ReapOwn(); err != nil {
		t.Fatal(err)
	}
	checkRuns(t, db, out.Running, "", out.Queued, "")

	cmd.Process.Kill()
	cmd.Wait()
	gone := fmt.Sprintf("(process %d is gone)", cmd.Process.Pid)
	checkRuns(t, db, out.Failed, "onq stopped before the run finished "+gone, out.Failed, "onq stopped before the run started "+gone)
}

// Runs stored by an onq that kept only the process id are judged by the id
// alone: left while it is live, failed when it is gone.
func TestRunsWithoutStartTime(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir)
	twoRuns(t, db)
	setPID(t, db, os.Getppid())
	// Back to the history as version 13 left it.
	for _, q := range []string{`ALTER TABLE runs DROP COLUMN pid_start`, `DELETE FROM migrations WHERE version >= 14`} {
		if _, err := db.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	db = open(t, dir)
	checkRuns(t, db, out.Running, "", out.Queued, "")

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	setPID(t, db, cmd.Process.Pid)
	gone := fmt.Sprintf("(process %d is gone)", cmd.Process.Pid)
	checkRuns(t, db, out.Failed, "onq stopped before the run finished "+gone, out.Failed, "onq stopped before the run started "+gone)
}

func TestProcessStart(t *testing.T) {
	needStartTimes(t)
	own := processStart(os.Getpid())
	if own == "" || strings.ContainsAny(own, " \n") || own != processStart(os.Getpid()) || own != ownStart() {
		t.Errorf("this process started at %q, then %q; stored %q", own, processStart(os.Getpid()), ownStart())
	}
	if parent := processStart(os.Getppid()); parent == "" || parent == own {
		t.Errorf("the parent started at %q, this process at %q", parent, own)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	// Windows keeps an ended process's times readable while anything still
	// holds a handle to it, so there only processGone is asked.
	if got := processStart(cmd.Process.Pid); got != "" && runtime.GOOS != "windows" {
		t.Errorf("a process that is gone started at %q", got)
	}
	if !processGone(cmd.Process.Pid, own) {
		t.Errorf("process %d has ended and is not told gone", cmd.Process.Pid)
	}
}
