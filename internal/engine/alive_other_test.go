//go:build !unix

package engine

// processAlive is not checked outside Unix; the test that uses it skips there.
func processAlive(int) bool { return false }
