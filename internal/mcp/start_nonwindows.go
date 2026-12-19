//go:build !windows

package mcp

import "os/exec"

func startGroup(cmd *exec.Cmd) (func(), error) {
	inGroup(cmd)
	return func() { killGroup(cmd) }, cmd.Start()
}
