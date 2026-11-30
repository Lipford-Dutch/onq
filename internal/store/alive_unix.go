//go:build unix

package store

import "syscall"

// processAlive reports whether a process with this id exists. EPERM means
// it exists but belongs to another user.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}
