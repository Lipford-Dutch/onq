package cli

import (
	"fmt"

	"github.com/Lipford-Dutch/onq/internal/config"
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

// runValidate checks one workflow, or every workflow and config.yaml in the
// data folder. Exit 4 when anything is wrong.
func runValidate(c *Context) int {
	args, err := c.Parse("validate", nil)
	if err != nil || len(args) > 1 {
		return usage(c, "validate [<workflow>]")
	}
	var files []string
	if len(args) == 1 {
		path, code := c.workflowPath(args[0])
		if code != exit.OK {
			return code
		}
		files = []string{path}
	} else {
		if _, err := config.Load(c.DataDir()); err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
			return exit.Invalid
		}
		var code int
		if files, code = c.workflowFiles(); code != exit.OK {
			return code
		}
	}
	report := validateReport{OK: true, Workflows: []string{}, Errors: []workflow.Error{}}
	p := c.Out()
	store, code := c.Secrets()
	if code != exit.OK {
		return code
	}
	for _, f := range files {
		wf, errs := workflow.LoadFile(f, store)
		report.Workflows = append(report.Workflows, wf.File)
		report.Errors = append(report.Errors, errs...)
		if c.JSON {
			continue
		}
		for _, e := range errs {
			fmt.Fprintln(p.Writer(), e.String())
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

// usage prints a command's usage line and returns the usage exit code.
func usage(c *Context, line string) int {
	fmt.Fprintf(c.Env.Stderr, "Usage: onq %s\n", line)
	return exit.Usage
}
