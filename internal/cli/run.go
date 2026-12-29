package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func init() { Register("run", runRun) }

// runRun fires one workflow by hand. Exit 4 when it is invalid, 5 when the
// run failed.
func runRun(c *Context) int {
	var payloadFile string
	var dryRun bool
	var noWait bool
	var timeout time.Duration
	args, err := c.Parse("run", func(fs *flag.FlagSet) {
		fs.StringVar(&payloadFile, "payload", "", "a JSON file to use as the trigger payload")
		fs.BoolVar(&dryRun, "dry-run", false, "preview resolved expressions and conditions without executing steps")
		fs.BoolVar(&noWait, "no-wait", false, "start a remote run, print its id, and return at once")
		fs.DurationVar(&timeout, "timeout", 0, "how long to wait for a remote run to finish (0 waits until it ends; Ctrl-C stops waiting without cancelling, use onq cancel <id>)")
	})
	if err != nil || len(args) != 1 || timeout < 0 {
		return usage(c, "run <workflow> [--payload <file>] [--dry-run] [--no-wait] [--timeout <duration>]")
	}
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		payload, code := c.runPayload(payloadFile)
		if code != exit.OK {
			return code
		}
		if dryRun {
			return c.remoteDryRun(rc, args[0], payload)
		}
		return c.remoteRun(rc, args[0], payload, !noWait, timeout)
	}
	path, code := c.workflowPath(args[0])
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
	payload, code := c.runPayload(payloadFile)
	if code != exit.OK {
		return code
	}
	if dryRun {
		res := engine.DryRun(context.Background(), wf, payload, engine.DryRunOptions{Secrets: sec})
		printDryRun(c, res)
		if len(res.Errors) > 0 {
			return exit.RunFailed
		}
		return exit.OK
	}
	return c.fire(wf, payload, sec, store.Meta{Trigger: "manual"})
}

func readPayload(path string) (any, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "IO_ERROR", err
	}
	defer f.Close()
	v, err := steps.DecodeJSON(f)
	if err != nil {
		return nil, "INVALID_JSON", err
	}
	return v, "", nil
}

func (c *Context) runPayload(path string) (any, int) {
	if path == "" {
		return map[string]any{}, exit.OK
	}
	v, code, err := readPayload(path)
	if err == nil {
		return v, exit.OK
	}
	if code == "IO_ERROR" {
		fmt.Fprintf(c.Env.Stderr, "onq: payload: %v\n", err)
	} else {
		fmt.Fprintf(c.Env.Stderr, "onq: payload %s is not valid JSON: %v\n", path, err)
	}
	return nil, exit.Error
}

// fire runs wf, stores the run in the history, prints it and returns the
// exit code: 4 when an mcp step's server or an agent step's agent is not
// usable, 5 when the run failed or was cancelled.
func (c *Context) fire(wf *workflow.Workflow, payload any, sec secrets.Store, meta store.Meta) int {
	base, m, code := c.stepContext(context.Background(), sec)
	if code != exit.OK {
		return code
	}
	defer m.Close()
	defer notify.Wait(base)
	ctx, stop := signal.NotifyContext(base, os.Interrupt)
	defer stop()
	if errs := workflow.Link(ctx, wf, false); len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(c.Env.Stderr, e.String())
		}
		return exit.Invalid
	}
	db, err := store.Open(c.DataDir())
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: history: %v\n", err)
		return exit.Error
	}
	defer db.Close()
	red := secrets.NewRedactor(sec)
	rec := db.Recorder(red, meta)
	res := engine.Run(ctx, wf, payload, engine.Options{FromStep: meta.FromStep, Prior: meta.Prior, Rerun: meta.RerunOf != 0, Secrets: sec, Recorder: rec, Clock: c.clock()})
	printRun(c, res, red, meta.RerunOf)
	if res.Status == out.Failed || res.Status == out.Cancelled {
		return exit.RunFailed
	}
	if err := rec.Err(); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	return exit.OK
}

// runJSON is run's --json output; step input and output are redacted and
// times are RFC 3339 in UTC (PLAN §6).
type runJSON struct {
	ID         int64      `json:"id"`
	RerunOf    *int64     `json:"rerun_of"` // null unless a rerun
	Workflow   string     `json:"workflow"`
	Status     string     `json:"status"`
	Error      string     `json:"error"`
	Started    string     `json:"started"`
	DurationMS int64      `json:"duration_ms"`
	Payload    any        `json:"payload"`
	Steps      []stepJSON `json:"steps"`
}

type stepJSON struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Attempt    int    `json:"attempt"`
	Attempts   int    `json:"attempts"`
	Stopped    bool   `json:"stopped"`
	DurationMS int64  `json:"duration_ms"`
	Input      any    `json:"input"`
	Output     any    `json:"output"`
	Error      string `json:"error"`
}

