package store

import "github.com/Lipford-Dutch/onq/internal/winutil"

func processAlive(pid int) bool { return winutil.ProcessAlive(pid) }
