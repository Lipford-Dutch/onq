package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/store"
)

func init() {
	Register("runs", runRuns)
	Register("show", runShow)
}

// utcTime is how --json shows a time (PLAN §6).
func utcTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// runSummary is one run in runs --json, and the head of show --json.
type runSummary struct {
	ID           int64           `json:"id"`
	Workflow     string          `json:"workflow"`
	WorkflowHash string          `json:"workflow_hash,omitempty"`
	Trigger      string          `json:"trigger"`
	FiredBy      string          `json:"fired_by"` // the account that fired it in the web UI; "" otherwise
	Status       string          `json:"status"`
	CancelledBy  json.RawMessage `json:"cancelled_by,omitempty"` // a cancelled run only: who, or null when nobody is known; show only
	Started      string          `json:"started"`
	Finished     *string         `json:"finished"`    // null while running
	DurationMS   *int64          `json:"duration_ms"` // null while running
	Error        string          `json:"error"`
	RerunOf      *int64          `json:"rerun_of"` // null unless a rerun
}

func summarize(r store.Run) runSummary {
	s := runSummary{ID: r.ID, Workflow: r.Workflow, WorkflowHash: r.WorkflowHash, Trigger: r.Trigger, FiredBy: r.FiredBy, Status: r.Status, Started: utcTime(r.Started), Error: r.Error}
	if !r.Finished.IsZero() {
		f, ms := utcTime(r.Finished), r.Finished.Sub(r.Started).Milliseconds()
		s.Finished, s.DurationMS = &f, &ms
	}
	if r.RerunOf != 0 {
		s.RerunOf = &r.RerunOf
	}
	return s
}

// triggerText is the trigger kind, with who fired it when someone did:
// manual, by keith.
func triggerText(r store.Run) string {
	if r.FiredBy != "" {
		return r.Trigger + ", by " + r.FiredBy
	}
	return r.Trigger
}

// openHistory opens the run history, printing why when it cannot.
func (c *Context) openHistory() (*store.DB, int) {
	db, err := store.Open(c.DataDir())
	if err != nil {
		c.writeCLIError(0, "HISTORY_ERROR", fmt.Sprintf("history: %v", err))
		return nil, exit.Error
	}
	return db, exit.OK
}

// runRuns lists runs, newest first, or with prune as its first word
// deletes old ones.
func runRuns(c *Context) int {
	if len(c.Args) > 0 && c.Args[0] == "prune" {
		c.Args = c.Args[1:]
		return runPrune(c)
	}
	limit := 20
	var query, fromRaw, toRaw, status string
	var before int64
	args, err := c.Parse("runs", func(fs *flag.FlagSet) {
		fs.IntVar(&limit, "limit", limit, "show at most this many runs")
		fs.StringVar(&query, "query", "", "search workflow, error, payload, or step summary")
		fs.StringVar(&fromRaw, "from", "", "start date/time (YYYY-MM-DD or RFC3339, inclusive)")
		fs.StringVar(&toRaw, "to", "", "end date/time (YYYY-MM-DD inclusive of full day, or RFC3339)")
		fs.StringVar(&status, "status", "", "filter by status (queued, running, ok, failed, skipped, cancelled)")
		fs.Int64Var(&before, "before", 0, "show runs with id smaller than this")
	})
	if err != nil || len(args) > 1 || limit < 1 || before < 0 {
		return usage(c, "runs [<workflow>] [--limit <n>] [--query <text>] [--from <date>] [--to <date>] [--status <status>] [--before <id>] [--json]")
	}
	if status != "" {
		switch status {
		case out.Queued, out.Running, out.OK, out.Failed, out.Skipped, out.Cancelled:
		default:
			c.writeCLIError(0, "USAGE", fmt.Sprintf("unknown status %q; use queued, running, ok, failed, skipped or cancelled", status))
			return exit.Usage
		}
	}
	from, err := store.ParseFrom(fromRaw)
	if err != nil {
		c.writeCLIError(0, "USAGE", err.Error())
		return exit.Usage
	}
	to, toExclusive, err := store.ParseTo(toRaw)
	if err != nil {
		c.writeCLIError(0, "USAGE", err.Error())
		return exit.Usage
	}
	slug := ""
	if len(args) == 1 {
		slug = args[0]
	}
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		return c.remoteRuns(rc, slug, limit, query, fromRaw, toRaw, status, before)
	}
	db, code := c.openHistory()
	if code != exit.OK {
		return code
	}
	defer db.Close()
	runs, err := db.List(store.Filter{
		Workflow:    slug,
		Status:      status,
		Query:       query,
		From:        from,
		To:          to,
		ToExclusive: toExclusive,
		Before:      before,
		Limit:       limit,
	})
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: history: %v\n", err)
		return exit.Error
	}
	if c.JSON {
		list := []runSummary{}
		for _, r := range runs {
			list = append(list, summarize(r))
		}
		c.writeJSON(map[string]any{"runs": list})
		return exit.OK
	}
	rows := make([]runRow, 0, len(runs))
	for _, r := range runs {
		trigger := triggerText(r)
		if r.RerunOf != 0 {
			trigger += fmt.Sprintf(", rerun of %d", r.RerunOf)
		}
		rows = append(rows, runRow{r.ID, r.Workflow, r.Status, out.Time(r.Started), runDuration(r), trigger})
	}
	filtered := query != "" || fromRaw != "" || toRaw != "" || status != "" || before > 0
	return c.printRuns(rows, slug, filtered, false)
}

