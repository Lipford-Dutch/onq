//go:build !unix

package secrets

import "os"

// checkAccess has no Unix owner or mode to check.
func checkAccess(string, os.FileInfo) error { return nil }
