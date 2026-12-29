// Command fakemcp serves the mcpfake tools over stdio, for tests and the
// acceptance. -log appends "start <pid>", "handshake <pid>" and "sleep <pid>"
// lines to a file; -hang never answers; -crash exits at once; -spawn starts a child
// that hangs, to show the whole process group is stopped.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/mcp/mcpfake"
)

func main() {
	logFile := flag.String("log", "", "append start, handshake and sleep lines to this file")
	hang := flag.Bool("hang", false, "start but never answer")
	crash := flag.Bool("crash", false, "exit with status 1 at once")
	spawn := flag.Bool("spawn", false, "start a child copy with -hang that outlives a plain kill")
	flag.Parse()

	note := func(what string) {
		if *logFile == "" {
			return
		}
		f, err := os.OpenFile(*logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		fmt.Fprintf(f, "%s %d\n", what, os.Getpid())
		f.Close()
	}
	note("start")
	if *spawn {
		child := exec.Command(os.Args[0], "-hang", "-log", *logFile)
		child.Start() // the child logs its own start line
	}
	if *crash {
		fmt.Fprintln(os.Stderr, "fakemcp: crashing on purpose")
		os.Exit(1)
	}
	if *hang {
		time.Sleep(time.Hour)
		return
	}
	f := &mcpfake.Fake{
		OnHandshake: func() { note("handshake") },
		OnSleep:     func() { note("sleep") },
		Exit: func() {
			fmt.Fprintln(os.Stderr, "fakemcp: exiting mid-call on purpose")
			os.Exit(3)
		},
	}
	if err := f.Server().Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, "fakemcp:", err)
		os.Exit(1)
	}
}