type runRow struct {
	ID                                       int64
	Workflow, Status, started, took, trigger string
}

func runDuration(r store.Run) string {
	if r.Finished.IsZero() {
		return ""
	}
	return out.Duration(r.Finished.Sub(r.Started))
}

func (c *Context) printRuns(runs []runRow, slug string, filtered, remote bool) int {
	if len(runs) == 0 {
		if filtered {
			fmt.Fprintln(c.Env.Stdout, "No matching runs.")
		} else if slug != "" {
			fmt.Fprintf(c.Env.Stdout, "No runs of %s yet. Start one with: onq run %s\n", slug, slug)
		} else {
			fmt.Fprintln(c.Env.Stdout, "No runs yet. Start one with: onq run <workflow>")
		}
		return exit.OK
	}
	p := c.Out()
	idw, wfw, sw := len("RUN"), len("WORKFLOW"), len(out.Skipped)
	for _, r := range runs {
		idw = max(idw, len(strconv.FormatInt(r.ID, 10)))
		wfw = max(wfw, len(out.Line(r.Workflow)))
		sw = max(sw, len(r.Status))
	}
	if remote {
		wfw, sw = min(wfw, maxColumn), min(sw, maxColumn)
	}
	head := fmt.Sprintf("%-*s  %*s  %-*s  %-19s  %6s  %s", sw, "STATUS", idw, "RUN", wfw, "WORKFLOW", "STARTED", "TOOK", "TRIGGER")
	fmt.Fprintln(p.Writer(), head)
	for _, r := range runs {
		pad := strings.Repeat(" ", max(sw-len(r.Status), 0))
		fmt.Fprintf(p.Writer(), "%s%s  %*d  %-*s  %s  %6s  %s\n", p.Status(r.Status), pad, idw, r.ID, wfw, out.Line(r.Workflow), r.started, r.took, r.trigger)
	}
	return exit.OK
}

// attemptJSON is one attempt in show --json.
type attemptJSON struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Attempt    int    `json:"attempt"`
	Attempts   int    `json:"attempts"`
	Stopped    bool   `json:"stopped"`
	Started    string `json:"started"`
	DurationMS int64  `json:"duration_ms"`
	Input      any    `json:"input"`
	Output     any    `json:"output"`
	Error      string `json:"error"`
}

// showJSON is show --json.
type showJSON struct {
	runSummary
	WorkflowYAML string        `json:"workflow_yaml,omitempty"`
	Payload      any           `json:"payload"`
	Steps        []attemptJSON `json:"steps"`
}

// runID parses a run id argument.
func runID(s string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimPrefix(s, "#"), 10, 64)
	return id, err == nil && id > 0
}

// getRun loads one run, printing why and returning exit 3 when it does not exist.
func (c *Context) getRun(arg string) (*store.Run, int) {
	id, ok := runID(arg)
	if !ok {
		c.writeCLIError(0, "USAGE", fmt.Sprintf("%q is not a run id; run ids are numbers, as onq runs lists them", arg))
		return nil, exit.Usage
	}
	db, code := c.openHistory()
	if code != exit.OK {
		return nil, code
	}
	defer db.Close()
	run, err := db.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		c.writeCLIError(0, "NOT_FOUND", fmt.Sprintf("no run %d; onq runs lists the runs there are", id))
		return nil, exit.NotFound
	}
	if err != nil {
		c.writeCLIError(0, "HISTORY_ERROR", fmt.Sprintf("history: %v", err))
		return nil, exit.Error
	}
	return run, exit.OK
}

