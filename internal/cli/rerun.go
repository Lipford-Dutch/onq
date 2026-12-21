package cli

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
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
	meta := old.Rerun(from, all)
	meta.Trigger = "manual"
	err = engine.ValidateResume(wf, meta.FromStep, meta.Prior)
	if check {
		return printPlan(c, old.ID, wf, meta, err)
	}
	if err != nil {
		fmt.Fprintln(c.Env.Stderr, engine.ForRun(err.Error(), old.ID))
		return exit.Invalid
	}
	if file != "" {
		old.Payload = body["payload"]
	} else if !c.JSON {
		fmt.Fprintf(c.Env.Stdout, "rerun of run %d with its stored payload; secret values in it were stored redacted and stay so\n", old.ID)
	}
	return c.fire(wf, old.Payload, sec, meta)
}

// planJSON is rerun --check --json.
type planJSON struct {
	RunID       int64    `json:"run_id"`
	FromStep    string   `json:"from_step"`    // "" when every step runs
	Reused      []string `json:"reused"`       // steps whose stored output is passed on
	ReusedItems []int    `json:"reused_items"` // items of from_step (a for_each) not run again
	Refused     string   `json:"refused"`      // why the rerun would not start; "" when it would
}

// printPlan prints what a rerun would do and starts nothing: exit 0 when
// it would start, 4 when it would be refused.
func printPlan(c *Context, id int64, wf *workflow.Workflow, meta store.Meta, refused error) int {
	plan := planJSON{RunID: id, FromStep: meta.FromStep, Reused: []string{}, ReusedItems: []int{}}
	if refused != nil {
		plan.Refused = engine.ForRun(refused.Error(), id)
	}
	for _, p := range meta.Prior {
		if p.Name == meta.FromStep {
			o, _ := p.Output.(map[string]any)
			results, _ := o["results"].([]any)
			for i, r := range results {
				if r != nil {
					plan.ReusedItems = append(plan.ReusedItems, i)
				}
			}
			break
		}
		if p.Status != out.Skipped {
			plan.Reused = append(plan.Reused, p.Name)
		}
	}
	if meta.FromStep == "" {
		plan.Reused = []string{}
	}
	code := exit.OK
	if refused != nil {
		code = exit.Invalid
	}
	if c.JSON {
		c.writeJSON(plan)
		return code
	}
	w := c.Env.Stdout
	switch {
	case meta.FromStep == "":
		fmt.Fprintf(w, "rerun of run %d runs every step of %s\n", id, wf.Slug)
	default:
		fmt.Fprintf(w, "rerun of run %d starts at step %s\n", id, meta.FromStep)
		if len(plan.Reused) > 0 {
			fmt.Fprintf(w, "reuses the stored output of %s\n", strings.Join(plan.Reused, ", "))
		}
		if len(plan.ReusedItems) > 0 {
			idx := make([]string, len(plan.ReusedItems))
			for i, n := range plan.ReusedItems {
				idx[i] = strconv.Itoa(n)
			}
			fmt.Fprintf(w, "keeps items %s of %s and runs the others\n", strings.Join(idx, ", "), meta.FromStep)
		}
	}
	if refused != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %s\n", plan.Refused)
	}
	return code
}
