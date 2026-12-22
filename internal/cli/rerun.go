package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func init() { Register("rerun", runRerun) }

// runRerun uses the stored, redacted payload unless a replacement is supplied.
func runRerun(c *Context) int {
	var from, file string
	var all, check, noWait bool
	var timeout time.Duration
	args, err := c.Parse("rerun", func(fs *flag.FlagSet) {
		fs.StringVar(&from, "from", "", "first step to execute")
		fs.StringVar(&file, "payload", "", "replacement JSON payload file")
		fs.BoolVar(&all, "all", false, "execute all steps")
		fs.BoolVar(&check, "check", false, "print what the rerun would reuse and where it starts; start nothing")
		fs.BoolVar(&noWait, "no-wait", false, "start a remote rerun, print its id, and return at once")
		fs.DurationVar(&timeout, "timeout", 0, "how long to wait for a remote rerun to finish (0 waits until it ends; Ctrl-C stops waiting without cancelling, use onq cancel <id>)")
	})
	if err != nil || len(args) != 1 || (from != "" && all) || timeout < 0 {
		return usage(c, "rerun <run-id> [--from <step> | --all] [--payload <file>] [--check] [--no-wait] [--timeout <duration>] [--json]")
	}
	body := map[string]any{"from_step": from, "all": all}
	if file != "" {
		f, err := os.Open(file)
		if err != nil {
			c.writeCLIError(0, "IO_ERROR", err.Error())
			return exit.Error
		}
		defer f.Close()
		body["payload"], err = steps.DecodeJSON(f)
		if err != nil {
			c.writeCLIError(0, "INVALID_JSON", err.Error())
			return exit.Invalid
		}
	}
	if check {
		if code, refused := c.refuseRemote("rerun --check"); refused {
			return code
		}
	} else if rc, isRemote, code := c.remoteClient(); code != exit.OK {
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
	payload := old.Payload
	if file != "" {
		payload = body["payload"]
	}
	plan := api.PlanFor(secrets.WithStore(context.Background(), sec), old, wf, from, all, payload)
	plan.Meta.Trigger = "manual"
	if check {
		return printPlan(c, wf, plan)
	}
	if msg := plan.Refused(); msg != "" {
		fmt.Fprintln(c.Env.Stderr, msg)
		return exit.Invalid
	}
	if plan.MaskedPayload && file == "" && !c.JSON {
		fmt.Fprintf(c.Env.Stdout, "rerun of run %d with its stored payload; secret values in it were stored redacted and stay so\n", old.ID)
	}
	return c.fire(wf, payload, sec, plan.Meta)
}

// printPlan prints what a rerun would do and starts nothing: exit 0 when
// it would start, 4 when it would be refused. A refused plan names only
// what could still be reused, then the refusal.
func printPlan(c *Context, wf *workflow.Workflow, plan *api.RerunPlan) int {
	code := exit.OK
	refused := plan.Refused()
	if refused != "" {
		code = exit.Invalid
	}
	if c.JSON {
		c.writeJSON(struct {
			*api.RerunPlan
			Refused   string   `json:"refused"`
			OnFailure []string `json:"on_failure"`
		}{plan, refused, plan.OnFailure(false)})
		return code
	}
	w := c.Env.Stdout
	switch {
	case plan.FromStep == "":
		fmt.Fprintf(w, "rerun of run %d runs every step of %s\n", plan.RunID, wf.Slug)
	default:
		fmt.Fprintf(w, "rerun of run %d starts at step %s\n", plan.RunID, plan.FromStep)
		if len(plan.Reused) > 0 {
			fmt.Fprintf(w, "reuses the stored output of %s\n", andList(plan.Reused))
		}
		switch {
		case plan.AllItems:
			fmt.Fprintf(w, "runs every item of %s: its list differs from run %d's\n", plan.FromStep, plan.RunID)
		case len(plan.ReusedItems) == 1:
			fmt.Fprintf(w, "keeps item %d of %s and runs the others\n", plan.ReusedItems[0], plan.FromStep)
		case len(plan.ReusedItems) > 1:
			idx := make([]string, len(plan.ReusedItems))
			for i, n := range plan.ReusedItems {
				idx[i] = strconv.Itoa(n)
			}
			fmt.Fprintf(w, "keeps items %s of %s and runs the others\n", andList(idx), plan.FromStep)
		}
	}
	for _, f := range plan.OnFailure(false) {
		fmt.Fprintln(w, f)
	}
	if refused != "" {
		fmt.Fprintf(c.Env.Stderr, "onq: %s\n", refused)
	}
	return code
}

// andList is "a", "a and b", "a, b and c".
func andList(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}
