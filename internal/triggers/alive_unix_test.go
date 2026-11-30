//go:build unix

package triggers

import "syscall"

// processAlive reports whether pid exists; a zombie counts, so callers poll.
func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
