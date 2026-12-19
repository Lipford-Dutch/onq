//go:build !unix && !windows

package tokens

import "os"

func fileID(string, os.FileInfo) any { return nil }
