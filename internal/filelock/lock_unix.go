//go:build unix

// Package filelock provides a cross-process exclusive lock on a sibling
// "<path>.lock" file so concurrent updates from the CLI and serve serialize.
package filelock

import (
	"os"
	"path/filepath"
	"syscall"
)

// Lock takes an exclusive lock beside path, creating its parent directory if
// needed, and returns a function that releases it.
func Lock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
