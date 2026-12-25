package triggers

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// restart opens the history again and starts a new Service on it, in the
// order serve does.
func (f *fixture) restart() {
	f.t.Helper()
	db, err := store.Open(f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { db.Close() })
	if err := db.ReapOwn(); err != nil {
		f.t.Fatal(err)
	}
	f.db = db
	f.svc = f.service()
	f.svc.Start()
	f.t.Cleanup(func() { f.svc.Stop(0) })
}

// checkQueuedRun checks run 2, which waited behind run 1 when OnQ stopped:
// after the restart it has a terminal status and an error that says why, none
// of its steps ran, and only a new firing starts a step.
func (f *fixture) checkQueuedRun(status, reason string) {
	f.t.Helper()
	busy, err := f.db.Get(1)
	if err != nil {
		f.t.Fatal(err)
	}
	if busy.Status != out.Failed || busy.Error == "" || len(busy.Steps) != 1 {
		f.t.Errorf("the busy run after the restart: %s, error %q, %d steps", busy.Status, busy.Error, len(busy.Steps))
	}
	queued, err := f.db.Get(2)
	if err != nil {
		f.t.Fatal(err)
	}
	if queued.Status != status || !strings.Contains(queued.Error, reason) || queued.Finished.IsZero() {
		f.t.Errorf("the queued run after the restart: %s, error %q, finished %v; want %s, %q", queued.Status, queued.Error, queued.Finished, status, reason)
	}
	if len(queued.Steps) != 0 {
		f.t.Errorf("the queued run has %d steps, want none", len(queued.Steps))
	}

	// Anything started again by the restart would enter the gate first, or
	// hold the workflow busy so this firing waited.
	release()
	wf := loadWF(f.t, "block.yaml", fmt.Sprintf(blockHook, "overlap: queue\n"))
	fired, err := f.svc.Runner().Fire(wf, "webhook", map[string]any{"body": "third"})
	if err != nil || fired.ID != 3 || fired.Status != out.Running {
		f.t.Fatalf("a firing after the restart: %+v, %v", fired, err)
	}
	if got := entered(f.t); got != "third" {
		f.t.Errorf("step %q started after the restart", got)
	}
	if got, want := statuses(f.waitRuns("block", 3)), "failed "+status+" ok"; got != want {
		f.t.Errorf("runs %q, want %q", got, want)
	}
	if n := len(gate.entered); n != 0 {
		f.t.Errorf("%d more steps started after the restart", n)
	}
}

// fireTwo starts a run that holds its workflow busy and queues one behind it.
func fireTwo(t *testing.T, r *Runner) {
	t.Helper()
	wf := loadWF(t, "block.yaml", fmt.Sprintf(blockHook, "overlap: queue\n"))
	if fired, err := r.Fire(wf, "webhook", map[string]any{"body": "first"}); err != nil || fired.ID != 1 {
		t.Fatalf("first: %+v, %v", fired, err)
	}
	if got := entered(t); got != "first" {
		t.Fatalf("step %q started, want first", got)
	}
	if fired, err := r.Fire(wf, "webhook", map[string]any{"body": "second"}); err != nil || fired.ID != 2 || fired.Status != Queued {
		t.Fatalf("second: %+v, %v", fired, err)
	}
}

// TestQueuedRunAcrossRestart pins what becomes of a run waiting behind a busy
// one when OnQ stops and starts again: it is failed with the reason, or stays
// cancelled if someone cancelled it first, and it never runs.
func TestQueuedRunAcrossRestart(t *testing.T) {
	t.Run("stop", func(t *testing.T) {
		resetGate()
		f := newFixture(t, nil)
		fireTwo(t, f.svc.Runner())
		f.svc.Stop(50 * time.Millisecond)
		f.db.Close()
		f.restart()
		f.checkQueuedRun(out.Failed, "onq stopped before the run started")
	})
	t.Run("cancel then stop", func(t *testing.T) {
		resetGate()
		f := newFixture(t, nil)
		fireTwo(t, f.svc.Runner())
		if !f.svc.Runner().Cancel(2, "token:ci") {
			t.Fatal("the queued run was not cancelled")
		}
		f.svc.Stop(50 * time.Millisecond)
		f.db.Close()
		f.restart()
		f.checkQueuedRun(out.Cancelled, "cancelled by token:ci")
	})
	// After a hard stop only the next start can say what happened, and the old
	// server's process id may be another program's by then, or the new server's.
	for _, c := range []struct {
		name string
		pid  int // who has the old server's id now; 0: nobody
	}{
		{"kill", 0},
		{"kill, id now another program's", os.Getppid()},
		{"kill, id now the new server's", os.Getpid()},
	} {
		t.Run(c.name, func(t *testing.T) {
			switch runtime.GOOS {
			case "linux", "darwin", "windows":
			default:
				if c.pid == os.Getppid() {
					t.Skip("no process start times on " + runtime.GOOS)
				}
			}
			resetGate()
			f := newFixture(t, nil)
			f.db.Close()
			killWithQueuedRun(t, f.dir)
			if c.pid != 0 {
				reuseID(t, f.dir, c.pid)
			}
			f.restart()
			busy, err := f.db.Get(1)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(busy.Error, "onq stopped before the run finished (") {
				t.Errorf("the busy run's error %q", busy.Error)
			}
			f.checkQueuedRun(out.Failed, "onq stopped before the run started (")
		})
	}
}

// reuseID makes pid the process id of every run in dir's history, as if the
// system had since given the id of the process that stored them to pid.
func reuseID(t *testing.T, dir string, pid int) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE runs SET pid = ?`, pid); err != nil {
		t.Fatal(err)
	}
}

// killWithQueuedRun starts a copy of this test binary that holds one run busy
// with another queued behind it in dir's history, and kills it there.
func killWithQueuedRun(t *testing.T, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestQueuedRunHolder$")
	cmd.Env = append(os.Environ(), "ONQ_QUEUED_RUN_DIR="+dir)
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
	var said strings.Builder
	ready := false
	for sc := bufio.NewScanner(stdout); !ready && sc.Scan(); {
		said.WriteString(sc.Text() + "\n")
		ready = sc.Text() == "queued"
	}
	cmd.Process.Kill()
	cmd.Wait()
	if !ready {
		t.Fatalf("the copy never queued a run: %s", said.String())
	}
}

// TestQueuedRunHolder is the process killWithQueuedRun kills; it does nothing
// in a normal test run.
func TestQueuedRunHolder(t *testing.T) {
	dir := os.Getenv("ONQ_QUEUED_RUN_DIR")
	if dir == "" {
		t.Skip("only runs as a child of TestQueuedRunAcrossRestart")
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, dir: dir, clock: newFakeClock("2026-11-30T09:01:00Z"), log: &syncBuffer{}, db: db}
	fireTwo(t, f.service().Runner())
	fmt.Println("queued")
	io.Copy(io.Discard, os.Stdin)
}
