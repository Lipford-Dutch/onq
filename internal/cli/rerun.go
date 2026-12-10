package cli

import (
	"fmt"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func init() { Register("rerun", runRerun) }

// runRerun starts a new run of a stored run's workflow with the stored
// payload. That payload is the redacted one: a secret's value in it reads
// •••• ${secrets.<name>}, not the value.
func runRerun(c *Context) int {
	args, err := c.Parse("rerun", nil)
	if err != nil || len(args) != 1 {
		return usage(c, "rerun <run-id> [--json]")
	}
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		return c.remoteRerun(rc, args[0])
	}
	old, code := c.getRun(args[0])
	if code != exit.OK {
		return code
	}
	path, code := c.workflowPath(old.Workflow)
	if code != exit.OK {
		return code
	}
	sec, code := c.Secrets()
	if code != exit.OK {
		return code
	}
	wf, errs := workflow.LoadFile(path, sec)
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(c.Env.Stderr, e.String())
		}
		return exit.Invalid
	}
	if !c.JSON {
		fmt.Fprintf(c.Env.Stdout, "rerun of run %d with its stored payload; secret values in it were stored redacted and stay so\n", old.ID)
	}
	return c.fire(wf, old.Payload, sec, store.Meta{Trigger: "manual", RerunOf: old.ID})
}