func printRun(c *Context, res *engine.Result, r *secrets.Redactor, rerunOf int64) {
	if c.JSON {
		j := runJSON{
			ID: res.ID, Workflow: res.Workflow, Status: res.Status, Error: r.String(res.Error),
			Started:    res.Started.UTC().Format(time.RFC3339),
			DurationMS: res.Finished.Sub(res.Started).Milliseconds(),
			Payload:    r.Value(res.Payload), Steps: []stepJSON{},
		}
		if rerunOf != 0 {
			j.RerunOf = &rerunOf
		}
		for _, s := range res.Steps {
			j.Steps = append(j.Steps, stepJSON{
				Name: s.Name, Kind: s.Kind, Status: s.Status, Attempt: s.Attempt, Attempts: s.Attempts, Stopped: s.Stopped,
				DurationMS: s.Duration.Milliseconds(),
				Input:      r.Value(s.Input), Output: r.Value(s.Output), Error: r.String(s.Error),
			})
		}
		c.writeJSON(j)
		return
	}
	p := c.Out()
	lines := make([]stepLine, len(res.Steps))
	for i, s := range res.Steps {
		lines[i] = stepLine{s.Name, s.Status, s.Attempt, s.Attempts, s.Duration, s.Error, ""}
		if m, ok := s.Output.(map[string]any); ok && s.Stopped {
			lines[i].stopped = fmt.Sprint(m["reason"])
		}
	}
	width := 0
	for _, s := range lines {
		width = max(width, len(s.name))
	}
	printSteps(p, lines, r, width, statusWidth(lines))
	end := ""
	if res.ID != 0 {
		end = fmt.Sprintf(" (onq show %d)", res.ID)
	}
	fmt.Fprintf(p.Writer(), "run %s: %s in %s%s\n", res.Workflow, p.Status(res.Status), out.Duration(res.Finished.Sub(res.Started)), end)
}

// stepLine is one attempt of one step as the text output shows it.
type stepLine struct {
	name, status      string
	attempt, attempts int
	duration          time.Duration
	err, stopped      string // stopped: the reason a stop step gave
}

// statusWidth is the status column's width: the longest word in lines,
// and at least "skipped".
func statusWidth(lines []stepLine) int {
	n := len(out.Skipped)
	for _, s := range lines {
		n = max(n, len(s.status))
	}
	return min(n, maxColumn)
}

// maxColumn is the widest a column is made for one long value. fmt refuses
// to pad past a million, and a server chooses what it sends.
const maxColumn = 500

// column is s as one cell of a table laid out by tabwriter, which pads every
// other row to the longest cell: escaped, and cut at maxColumn.
func column(s string) string {
	s = out.Line(s)
	if r := []rune(s); len(r) > maxColumn {
		s = string(r[:maxColumn]) + "…"
	}
	return s
}

// printSteps prints one line per attempt: status, step, duration, the
// attempt when the step may have more than one, and the error or the
// reason a stop step gave.
// The name column is width wide, at most maxColumn, and the status column sw.
func printSteps(p *out.Printer, lines []stepLine, r *secrets.Redactor, width, sw int) {
	width = min(width, maxColumn)
	for _, s := range lines {
		dur, notes := "", []string{}
		if s.status != out.Skipped {
			dur = out.Duration(s.duration)
		}
		if s.attempts > 1 {
			notes = append(notes, fmt.Sprintf("attempt %d of %d", s.attempt, s.attempts))
		}
		switch {
		case s.err != "":
			notes = append(notes, r.String(oneLine(s.err)))
		case s.stopped != "":
			notes = append(notes, r.String("stopped the run: "+oneLine(s.stopped)))
		}
		// Pad the plain word, then color it, so columns line up either way.
		pad := strings.Repeat(" ", max(sw-len(s.status), 0))
		line := fmt.Sprintf("%s%s  %-*s  %6s  %s", p.Status(s.status), pad, width, out.Line(s.name), dur, strings.Join(notes, "  "))
		fmt.Fprintln(p.Writer(), strings.TrimRight(line, " "))
	}
}

// oneLine is s on one line, with control and bidirectional characters
// written as \uXXXX so they never reach the terminal raw.
func oneLine(s string) string {
	return out.Line(strings.Join(strings.Fields(s), " "))
}

func printDryRun(c *Context, res *engine.DryRunResult) {
	if c.JSON {
		c.writeJSON(res)
		return
	}
	w := c.Out().Writer()
	fmt.Fprintf(w, "dry-run %s (no steps executed)\n", out.Line(res.Workflow))
	width := 0
	for _, s := range res.Steps {
		width = max(width, len(s.Name))
	}
	width = min(width, maxColumn)
	for _, s := range res.Steps {
		label := "run"
		switch {
		case s.IfStatus == engine.IfError || s.ForEachError != "" || len(s.ConfigErrors) > 0:
			label = "error"
		case s.WouldRun == "no":
			label = "skip"
		case s.WouldRun == "maybe":
			label = "maybe"
		}
		phase := ""
		if s.Phase != "" {
			phase = " [" + s.Phase + "]"
		}
		ifNote := ""
		if s.If != "" {
			ifNote = fmt.Sprintf("  if: %s -> %s", oneLine(s.If), out.Line(s.IfStatus))
		}
		if s.ForEachCount != nil {
			ifNote += fmt.Sprintf("  for_each: %d item(s)", *s.ForEachCount)
		}
		fmt.Fprintf(w, "%-5s  %-*s  (%s)%s%s\n", label, width, out.Line(s.Name), out.Line(s.Kind), out.Line(phase), ifNote)
		if s.Config != nil {
			fmt.Fprintf(w, "       config      %s\n", brief(s.Config))
		}
		if s.IfError != "" {
			fmt.Fprintf(w, "       error       if: %s\n", oneLine(s.IfError))
		}
		if s.ForEachError != "" {
			fmt.Fprintf(w, "       error       for_each: %s\n", oneLine(s.ForEachError))
		}
		for _, e := range s.ConfigErrors {
			fmt.Fprintf(w, "       error       %s\n", oneLine(e))
		}
		for _, u := range s.Unresolved {
			fmt.Fprintf(w, "       unresolved  %s\n", oneLine(u))
		}
	}
}
