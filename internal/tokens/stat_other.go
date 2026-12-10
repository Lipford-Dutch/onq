//go:build !unix

package tokens

import "os"

func fileID(os.FileInfo) any { return nil }
