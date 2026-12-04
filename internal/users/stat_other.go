//go:build !unix

package users

import "os"

func fileID(os.FileInfo) any { return nil }
