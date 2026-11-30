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
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func init() { Register("run", runRun) }

// runRun fires one workflow by hand. Exit 4 when it is invalid, 5 when the
// run failed.
func runRun(c *Context) int {
	var payloadFile string
	args, err := c.Parse("run", func(fs *flag.FlagSet) {
		fs.StringVar(&payloadFile, "payload", "", "a JSON file to use as the trigger payload")
	})
	if err != nil || len(args) != 1 {
		return usage(c, "run <workflow> [--payload <file>]")
	}
	path, code := c.workflowPath(args[0])
	if code != exit.OK {
		return code
	}
	store := c.Secrets()
	wf, errs := workflow.LoadFile(path, store)
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(c.Env.Stderr, e.String())
		}
		return exit.Invalid
	}
	var payload any = map[string]any{}
	if payloadFile != "" {
		f, err := os.Open(payloadFile)
		if err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: payload: %v\n", err)
			return exit.Error
		}
		payload, err = steps.DecodeJSON(f)
		f.Close()
		if err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: payload %s is not valid JSON: %v\n", payloadFile, err)
			return exit.Error
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	res := engine.Run(ctx, wf, payload, engine.Options{Secrets: store})
	printRun(c, res, secrets.NewRedactor(store))
	if res.Status == out.Failed {
		return exit.RunFailed
	}
	return exit.OK
}

// runJSON is run's --json output; step input and output are redacted and
// times are RFC 3339 in UTC (PLAN §6).
type runJSON struct {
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
	Stopped    bool   `json:"stopped"`
	DurationMS int64  `json:"duration_ms"`
	Input      any    `json:"input"`
	Output     any    `json:"output"`
	Error      string `json:"error"`
}

func printRun(c *Context, res *engine.Result, r *secrets.Redactor) {
	if c.JSON {
		j := runJSON{
			Workflow: res.Workflow, Status: res.Status, Error: r.String(res.Error),
			Started:    res.Started.UTC().Format(time.RFC3339),
			DurationMS: res.Finished.Sub(res.Started).Milliseconds(),
			Payload:    r.Value(res.Payload), Steps: []stepJSON{},
		}
		for _, s := range res.Steps {
			j.Steps = append(j.Steps, stepJSON{
				Name: s.Name, Kind: s.Kind, Status: s.Status, Attempt: s.Attempt, Stopped: s.Stopped,
				DurationMS: s.Duration.Milliseconds(),
				Input:      r.Value(s.Input), Output: r.Value(s.Output), Error: r.String(s.Error),
			})
		}
		c.writeJSON(j)
		return
	}
	p := c.Out()
	width := 0
	for _, s := range res.Steps {
		width = max(width, len(s.Name))
	}
	for _, s := range res.Steps {
		dur, note := "", ""
		if s.Status != out.Skipped {
			dur = Duration(s.Duration)
		}
		switch {
		case s.Error != "":
			note = r.String(oneLine(s.Error))
		case s.Stopped:
			if m, ok := s.Output.(map[string]any); ok {
				note = r.String(fmt.Sprintf("stopped the run: %v", m["reason"]))
			}
		}
		// Pad the plain word, then color it, so columns line up either way.
		pad := strings.Repeat(" ", len("skipped")-len(s.Status))
		line := fmt.Sprintf("%s%s  %-*s  %6s  %s", p.Status(s.Status), pad, width, s.Name, dur, note)
		fmt.Fprintln(p.Writer(), strings.TrimRight(line, " "))
	}
	fmt.Fprintf(p.Writer(), "run %s: %s in %s\n", res.Workflow, p.Status(res.Status), Duration(res.Finished.Sub(res.Started)))
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Duration formats d short, as DESIGN §2 sets: 0.04s, 2.31s, 4m 12s, 1h 5m.
func Duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%.2fs", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
}
