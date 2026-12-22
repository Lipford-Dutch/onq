//go:build !windows

package fsutil

import "os"

// Rename replaces to with from, as os.Rename does.
func Rename(from, to string) error { return os.Rename(from, to) }
