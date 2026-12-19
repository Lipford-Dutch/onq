//go:build !unix && !windows

package users

import "os"

func fileID(string, os.FileInfo) any { return nil }
