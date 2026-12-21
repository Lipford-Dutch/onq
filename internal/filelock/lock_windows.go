//go:build windows

package filelock

import (
	"os"
	"path/filepath"

	"github.com/Lipford-Dutch/onq/internal/winutil"
)

// Lock takes an exclusive lock beside path, creating its parent directory if
// needed, and returns a function that releases it.
func Lock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return winutil.LockSibling(path)
}
