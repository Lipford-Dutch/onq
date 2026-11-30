// Package engine runs one workflow: its steps in order, their conditions
// and the early stop. It knows nothing about triggers: whoever fires a
// workflow passes the payload to Run.
package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// Clock gives the time, so tests do not depend on the real one.
type Clock interface{ Now() time.Time }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// Recorder is told what happens as a run goes. M2 stores history through it.
type Recorder interface {
	RunStarted(run *Result)
	StepFinished(run *Result, step StepResult) // once per attempt, and once for a skipped step
	RunFinished(run *Result)
}

// Options are what a run needs besides the workflow and its payload.
type Options struct {
	Secrets  secrets.Store // nil: no secrets
	Recorder Recorder      // nil: nothing is told
	Clock    Clock         // nil: the real clock
}

// Result is one run.
type Result struct {
	Workflow string
	Status   string // out.Running, out.OK, out.Failed or out.Skipped
	Payload  any
	Started  time.Time
	Finished time.Time
	Steps    []StepResult // the steps that were reached, in order
	Error    string       // why the run failed, from the step that failed
}

// StepResult is one attempt of one step.
type StepResult struct {
	Name     string
	Kind     string
	Status   string // out.OK, out.Failed or out.Skipped
	Attempt  int    // 1 for the first try; 0 when skipped
	Input    any    // the resolved config; nil when skipped or unresolved
	Output   any
	Error    string
	Stopped  bool // this step ended the run early
	Started  time.Time
	Duration time.Duration
}

// Run runs wf with payload as trigger and returns the result. A run is
// failed when a step fails, skipped when no step did any work (every step
// was skipped by its if, or a stop step ended the run before any other step
// ran), and ok otherwise.
func Run(ctx context.Context, wf *workflow.Workflow, payload any, opts Options) *Result {
	clock := opts.Clock
	if clock == nil {
		clock = realClock{}
	}
	rec := opts.Recorder
	if rec == nil {
		rec = nopRecorder{}
	}
	store := opts.Secrets
	if store == nil {
		store = secrets.FromEnv(nil)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	res := &Result{Workflow: wf.Slug, Status: out.Running, Payload: payload, Started: clock.Now()}
	rec.RunStarted(res)

	vars := workflow.Vars{Trigger: payload, Steps: map[string]any{}, Secrets: store}
	worked, failed := false, false
	for _, st := range wf.Steps {
		sr := runStep(ctx, st, vars, clock)
		res.Steps = append(res.Steps, sr)
		rec.StepFinished(res, sr)
		if sr.Status == out.OK && sr.Output != nil {
			vars.Steps[st.Name] = sr.Output
		}
		if sr.Status == out.Failed {
			failed = true
			res.Error = fmt.Sprintf("step %q: %s", sr.Name, sr.Error)
			break
		}
		if sr.Stopped {
			break
		}
		if sr.Status == out.OK {
			worked = true
		}
	}
	switch {
	case failed:
		res.Status = out.Failed
	case worked:
		res.Status = out.OK
	default:
		res.Status = out.Skipped
	}
	res.Finished = clock.Now()
	rec.RunFinished(res)
	return res
}

// runStep evaluates the step's if, resolves its config and runs it once.
func runStep(ctx context.Context, st *workflow.Step, vars workflow.Vars, clock Clock) StepResult {
	sr := StepResult{Name: st.Name, Kind: st.Kind, Started: clock.Now()}
	finish := func(status string, err error) StepResult {
		sr.Status = status
		if err != nil {
			sr.Error = err.Error()
		}
		sr.Duration = clock.Now().Sub(sr.Started)
		return sr
	}
	if st.If != nil {
		v, err := workflow.Resolve(ctx, st.If, vars)
		if err != nil {
			sr.Attempt = 1
			return finish(out.Failed, fmt.Errorf("if: %w", err))
		}
		b, ok := v.(bool)
		if !ok {
			sr.Attempt = 1
			return finish(out.Failed, fmt.Errorf("if: gave %v, not true or false", v))
		}
		if !b {
			return finish(out.Skipped, nil)
		}
	}
	sr.Attempt = 1
	if err := ctx.Err(); err != nil {
		return finish(out.Failed, fmt.Errorf("the run was stopped: %v", err))
	}
	kind, ok := steps.Lookup(st.Kind)
	if !ok {
		return finish(out.Failed, fmt.Errorf("unknown step kind %q", st.Kind))
	}
	in, err := workflow.Resolve(ctx, st.Config, vars)
	if err != nil {
		return finish(out.Failed, err)
	}
	sr.Input = in
	output, err := kind.Run(ctx, in)
	sr.Output = output
	if errors.Is(err, steps.ErrStop) {
		sr.Stopped = true
		return finish(out.OK, nil)
	}
	if err != nil {
		return finish(out.Failed, err)
	}
	return finish(out.OK, nil)
}

type nopRecorder struct{}

func (nopRecorder) RunStarted(*Result)               {}
func (nopRecorder) StepFinished(*Result, StepResult) {}
func (nopRecorder) RunFinished(*Result)              {}
