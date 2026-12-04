//go:build !unix

package secrets

import "os"

// CheckAccess has no Unix owner or mode to check.
func CheckAccess(string, os.FileInfo) error { return nil }
