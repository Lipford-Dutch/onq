//go:build !linux && !darwin && !windows

package store

// processStart cannot tell on this system, so the process id alone decides
// whether a run's process is gone.
func processStart(int) string { return "" }
