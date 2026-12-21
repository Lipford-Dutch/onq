//go:build windows

package filelock

import (
	"os"
	"path/filepath"
	"time"

	"github.com/Lipford-Dutch/onq/internal/winutil"
)

// Lock takes an exclusive lock beside path, creating its parent directory if
// needed and retrying without blocking until Timeout elapses.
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
		if time.Now().After(deadline) {
			return nil, ErrBusy
		}
		time.Sleep(retryInterval)
	}
}
