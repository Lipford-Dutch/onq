//go:build unix

package tokens

import (
	"os"
	"syscall"
)

func fileID(_ string, fi os.FileInfo) any {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return nil
}
