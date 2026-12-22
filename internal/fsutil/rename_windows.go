package fsutil

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// Rename replaces to with from, as os.Rename does, retrying for a moment:
// indexers and virus scanners can briefly open a file without delete sharing.
func Rename(from, to string) error {
	for delay := 10 * time.Millisecond; ; delay *= 2 {
		err := os.Rename(from, to)
		if delay > 160*time.Millisecond || (!errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED)) {
			return err
		}
		time.Sleep(delay)
	}
}