// runShow prints one run and every attempt of its steps. History is stored
// redacted, so nothing here needs the secrets.
func runShow(c *Context) int {
	args, err := c.Parse("show", nil)
	if err != nil || len(args) != 1 {
		return usage(c, "show <run-id> [--json]")
	}
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		return c.remoteShow(rc, strings.TrimPrefix(args[0], "#"))
	}
	run, code := c.getRun(args[0])
	if code != exit.OK {
		return code
	}
	if c.JSON {
		j := showJSON{runSummary: summarize(*run), WorkflowYAML: run.WorkflowYAML, Payload: run.Payload, Steps: []attemptJSON{}}
		if run.Status == out.Cancelled {
			j.CancelledBy = cancelledBy(run.CancelledBy)
		}
		for _, a := range run.Steps {
			j.Steps = append(j.Steps, attemptJSON{
				Name: a.Name, Kind: a.Kind, Status: a.Status, Attempt: a.Attempt, Attempts: a.Attempts, Stopped: a.Stopped,
				Started: utcTime(a.Started), DurationMS: a.Duration.Milliseconds(), Input: a.Input, Output: a.Output, Error: a.Error,
			})
		}
		c.writeJSON(j)
		return exit.OK
	}
	return c.printShow(run, out.Time(run.Started), runDuration(*run), false)
}

func (c *Context) printShow(run *store.Run, started, took string, remote bool) int {
	p := c.Out()
	w := p.Writer()
	by := ""
	if run.Status == out.Cancelled && run.CancelledBy != "" {
		by = " by " + run.CancelledBy
	}
	fmt.Fprintf(w, "run %d  %s  %s%s\n", run.ID, out.Line(run.Workflow), p.Status(run.Status), by)
	trigger := triggerText(*run)
	if run.RerunOf != 0 {
		trigger += fmt.Sprintf(", rerun of run %d", run.RerunOf)
	}
	fmt.Fprintf(w, "trigger  %s\n", trigger)
	if run.WorkflowHash != "" {
		short := run.WorkflowHash
		if len(short) > 12 {
			short = short[:12]
		}
		if remote {
			short = out.Line(short)
		}
		fmt.Fprintf(w, "hash     %s\n", short)
	}
	fmt.Fprintf(w, "started  %s\n", started)
	if took != "" {
		fmt.Fprintf(w, "took     %s\n", took)
	}
	if run.Error != "" && run.Status != out.Cancelled {
		fmt.Fprintf(w, "error    %s\n", oneLine(run.Error))
	}

	fmt.Fprintf(w, "payload  %s\n", brief(run.Payload))
	if len(run.Steps) > 0 {
		fmt.Fprintln(w)
	}
	width := 0
	lines := make([]stepLine, len(run.Steps))
	for i, a := range run.Steps {
		width = max(width, len(a.Name))
		lines[i] = stepLine{a.Name, a.Status, a.Attempt, a.Attempts, a.Duration, a.Error, ""}
		if m, ok := a.Output.(map[string]any); ok && a.Stopped {
			lines[i].stopped = fmt.Sprint(m["reason"])
		}
	}
	sw := statusWidth(lines)
	indent := strings.Repeat(" ", sw+2)
	for i, a := range run.Steps {
		printSteps(p, lines[i:i+1], nil, width, sw)
		if a.Input != nil {
			fmt.Fprintf(w, "%sinput   %s\n", indent, brief(a.Input))
		}
		if a.Output != nil && !a.Stopped {
			fmt.Fprintf(w, "%soutput  %s\n", indent, brief(a.Output))
		}
		printItems(p, indent, a.Status, a.Output)
	}
	return exit.OK
}

// printItems prints one line per item of a for_each step that failed or
// was cancelled: its index, how it ended and, with a retry, its attempts.
func printItems(p *out.Printer, indent, status string, output any) {
	o, _ := output.(map[string]any)
	results, _ := o["results"].([]any)
	failed, ok := wholeNumber(o["failed_index"])
	if !ok || results == nil {
		return
	}
	tries, _ := o["attempts"].([]any)
	statuses, _ := o["statuses"].([]any)
	iw := len(strconv.Itoa(len(results) - 1))
	for i, r := range results {
		word := out.OK
		switch {
		case i < len(statuses):
			word = fmt.Sprint(statuses[i])
		case int64(i) == failed:
			word = status
		case r == nil:
			word = "not reached"
		}
		line := fmt.Sprintf("%sitem %*d  %s", indent, iw, i, p.Status(word))
		if i < len(tries) {
			if n, _ := wholeNumber(tries[i]); n > 0 {
				line += strings.Repeat(" ", max(len("not reached")-len(word), 0)) + fmt.Sprintf("  attempt %d", n)
			}
		}
		fmt.Fprintln(p.Writer(), line)
	}
}

// wholeNumber reads a whole number from a run's stored output: an int64 from
// this machine's history, a json.Number from a server's answer.
func wholeNumber(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	}
	return 0, false
}

// brief is v as one line of JSON, cut to fit a terminal line.
func brief(v any) string {
	b, err := marshal(v)
	if err != nil {
		return out.Line(fmt.Sprint(v))
	}
	const max = 160
	s := out.Line(string(b))
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}

// cancelledBy is a cancelled run's cancelled_by as JSON: the name, or null
// when nobody is known.
func cancelledBy(by string) json.RawMessage {
	if by == "" {
		return json.RawMessage("null")
	}
	b, _ := json.Marshal(by)
	return b
}
