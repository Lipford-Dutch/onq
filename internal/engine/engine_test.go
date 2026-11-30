package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// shout is a step kind that exists only in this test: it proves a kind is
// added by registering it, with no change to the engine or the validator.
type shout struct{}

func (shout) Check(cfg *steps.Node) []steps.FieldError {
	return steps.CheckMap(cfg, map[string]steps.Field{"text": {Type: steps.Text, Required: true}, "fail": {Type: steps.Bool}})
}

func (shout) Outputs() map[string]steps.Type { return map[string]steps.Type{"loud": steps.Text} }

func (shout) Run(ctx context.Context, raw any) (any, error) {
	in := raw.(map[string]any)
	if in["fail"] == true {
		return nil, errors.New("shout failed on purpose")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"loud": strings.ToUpper(in["text"].(string))}, nil
}

func init() { steps.Register("shout", shout{}) }

// tickClock moves one second every time it is read.
type tickClock struct{ t time.Time }

func (c *tickClock) Now() time.Time {
	c.t = c.t.Add(time.Second)
	return c.t
}

// events records what the engine reports, as one line per event.
type events []string

func (e *events) RunStarted(r *Result) { *e = append(*e, "run started "+r.Workflow+" "+r.Status) }
func (e *events) StepFinished(_ *Result, s StepResult) {
	*e = append(*e, fmt.Sprintf("step %s %s attempt %d", s.Name, s.Status, s.Attempt))
}
func (e *events) RunFinished(r *Result) { *e = append(*e, "run finished "+r.Status) }

func load(t *testing.T, src string) *workflow.Workflow {
	t.Helper()
	wf, errs := workflow.Parse("test.yaml", []byte(src), secrets.FromEnv([]string{"ONQ_SECRET_TOKEN=t0ken"}))
	if len(errs) > 0 {
		t.Fatalf("%v", errs)
	}
	return wf
}

const head = "name: test\non:\n  webhook:\n    path: /hooks/test\nsteps:\n"

func TestRunThroughRegisteredKind(t *testing.T) {
	wf := load(t, head+`  - name: first
    shout:
      text: hello ${trigger.who}
  - name: second
    shout:
      text: "${steps.first.loud} again"
`)
	var ev events
	res := Run(context.Background(), wf, map[string]any{"who": "ann"}, Options{Recorder: &ev, Clock: &tickClock{}})
	if res.Status != out.OK {
		t.Fatalf("status %s, error %s", res.Status, res.Error)
	}
	if got := res.Steps[1].Output.(map[string]any)["loud"]; got != "HELLO ANN AGAIN" {
		t.Errorf("second output = %v", got)
	}
	if !reflect.DeepEqual(res.Steps[1].Input, map[string]any{"text": "HELLO ANN again"}) {
		t.Errorf("second input = %v", res.Steps[1].Input)
	}
	want := events{"run started test running", "step first ok attempt 1", "step second ok attempt 1", "run finished ok"}
	if !reflect.DeepEqual(ev, want) {
		t.Errorf("events\n%v\nwant\n%v", ev, want)
	}
	// The tick clock makes every duration exact.
	if res.Steps[0].Duration != time.Second || res.Finished.Sub(res.Started) != 5*time.Second {
		t.Errorf("durations %s, %s", res.Steps[0].Duration, res.Finished.Sub(res.Started))
	}
}

func TestValidatorKnowsRegisteredKind(t *testing.T) {
	_, errs := workflow.Parse("t.yaml", []byte(head+"  - name: a\n    shout: {txt: x}\n  - name: b\n    shout:\n      text: ${steps.a.quiet}\n"), nil)
	var got []string
	for _, e := range errs {
		got = append(got, e.Field+": "+e.Message)
	}
	want := []string{
		`shout.txt: unknown key "txt" (did you mean "text"?); the keys are fail and text`,
		"shout.text: is required",
		`shout.text: step "a" has no output "quiet"; shout steps give loud`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("errors\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRunStatuses(t *testing.T) {
	cases := []struct {
		name   string
		steps  string
		status string
		want   []string // step: status
		err    string
	}{
		{"a failure stops the run", `  - name: a
    shout: {text: x, fail: true}
  - name: b
    shout: {text: y}
`, out.Failed, []string{"a failed"}, `step "a": shout failed on purpose`},
		{"if false skips a step", `  - name: a
    if: ${trigger.go == "no"}
    shout: {text: x}
  - name: b
    shout: {text: y}
`, out.OK, []string{"a skipped", "b ok"}, ""},
		{"every step skipped", `  - name: a
    if: ${false}
    shout: {text: x}
`, out.Skipped, []string{"a skipped"}, ""},
		{"stop before any work", `  - name: halt
    if: ${trigger.go == "yes"}
    stop: nothing to do
  - name: b
    shout: {text: y}
`, out.Skipped, []string{"halt ok"}, ""},
		{"stop after work", `  - name: a
    shout: {text: x}
  - name: halt
    stop: done early
  - name: b
    shout: {text: y}
`, out.OK, []string{"a ok", "halt ok"}, ""},
		{"if that errors fails the step", `  - name: a
    if: ${trigger.missing == 1}
    shout: {text: x}
`, out.Failed, []string{"a failed"}, "no such key"},
		{"using a skipped step's output fails", `  - name: a
    if: ${false}
    shout: {text: x}
  - name: b
    shout: {text: "${steps.a.loud}"}
`, out.Failed, []string{"a skipped", "b failed"}, `step "a" did not run`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := Run(context.Background(), load(t, head+c.steps), map[string]any{"go": "yes"}, Options{Clock: &tickClock{}})
			var got []string
			for _, s := range res.Steps {
				got = append(got, s.Name+" "+s.Status)
			}
			if res.Status != c.status || !reflect.DeepEqual(got, c.want) {
				t.Errorf("status %s steps %v, want %s %v (error %q)", res.Status, got, c.status, c.want, res.Error)
			}
			if !strings.Contains(res.Error, c.err) {
				t.Errorf("error %q, want %q", res.Error, c.err)
			}
		})
	}
}

func TestStopIsRecorded(t *testing.T) {
	res := Run(context.Background(), load(t, head+"  - name: halt\n    stop: reason ${secrets.token}\n"), nil, Options{
		Secrets: secrets.FromEnv([]string{"ONQ_SECRET_TOKEN=t0ken"}),
	})
	s := res.Steps[0]
	if !s.Stopped || s.Output.(map[string]any)["reason"] != "reason t0ken" {
		t.Errorf("step = %+v", s)
	}
}

func TestCancelledRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := Run(ctx, load(t, head+"  - name: a\n    shout: {text: x}\n"), nil, Options{})
	if res.Status != out.Failed || !strings.Contains(res.Error, "stopped") {
		t.Errorf("status %s error %q", res.Status, res.Error)
	}
}
