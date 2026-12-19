//go:build !unix && !windows

package secrets

import "os"

// CheckAccess has no Unix owner or mode to check.
func CheckAccess(*os.File, os.FileInfo) error { return nil }
