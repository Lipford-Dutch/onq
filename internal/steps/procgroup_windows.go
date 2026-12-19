package steps

import (
	"os/exec"

	"github.com/Lipford-Dutch/onq/internal/winutil"
)

func runGroup(cmd *exec.Cmd) error {
	stop, err := winutil.Start(cmd)
	if err != nil {
		return err
	}
	defer stop()
	return cmd.Wait()
}
