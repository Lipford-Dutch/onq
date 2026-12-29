//go:build !unix && !windows

package mcp

import "os/exec"

// Process groups are Unix only; elsewhere only the direct child is killed.
func startGroup(cmd *exec.Cmd) (func(), error) { return func() {}, cmd.Start() }
