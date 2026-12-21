package cli

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func init() { Register("rerun", runRerun) }

// runRerun uses the stored, redacted payload unless a replacement is supplied.
func runRerun(c *Context) int {
	var from, file string
	var all, noWait bool
	var timeout time.Duration
	args, err := c.Parse("rerun", func(fs *flag.FlagSet) {
		fs.StringVar(&from, "from", "", "first step to execute")
		fs.StringVar(&file, "payload", "", "replacement JSON payload file")
		fs.BoolVar(&all, "all", false, "execute all steps")
		fs.BoolVar(&noWait, "no-wait", false, "start a remote rerun, print its id, and return at once")
		fs.DurationVar(&timeout, "timeout", 0, "how long to wait for a remote rerun to finish (0 waits until it ends)")
	})
	if err != nil || len(args) != 1 || (from != "" && all) || timeout < 0 {
		return usage(c, "rerun <run-id> [--from <step> | --all] [--payload <file>] [--no-wait] [--timeout <duration>] [--json]")
	}
	body := map[string]any{"from_step": from, "all": all}
	if file != "" {
		f, err := os.Open(file)
		if err != nil {
			fmt.Fprintln(c.Env.Stderr, err)
			return exit.Error
		}
		defer f.Close()
		body["payload"], err = steps.DecodeJSON(f)
		if err != nil {
			fmt.Fprintln(c.Env.Stderr, err)
			return exit.Invalid
		}
	}
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		return c.remoteRerun(rc, args[0], body, !noWait, timeout)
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
	meta := old.Rerun(from, all)
	meta.Trigger = "manual"
	if err := engine.ValidateResume(wf, meta.FromStep, meta.Prior); err != nil {
		fmt.Fprintln(c.Env.Stderr, err)
		return exit.Invalid
	}
	if file != "" {
		old.Payload = body["payload"]
	} else if !c.JSON {
		fmt.Fprintf(c.Env.Stdout, "rerun of run %d with its stored payload; secret values in it were stored redacted and stay so\n", old.ID)
	}
	return c.fire(wf, old.Payload, sec, meta)
}
