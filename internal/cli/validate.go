package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func init() { Register("validate", runValidate) }

func marshal(v any) ([]byte, error) { return steps.MarshalJSON(v) }

// validateReport is validate's --json output.
type validateReport struct {
	OK        bool             `json:"ok"`
	Workflows []string         `json:"workflows"`
	Errors    []workflow.Error `json:"errors"`
}

// runValidate checks config.yaml and one workflow, or every workflow in the
// data folder; --online also asks MCP servers about tools. Exit 4 when
// anything is wrong.
func runValidate(c *Context) int {
	var online bool
	args, err := c.Parse("validate", func(fs *flag.FlagSet) {
		fs.BoolVar(&online, "online", false, "also connect to MCP servers and check tools and arguments")
	})
	if err != nil || len(args) > 1 {
		return usage(c, "validate [<workflow>] [--online]")
	}
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		target := ""
		if len(args) == 1 {
			target = args[0]
		}
		return c.remoteValidate(rc, target, online)
	}
	var files []string
	if len(args) == 1 {
		path, code := c.workflowPath(args[0])
		if code != exit.OK {
			return code
		}
		files = []string{path}
	}
	store, code := c.Secrets()
	if code != exit.OK {
		return code
	}
	base, m, code := c.stepContext(context.Background(), store)
	if code != exit.OK {
		return code
	}
	defer m.Close()
	ctx, stop := signal.NotifyContext(base, os.Interrupt)
	defer stop()
	if len(args) == 0 {
		if files, code = c.workflowFiles(); code != exit.OK {
			return code
		}
	}
	report := validateReport{OK: true, Workflows: []string{}, Errors: []workflow.Error{}}
	p := c.Out()
	for _, f := range files {
		wf, errs := workflow.LoadFile(f, store)
		errs = workflow.Merge(errs, workflow.Link(ctx, wf, online && len(errs) == 0))
		report.Workflows = append(report.Workflows, wf.File)
		report.Errors = append(report.Errors, errs...)
		if c.JSON {
			continue
		}
		for _, e := range errs {
			fmt.Fprintln(p.Writer(), out.Line(e.String()))
		}
		if len(errs) == 0 {
			fmt.Fprintf(p.Writer(), "%s: %s\n", wf.File, p.Status(out.OK))
		}
	}
	report.OK = len(report.Errors) == 0
	if c.JSON {
		c.writeJSON(report)
	} else if !report.OK {
		fmt.Fprintf(p.Writer(), "%s: %d %s\n", p.Status(out.Failed), len(report.Errors), plural(len(report.Errors), "error", "errors"))
	}
	if !report.OK {
		return exit.Invalid
	}
	return exit.OK
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// usage prints a command's usage line and returns the usage exit code,
// or exits 0 when the command already printed its --help output.
func usage(c *Context, line string) int {
	if c.helped {
		return exit.OK
	}
	if c.JSON {
		c.writeCLIError(0, "USAGE", "Usage: onq "+line)
		return exit.Usage
	}
	fmt.Fprintf(c.Env.Stderr, "Usage: onq %s\n", line)
	return exit.Usage
}
