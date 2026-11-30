//go:build !unix

package store

// processAlive cannot tell outside Unix, so a running run is never reaped.
func processAlive(int) bool { return true }
