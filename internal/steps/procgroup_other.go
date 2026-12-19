//go:build !unix && !windows

package steps

import "os/exec"

// Process groups are Unix only; elsewhere only the direct child is killed.
func inGroup(*exec.Cmd)         {}
func killGroup(*exec.Cmd) error { return nil }
