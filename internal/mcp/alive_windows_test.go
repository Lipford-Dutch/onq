package mcp

import "github.com/Lipford-Dutch/onq/internal/winutil"

func alive(pid int) bool { return winutil.ProcessAlive(pid) }
