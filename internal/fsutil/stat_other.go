//go:build !unix && !windows

package fsutil

import "os"

func fileID(string, os.FileInfo) any { return nil }
