//go:build unix

package secrets

import (
	"fmt"
	"os"
	"syscall"
)

// CheckAccess refuses a file that another user owns or that other users
// can read or write.
func CheckAccess(f *os.File, fi os.FileInfo) error {
	path := f.Name()
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if uid := os.Getuid(); int(st.Uid) != uid {
			return fmt.Errorf("%s belongs to user id %d, not to you (user id %d); fix it with: chown %d %s", path, st.Uid, uid, uid, path)
		}
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s can be read or written by other users (mode %04o); fix it with: chmod 600 %s", path, perm, path)
	}
	return nil
}
