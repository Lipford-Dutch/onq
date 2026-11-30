//go:build unix

package engine

import "syscall"

// processAlive reports whether pid is a running process (not a zombie
// waiting to be reaped counts as running too, so callers poll).
func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
