//go:build unix

package tokens

import (
	"os"
	"syscall"
)

func fileID(fi os.FileInfo) any {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return nil
}
