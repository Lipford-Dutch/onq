//go:build windows

package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"

	"github.com/Lipford-Dutch/onq/internal/winutil"
)

// Lock takes an exclusive lock beside path, creating its parent directory if
// needed and retrying without blocking on lock contention until Timeout elapses.
func Lock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(Timeout)
	for {
		f, err := winutil.Lock(path+".lock", false)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, ErrBusy
		}
		time.Sleep(retryInterval)
	}
}
