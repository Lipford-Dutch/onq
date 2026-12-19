// Package engine runs one workflow: its steps in order, their conditions,
// retries and timeouts, and the early stop. It knows nothing about triggers: whoever fires a
// workflow passes the payload to Run.
package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// Clock gives the time and waits between retries, so tests do not depend
// on the real time or spend it.
type Clock interface {
	Now() time.Time
	// Sleep waits for d, or until ctx is done, and then returns ctx's error.
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Recorder is told what happens as a run goes. M2 stores history through it.
type Recorder interface {
	RunStarted(run *Result)
	StepFinished(run *Result, step StepResult) // once per attempt, and once for a skipped step
	RunFinished(run *Result)
}

// StepStarter is an optional interface a Recorder may implement to be told
// when a step attempt starts, so live views can show the active step as running.
type StepStarter interface {
	StepStarted(run *Result, step StepResult)
}

// Options are what a run needs besides the workflow and its payload.
type Options struct {
	FromStep string
	Prior    []StepResult
	Secrets  secrets.Store // nil: no secrets
	Recorder Recorder      // nil: nothing is told
	Clock    Clock         // nil: the real clock
}

// Result is one run.
type Result struct {
	ID           int64 // set by a Recorder that stores the run; 0 otherwise
	Workflow     string
	WorkflowHash string // SHA-256 hex digest of the workflow YAML at run time
	WorkflowYAML string // raw workflow YAML template at run time
	Status       string // out.Running, out.OK, out.Failed or out.Skipped
	Payload      any
	Started      time.Time
	Finished     time.Time
	Steps        []StepResult // the steps that were reached, in order
	Error        string       // why the run failed, from the step that failed
}

// StepResult is one attempt of one step.
type StepResult struct {
	Name     string
	Kind     string
	Status   string // out.OK, out.Failed or out.Skipped
	Attempt  int    // 1 for the first try; 0 when skipped
	Attempts int    // the most tries the step may have; 0 when skipped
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
	// A kind that reads secrets from config.yaml finds them in the context.
	ctx = secrets.WithStore(ctx, store)
	res := &Result{
		Workflow:     wf.Slug,
		WorkflowHash: wf.Hash,
		WorkflowYAML: wf.YAML,
		Status:       out.Running,
		Payload:      payload,
		Started:      clock.Now(),
	}
	rec.RunStarted(res)
	event := notify.Event{Type: "run.started", Workflow: wf.Slug, RunID: res.ID, Status: out.Running, Started: res.Started}
	notify.Publish(ctx, store, event)
	defer func() {
		switch res.Status {
		case out.Failed:
			event.Type = "run.failed"
		case out.OK:
			event.Type = "run.succeeded"
		default:
			return
		}
		event.Status, event.Finished, event.Error = res.Status, &res.Finished, res.Error
		notify.Publish(ctx, store, event)
	}()
	if err := ValidateResume(wf, opts.FromStep, opts.Prior); err != nil {
		res.Status, res.Error, res.Finished = out.Failed, err.Error(), clock.Now()
		rec.RunFinished(res)
		return res
	}

	vars := workflow.Vars{
		Trigger:     payload,
		Steps:       map[string]any{},
		StepRan:     map[string]bool{},
		Secrets:     store,
		RunID:       res.ID,
		RunWorkflow: wf.Slug,
	}
	onStart := func(sr StepResult) {
		if starter, ok := rec.(StepStarter); ok {
			starter.StepStarted(res, sr)
		}
	}
	worked, failed := false, false
	failedStep := ""
	resuming := opts.FromStep != ""
	for i, st := range wf.Steps {
		if st.Name == opts.FromStep {
			resuming = false
		}
		if resuming {
			p := opts.Prior[i]
			sr := StepResult{Name: st.Name, Kind: st.Kind, Status: out.Skipped, Started: clock.Now()}
			vars.StepRan[st.Name] = p.Status != out.Skipped
			if vars.StepRan[st.Name] {
				sr.Status, sr.Output = out.Reused, p.Output
				vars.Steps[st.Name] = p.Output
			}
			res.Steps = append(res.Steps, sr)
			rec.StepFinished(res, sr)
			continue
		}
		sr := runStep(ctx, st, vars, clock, onStart, func(sr StepResult) {
			res.Steps = append(res.Steps, sr)
			rec.StepFinished(res, sr)
		})
		if sr.Status == out.OK {
			vars.StepRan[st.Name] = true
			if sr.Output != nil {
				vars.Steps[st.Name] = sr.Output
			}
		} else {
			vars.StepRan[st.Name] = false
		}
		if sr.Status == out.Failed {
			failed = true
			failedStep = sr.Name
			event.FailedStep = sr.Name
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
	if failed && len(wf.OnFailure) > 0 {
		// Run on_failure steps once (never recursively) with a non-cancelled
		// context so cleanup/notification runs even after cancellation or timeout.
		vars.RunError = res.Error
		vars.RunFailedStep = failedStep
		fctx := context.WithoutCancel(ctx)
		for _, st := range wf.OnFailure {
			sr := runStep(fctx, st, vars, clock, onStart, func(sr StepResult) {
				res.Steps = append(res.Steps, sr)
				rec.StepFinished(res, sr)
			})
			if sr.Status == out.OK {
				vars.StepRan[st.Name] = true
				if sr.Output != nil {
					vars.Steps[st.Name] = sr.Output
				}
			} else {
				vars.StepRan[st.Name] = false
			}
			if sr.Status == out.Failed || sr.Stopped {
				break
			}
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

// RunOnFailure runs a workflow's on_failure steps for a run that failed before
// its main steps started (e.g. cancelled while queued or abandoned on shutdown).
// It never recurses.
func RunOnFailure(ctx context.Context, wf *workflow.Workflow, res *Result, opts Options) {
	if len(wf.OnFailure) == 0 {
		return
	}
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
	payload := res.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	fctx := secrets.WithStore(context.WithoutCancel(ctx), store)
	vars := workflow.Vars{
		Trigger:     payload,
		Steps:       map[string]any{},
		StepRan:     map[string]bool{},
		Secrets:     store,
		RunID:       res.ID,
		RunWorkflow: wf.Slug,
		RunError:    res.Error,
	}
	onStart := func(sr StepResult) {
		if starter, ok := rec.(StepStarter); ok {
			starter.StepStarted(res, sr)
		}
	}
	for _, st := range wf.OnFailure {
		sr := runStep(fctx, st, vars, clock, onStart, func(sr StepResult) {
			res.Steps = append(res.Steps, sr)
			rec.StepFinished(res, sr)
		})
		if sr.Status == out.OK && sr.Output != nil {
			vars.Steps[st.Name] = sr.Output
		}
		if sr.Status == out.Failed || sr.Stopped {
			break
		}
	}
}

// runStep evaluates the step's if, resolves its config and runs it, again
// after a wait while it fails and its retry allows. emit is called once per
// attempt, or once for a skipped step; runStep returns the last attempt.
func runStep(ctx context.Context, st *workflow.Step, vars workflow.Vars, clock Clock, onStart, emit func(StepResult)) StepResult {
	attempts := 1
	if st.Retry != nil {
		attempts = st.Retry.Attempts
	}
	sr := StepResult{Name: st.Name, Kind: st.Kind, Started: clock.Now()}
	finish := func(status string, err error) StepResult {
		sr.Status = status
		if err != nil {
			sr.Error = err.Error()
		}
		sr.Duration = clock.Now().Sub(sr.Started)
		emit(sr)
		return sr
	}
	if st.If != nil {
		v, err := workflow.Resolve(ctx, st.If, vars)
		if err == nil {
			if b, ok := v.(bool); !ok {
				err = fmt.Errorf("gave %v, not true or false", v)
			} else if !b {
				return finish(out.Skipped, nil)
			}
		}
		if err != nil {
			sr.Attempt, sr.Attempts = 1, attempts
			return finish(out.Failed, fmt.Errorf("if: %w", err))
		}
	}
	// Failures before the step itself runs would fail the same way again,
	// so they are not retried.
	sr.Attempt, sr.Attempts = 1, attempts
	if err := ctx.Err(); err != nil {
		return finish(out.Failed, fmt.Errorf("the run was stopped: %v", err))
	}
	kind, ok := steps.Lookup(st.Kind)
	if !ok {
		return finish(out.Failed, fmt.Errorf("unknown step kind %q", st.Kind))
	}
	if st.ForEach != nil {
		return runForEachStep(ctx, st, kind, vars, attempts, clock, sr, onStart, emit)
	}
	in, err := workflow.Resolve(ctx, st.Config, vars)
	if err != nil {
		return finish(out.Failed, err)
	}
	timeout := st.Timeout
	if d, ok := kind.(steps.DefaultTimeouter); ok && timeout <= 0 {
		timeout = d.DefaultTimeout()
	}
	if timeout <= 0 {
		timeout = workflow.DefaultTimeout
	}
	started := sr.Started
	for n := 1; ; n++ {
		if n > 1 {
			started = clock.Now()
		}
		sr = StepResult{Name: st.Name, Kind: st.Kind, Status: out.Running, Attempt: n, Attempts: attempts, Started: started, Input: in}
		if onStart != nil {
			onStart(sr)
		}
		output, err := runAttempt(ctx, kind, in, timeout)
		sr.Output = output
		if errors.Is(err, steps.ErrStop) {
			sr.Stopped = true
			return finish(out.OK, nil)
		}
		if err == nil {
			return finish(out.OK, nil)
		}
		last := finish(out.Failed, err)
		if n >= attempts || ctx.Err() != nil {
			return last
		}
		if clock.Sleep(ctx, st.Retry.Wait(n)) != nil {
			return last
		}
	}
}

// runForEachStep resolves st.ForEach to a bounded list and runs kind once per
// item, sequentially or with bounded concurrency (st.MaxParallel), preserving
// input order in the output's results list.
func runForEachStep(
	ctx context.Context,
	st *workflow.Step,
	kind steps.Kind,
	vars workflow.Vars,
	attempts int,
	clock Clock,
	sr StepResult,
	onStart, emit func(StepResult),
) StepResult {
	finish := func(status string, err error) StepResult {
		sr.Status = status
		if err != nil {
			sr.Error = err.Error()
		}
		sr.Duration = clock.Now().Sub(sr.Started)
		emit(sr)
		return sr
	}
	sr.Attempt, sr.Attempts = 1, 1
	rawItems, err := workflow.Resolve(ctx, st.ForEach, vars)
	if err != nil {
		return finish(out.Failed, fmt.Errorf("for_each: %w", err))
	}
	items, ok := rawItems.([]any)
	if !ok {
		return finish(out.Failed, fmt.Errorf("for_each: must give a list, got %s", valueTypeWord(rawItems)))
	}
	if len(items) > workflow.MaxForEachItems {
		return finish(out.Failed, fmt.Errorf("for_each: has %d items; at most %d are allowed", len(items), workflow.MaxForEachItems))
	}
	maxParallel := st.MaxParallel
	if maxParallel <= 0 {
		maxParallel = workflow.DefaultMaxParallel
	}
	timeout := st.Timeout
	if d, ok := kind.(steps.DefaultTimeouter); ok && timeout <= 0 {
		timeout = d.DefaultTimeout()
	}
	if timeout <= 0 {
		timeout = workflow.DefaultTimeout
	}
	sr.Status = out.Running
	sr.Input = map[string]any{
		"for_each":     items,
		"max_parallel": maxParallel,
	}
	if onStart != nil {
		onStart(sr)
	}
	if len(items) == 0 {
		sr.Output = map[string]any{
			"results": []any{},
			"count":   int64(0),
		}
		return finish(out.OK, nil)
	}
	results := make([]any, len(items))
	if maxParallel == 1 {
		for i, item := range items {
			if err := ctx.Err(); err != nil {
				return finish(out.Failed, fmt.Errorf("item %d: the run was stopped: %v", i, err))
			}
			outVal, err := runForEachItem(ctx, st, kind, vars, item, i, attempts, timeout, clock)
			if err != nil {
				return finish(out.Failed, fmt.Errorf("item %d: %w", i, err))
			}
			results[i] = outVal
		}
		sr.Output = map[string]any{
			"results": results,
			"count":   int64(len(items)),
		}
		return finish(out.OK, nil)
	}

	gctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		nextIdx     atomic.Int64
		errMu       sync.Mutex
		firstErr    error
		firstErrIdx = -1
		wg          sync.WaitGroup
	)
	workers := min(maxParallel, len(items))
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if gctx.Err() != nil {
					return
				}
				i := int(nextIdx.Add(1) - 1)
				if i >= len(items) {
					return
				}
				outVal, err := runForEachItem(gctx, st, kind, vars, items[i], i, attempts, timeout, clock)
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
						firstErrIdx = i
					}
					errMu.Unlock()
					cancel()
					return
				}
				results[i] = outVal
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return finish(out.Failed, fmt.Errorf("item %d: %w", firstErrIdx, firstErr))
	}
	if err := ctx.Err(); err != nil {
		return finish(out.Failed, fmt.Errorf("the run was stopped: %v", err))
	}
	sr.Output = map[string]any{
		"results": results,
		"count":   int64(len(items)),
	}
	return finish(out.OK, nil)
}

func runForEachItem(
	ctx context.Context,
	st *workflow.Step,
	kind steps.Kind,
	vars workflow.Vars,
	item any,
	index int,
	attempts int,
	timeout time.Duration,
	clock Clock,
) (any, error) {
	itemVars := vars
	itemVars.Item = item
	itemVars.Index = int64(index)
	in, err := workflow.Resolve(ctx, st.Config, itemVars)
	if err != nil {
		return nil, err
	}
	for n := 1; ; n++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("the run was stopped: %v", err)
		}
		output, err := runAttempt(ctx, kind, in, timeout)
		if errors.Is(err, steps.ErrStop) {
			return nil, errors.New("stop is not allowed inside for_each")
		}
		if err == nil {
			return output, nil
		}
		if n >= attempts || ctx.Err() != nil {
			return nil, err
		}
		if err := clock.Sleep(ctx, st.Retry.Wait(n)); err != nil {
			return nil, err
		}
	}
}

func valueTypeWord(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "text"
	case int64, float64:
		return "a number"
	case bool:
		return "true or false"
	case map[string]any:
		return "a map"
	case []any:
		return "a list"
	default:
		return fmt.Sprintf("%T", v)
	}
}

// errTimeout is the cause of a context cancelled by a step's timeout.
type errTimeout time.Duration

func (e errTimeout) Error() string {
	s := time.Duration(e).String() // 30s, 5m0s, 1h0m0s
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return "timed out after " + s
}

// runAttempt runs the step once, cancelling it when timeout passes. A
// command step's whole process group is killed on that cancel.
func runAttempt(ctx context.Context, kind steps.Kind, in any, timeout time.Duration) (any, error) {
	actx, cancel := context.WithTimeoutCause(ctx, timeout, errTimeout(timeout))
	defer cancel()
	output, err := kind.Run(actx, in)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(actx), errTimeout(timeout)) {
		return output, errTimeout(timeout)
	}
	return output, err
}

type nopRecorder struct{}

func (nopRecorder) RunStarted(*Result)               {}
func (nopRecorder) StepFinished(*Result, StepResult) {}
func (nopRecorder) RunFinished(*Result)              {}
