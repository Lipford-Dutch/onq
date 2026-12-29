//go:build unix

package fsutil

import (
	"os"
	"syscall"
)

// fileID tells a renamed-over file from the old one even when its size
// and time are the same.
func fileID(_ string, fi os.FileInfo) any {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return nil
}
