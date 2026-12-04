// Command onq runs workflows: one binary, workflows kept as files.
package main

import (
	"os"
	"runtime/debug"
	_ "time/tzdata" // time zones work on a machine without a zoneinfo database

	"github.com/Lipford-Dutch/onq/internal/cli"
	"github.com/Lipford-Dutch/onq/internal/out"
	"golang.org/x/term"
)

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version string

func main() {
	info, _ := debug.ReadBuildInfo()
	os.Exit(cli.Run(os.Args[1:], cli.Env{
		Stdin:         os.Stdin,
		StdinTerminal: out.IsTerminal(os.Stdin),
		ReadPassword:  readPassword,
		Stdout:        os.Stdout,
		Stderr:        os.Stderr,
		Getenv:        os.Getenv,
		Environ:       os.Environ,
		Version:       cli.ResolveVersion(version, info),
		Terminal:      out.IsTerminal(os.Stdout),
	}))
}

// readPassword reads a line from the terminal on standard input without
// showing it.
func readPassword() (string, error) {
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	return string(b), err
}
