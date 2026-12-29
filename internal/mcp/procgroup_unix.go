//go:build unix

package mcp

import (
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
)

// startGroup starts cmd in a process group of its own and returns what kills
// everything left in it. The group's leader is a guard, a copy of onq that
// kills the group when this process ends however it ends, SIGKILL included.
// cmd joins the group before it runs, so there is no moment without a guard.
func startGroup(cmd *exec.Cmd) (func(), error) {
	g := startGuard()
	if g == nil {
		// Without a guard, as when no process can be started, cmd leads the
		// group itself and is still stopped by everything but a hard kill.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return func() { killGroup(cmd) }, cmd.Start()
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: g.cmd.Process.Pid}
	if err := cmd.Start(); err != nil {
		g.stop()
		return nil, err
	}
	return g.stop, nil
}

// killGroup kills every process left in the group cmd leads.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// guardArg, alone on the command line, makes this program a guard.
const guardArg = "__mcp-guard"

type guard struct {
	cmd  *exec.Cmd
	pipe io.Closer // the guard waits for this to close; only this process holds it
	once sync.Once
}

// startGuard returns a running guard, or nil when there cannot be one.
func startGuard() *guard {
	exe := "/proc/self/exe" // this program even after its file is replaced
	if runtime.GOOS != "linux" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return nil
		}
	}
	cmd := exec.Command(exe, guardArg)
	cmd.Dir, cmd.Env = "/", []string{} // it holds no folder and no secret
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	ready, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil
	}
	if cmd.Start() != nil {
		return nil
	}
	g := &guard{cmd: cmd, pipe: in}
	if _, err := io.ReadFull(ready, make([]byte, 1)); err != nil {
		g.stop()
		return nil
	}
	return g
}

// stop kills the group, the guard with it. The guard is waited for only
// here, so its id cannot come to name another group before.
func (g *guard) stop() {
	g.once.Do(func() {
		killGroup(g.cmd)
		g.pipe.Close()
		g.cmd.Wait()
	})
}

// The guard runs from init, so it works in any program with this package,
// a test binary included, and before that program does anything.
func init() {
	if len(os.Args) != 2 || os.Args[1] != guardArg {
		return
	}
	if syscall.Getpgrp() != os.Getpid() {
		os.Exit(2) // started by hand: the group is not its own to kill
	}
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	os.Stdout.Write([]byte{1})
	os.Stdout.Close()
	io.Copy(io.Discard, os.Stdin)
	syscall.Kill(0, syscall.SIGKILL)
	os.Exit(0)
}
