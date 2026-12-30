package engine

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// ValidateResume requires a contiguous prefix of compatible, completed
// steps whose stored outputs can be passed on as data (CheckReuse).
func ValidateResume(wf *workflow.Workflow, from string, prior []StepResult) error {
	if from == "" {
		return nil
	}
	start := -1
	for i, st := range wf.Steps {
		if st.Name == from {
			start = i
			break
		}
	}
	if start < 0 {
		return fmt.Errorf("unknown resume step %q", from)
	}
	for i, st := range wf.Steps[:start] {
		if i >= len(prior) || prior[i].Name != st.Name || prior[i].Kind != st.Kind || prior[i].Stopped {
			return fmt.Errorf("cannot resume: missing or incompatible step %q", st.Name)
		}
		p := prior[i]
		if p.Status != out.Skipped && ((p.Status != out.OK && p.Status != out.Reused) || p.Output == nil) {
			return fmt.Errorf("cannot resume: no successful output for step %q", st.Name)
		}
	}
	return CheckReuse(from, prior)
}

// The marks history leaves in a value it did not keep whole: the mask a
// secret or unstored credential header is replaced with, and the note at the
// end of a cut text.
var (
	redactedMark  = secrets.Mask + " ${secrets."
	notStoredMark = secrets.Mask + " (not stored)"
	cutNote       = regexp.MustCompile(`\n\[cut at [0-9.]+ (B|KiB|MiB) of [0-9.]+ (B|KiB|MiB)\]$`)
)

// CheckReuse refuses a resume that would pass on a stored output history
// did not keep whole: a secret in it was redacted, or a text was cut. Such
// a value would reach the next step as if it were real data. It looks at
// the steps before from, and at the finished items of a for_each step from
// itself; it needs only what history kept, so a page can ask before a
// resume is tried.
func CheckReuse(from string, prior []StepResult) error {
	if from == "" {
		return nil
	}
	var bad, names []string
	for _, p := range prior {
		if p.Name == from {
			// A failed for_each step keeps its finished items' results.
			o, _ := p.Output.(map[string]any)
			if _, ok := o["failed_index"]; ok && (p.Status == out.Failed || p.Status == out.Cancelled) {
				if why := notWhole(o["results"]); why != "" {
					bad = append(bad, strconv.Quote(p.Name)+" ("+why+")")
					names = append(names, p.Name)
				}
			}
			break
		}
		if p.Status == out.Skipped {
			continue
		}
		if why := notWhole(p.Output); why != "" {
			bad = append(bad, strconv.Quote(p.Name)+" ("+why+")")
			names = append(names, p.Name)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	what := "the stored output of step " + bad[0] + " cannot be passed on"
	if len(bad) > 1 {
		what = "the stored outputs of steps " + strings.Join(bad[:len(bad)-1], ", ") + " and " + bad[len(bad)-1] + " cannot be passed on"
	}
	return &ReuseError{Steps: names, msg: "cannot resume: " + what + "; " + cliAdvice}
}

// ReuseError is CheckReuse's refusal; Steps are the steps whose stored
// output (or, for the step resumed from, finished items) cannot be passed on.
type ReuseError struct {
	Steps []string
	msg   string
}

func (e *ReuseError) Error() string { return e.msg }

// The way out of a refused resume, as the CLI words it and as REST and MCP
// do.
const (
	cliAdvice     = "onq rerun <id> --all re-runs every step, and --from <step> re-runs from an earlier step"
	apiAdvice     = "all: true re-runs every step, and from_step re-runs from an earlier step"
	cliAllWay     = "onq rerun <id> --all re-runs every step"
	apiAllWay     = "all: true re-runs every step"
	cliPayloadWay = "(`--payload <file>`)"
	apiPayloadWay = "(`payload`)"
)

// NotStarted refuses a resume of a rerun that waits to start at step: what
// it would reuse is another run's until then, and both would do step.
func NotStarted(step string) error {
	return fmt.Errorf("cannot resume: this run is a re-run that has not started yet, and it will start at step %q; wait for it or cancel it first, or %s", step, cliAllWay)
}

// ForRun puts the run's id into a resume refusal's advice.
func ForRun(msg string, id int64) string {
	return strings.ReplaceAll(msg, "onq rerun <id>", "onq rerun "+strconv.FormatInt(id, 10))
}

// ForWeb words a resume refusal's advice in the run page's terms: its
// buttons and its payload editor, never a CLI flag.
func ForWeb(msg string) string {
	msg = strings.ReplaceAll(msg, cliAdvice, "Re-run all steps re-runs every step")
	msg = strings.ReplaceAll(msg, cliAllWay, "Re-run re-runs every step")
	return strings.ReplaceAll(msg, cliPayloadWay, "(edit the trigger payload)")
}

// ForAPI words a resume refusal's advice in REST and MCP terms: all,
// from_step and payload rather than the CLI's flags.
func ForAPI(msg string) string {
	msg = strings.ReplaceAll(msg, cliAdvice, apiAdvice)
	msg = strings.ReplaceAll(msg, cliAllWay, apiAllWay)
	return strings.ReplaceAll(msg, cliPayloadWay, apiPayloadWay)
}

// notWhole says why v was not kept whole, or "".
func notWhole(v any) string {
	var why []string
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			if strings.Contains(t, redactedMark) && !slices.Contains(why, "a secret in it was redacted") {
				why = append(why, "a secret in it was redacted")
			}
			if strings.Contains(t, notStoredMark) && !slices.Contains(why, "a credential header was not stored") {
				why = append(why, "a credential header was not stored")
			}
			if cutNote.MatchString(t) && !slices.Contains(why, "it was cut to fit the history") {
				why = append(why, "it was cut to fit the history")
			}
		case map[string]any:
			// The redactor masks a secret in a key as well as in a value.
			for k, e := range t {
				walk(k)
				walk(e)
			}
		case []any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(v)
	slices.Sort(why)
	return strings.Join(why, ", ")
}
