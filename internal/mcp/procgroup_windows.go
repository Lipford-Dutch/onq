package mcp

import (
	"os/exec"

	"github.com/Lipford-Dutch/onq/internal/winutil"
)

func startGroup(cmd *exec.Cmd) (func(), error) { return winutil.Start(cmd) }
