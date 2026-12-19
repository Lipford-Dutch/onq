package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/winutil"
	"golang.org/x/sys/windows"
)

// lockFile is the file in the data folder a running serve holds locked.
const lockFile = "serve.lock"

// lockDataDir takes the serve lock on dir, so one serve owns a data folder.
// The lock goes when the process does, however it ends.
func lockDataDir(dir string) (func(), error) {
	path := filepath.Join(dir, lockFile)
	f, err := winutil.Lock(path, false)
	if err != nil {
		b, _ := os.ReadFile(path)
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, fmt.Errorf("another onq serve (process %s) is using the data folder %s", pidText(b), dir)
		}
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	f.Truncate(0)
	f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	return func() {
		f.Close()
	}, nil
}

func pidText(b []byte) string {
	if s := strings.TrimSpace(string(b)); s != "" {
		return s
	}
	return "unknown"
}
