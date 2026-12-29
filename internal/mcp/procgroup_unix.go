//go:build unix

package mcp

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// startGroup starts cmd as the leader of a process group of its own and
// returns what kills everything left in the group, once. A guard joins the
// group: a copy of onq that kills it when this process ends however it ends,
// SIGKILL included. What leaves the group is out of its reach.
func startGroup(cmd *exec.Cmd) (func(), error) {
	guard := startGuard() // first, so the server is unguarded only for a moment
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		guard.release()
		return nil, err
	}
	g := &group{id: cmd.Process.Pid}
	// Without a guard, as when no more processes can be started, the group is
	// still stopped by everything but a hard kill of onq.
	if guard.join(g.id) {
		go g.keep(guard)
	}
	return g.stop, nil
}

type group struct {
	id      int // the server's pid
	mu      sync.Mutex
	stopped bool
}

// stop kills every process left in the group, the guard with them.
func (g *group) stop() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.stopped {
		g.stopped = true
		syscall.Kill(-g.id, syscall.SIGKILL)
	}
}

// keep puts a new guard in the group each time the one there is lost, at
// once unless they are lost one right after another.
func (g *group) keep(guard *guard) {
	for rapid := 0; ; {
		began := time.Now()
		guard.wait()
		if time.Since(began) >= time.Second {
			rapid = 0
		} else if rapid++; rapid > 1 {
			time.Sleep(time.Second) // something kills them as they come
		}
		g.mu.Lock() // a stop during this would miss the guard on its way in
		if g.stopped {
			g.mu.Unlock()
			return
		}
		guard = startGuard()
		joined := guard.join(g.id)
		g.mu.Unlock()
		if !joined {
			return
		}
	}
}

// guardArg, alone on the command line, makes this program a guard.
const guardArg = "__mcp-guard"

// A guard gets two pipes that only onq holds the other ends of: on orders it
// reads the group to join, and on answers it says it is ready, then that it
// has joined. It kills nothing before that, and it is the end of orders that
// tells it onq is gone.
const (
	guardOrders  = 3
	guardAnswers = 4
)

type guard struct {
	cmd     *exec.Cmd
	orders  *os.File
	answers *os.File
}

// startGuard returns a guard that is ready for its order, or nil when there
// cannot be one.
func startGuard() *guard {
	exe := "/proc/self/exe" // this program even after its file is replaced
	if runtime.GOOS != "linux" {
		var err error
		if exe, err = os.Executable(); err != nil {
			return nil
		}
	}
	ordersR, orders, err := os.Pipe()
	if err != nil {
		return nil
	}
	defer ordersR.Close()
	answers, answersW, err := os.Pipe()
	if err != nil {
		orders.Close()
		return nil
	}
	defer answersW.Close()
	cmd := exec.Command(exe, guardArg)
	cmd.Dir, cmd.Env = "/", []string{} // it holds no folder and no secret
	cmd.ExtraFiles = []*os.File{ordersR, answersW}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	g := &guard{cmd: cmd, orders: orders, answers: answers}
	if cmd.Start() != nil {
		orders.Close()
		answers.Close()
		return nil
	}
	answersW.Close() // so that a guard that ends is seen at once
	if !g.answered() {
		g.release()
		return nil
	}
	return g
}

// answered waits for the guard's next answer.
func (g *guard) answered() bool {
	g.answers.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := io.ReadFull(g.answers, make([]byte, 1))
	return err == nil
}

// join orders the guard into group id and reports whether it is there. A
// guard that is not is released.
func (g *guard) join(id int) bool {
	if g == nil {
		return false
	}
	if _, err := fmt.Fprintln(g.orders, id); err == nil && g.answered() {
		return true
	}
	g.release()
	return false
}

// wait returns when the guard has ended.
func (g *guard) wait() {
	g.cmd.Wait()
	g.orders.Close()
	g.answers.Close()
}

// release ends a guard that is in no group.
func (g *guard) release() {
	if g != nil {
		g.cmd.Process.Kill()
		g.wait()
	}
}

// The guard runs from init, so it works in any program with this package,
// a test binary included, and before that program does anything.
func init() {
	if len(os.Args) == 2 && os.Args[1] == guardArg {
		runGuard()
	}
}

func runGuard() {
	for _, fd := range []int{guardOrders, guardAnswers} {
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
			fmt.Fprintln(os.Stderr, "onq: "+guardArg+" is only for onq to start")
			os.Exit(2)
		}
	}
	signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	orders, answers := bufio.NewReader(os.NewFile(guardOrders, "orders")), os.NewFile(guardAnswers, "answers")
	answers.Write([]byte{1})
	order, err := orders.ReadString('\n')
	if err != nil {
		os.Exit(0) // onq is gone, or changed its mind
	}
	id, err := strconv.Atoi(strings.TrimSpace(order))
	if err != nil || id <= 1 || syscall.Setpgid(0, id) != nil || syscall.Getpgrp() != id {
		os.Exit(2) // not in the group, so its own is not to be killed
	}
	answers.Write([]byte{1})
	answers.Close()
	io.Copy(io.Discard, orders)
	syscall.Kill(0, syscall.SIGKILL)
	os.Exit(0)
}
