//go:build !windows

package steps

import "os/exec"

func runGroup(cmd *exec.Cmd) error {
	inGroup(cmd)
	err := cmd.Run()
	killGroup(cmd)
	return err
}
