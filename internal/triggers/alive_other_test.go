//go:build !unix

package triggers

// processAlive is not checked outside Unix; the test that uses it skips there.
func processAlive(int) bool { return false }
