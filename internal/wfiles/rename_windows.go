package wfiles

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// Indexers and virus scanners can briefly open a file without delete sharing.
func rename(from, to string) error {
	for delay := 10 * time.Millisecond; ; delay *= 2 {
		err := os.Rename(from, to)
		if delay > 160*time.Millisecond || (!errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED)) {
			return err
		}
		time.Sleep(delay)
	}
}
