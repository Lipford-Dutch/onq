// Command onq runs workflows: one binary, workflows kept as files.
package main

import (
	"os"
	"runtime/debug"

	"github.com/Lipford-Dutch/onq/internal/cli"
	"github.com/Lipford-Dutch/onq/internal/out"
)

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version string

func main() {
	info, _ := debug.ReadBuildInfo()
	os.Exit(cli.Run(os.Args[1:], cli.Env{
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		Getenv:   os.Getenv,
		Version:  cli.ResolveVersion(version, info),
		Terminal: out.IsTerminal(os.Stdout),
	}))
}
