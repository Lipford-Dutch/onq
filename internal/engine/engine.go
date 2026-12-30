// Package engine runs one workflow: its steps in order, their conditions,
// retries and timeouts, and the early stop. It knows nothing about triggers: whoever fires a
// workflow passes the payload to Run.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	// A resumed for_each step's Output holds the items it keeps.
	StepStarted(run *Result, step StepResult)
}

// ResumeKeeper is an optional interface a Recorder may implement to store
// where a rerun starts together with the run, so it survives a kill. It is
// told before RunStarted.
type ResumeKeeper interface {
	StartAt(steps []StepResult)
}

// Options are what a run needs besides the workflow and its payload.
type Options struct {
	FromStep string
	Prior    []StepResult
	// Rerun is set for a run that re-runs another. When its payload holds
	// a value history did not keep (MaskedFields), a step whose input uses
	// one fails instead of running.
	Rerun    bool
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
	Status       string // out.Running, out.OK, out.Failed, out.Cancelled or out.Skipped
	Payload      any
	Started      time.Time
	Finished     time.Time
	Steps        []StepResult // the steps that were reached, in order
	Error        string       // why the run failed, from the step that failed
	CancelledBy  string       // who cancelled it, when Status is out.Cancelled
}

// Cancelled is the cause a run's context is cancelled with when a person
// or a token stops the run: the run ends cancelled, not failed, and runs no
// on_failure steps. A run stopped any other way (serve shutting down, a
// signal) is failed.
type Cancelled struct {
	By string // keith, token:ci; "" when nobody is known
}

func (c Cancelled) Error() string {
	if c.By == "" {
		return "cancelled"
	}
	return "cancelled by " + c.By
}

// CancelCause is the Cancelled ctx was stopped with, if it was.
func CancelCause(ctx context.Context) (Cancelled, bool) {
	var c Cancelled
	if ctx.Err() == nil {
		return c, false
	}
	return c, errors.As(context.Cause(ctx), &c)
}

// StepResult is one attempt of one step.
type StepResult struct {
	Name     string
	Kind     string
	Status   string // out.OK, out.Failed, out.Cancelled or out.Skipped
	Attempt  int    // 1 for the first try; 0 when skipped
	Attempts int    // the most tries the step may have; 0 when skipped
	Input    any    // the resolved config; nil when skipped or unresolved
	Output   any
	Error    string
	Stopped  bool // this step ended the run early
	Started  time.Time
	Duration time.Duration
}

func (opts Options) defaults() (Clock, Recorder, secrets.Store) {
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
	return clock, rec, store
}

// Run runs wf with payload as trigger and returns the result. A run is
// cancelled when ctx was cancelled with a Cancelled cause, failed when a
// step fails, skipped when no step did any work (every step was skipped by
// its if, or a stop step ended the run before any other step ran), and ok
// otherwise.
func Run(ctx context.Context, wf *workflow.Workflow, payload any, opts Options) *Result {
	clock, rec, store := opts.defaults()
	if payload == nil {
		payload = map[string]any{}
	}
	// A kind that reads secrets from config.yaml finds them in the context.
	ctx = secrets.WithStore(ctx, store)
	if opts.Rerun && len(maskedLeaves(payload, store)) > 0 {
		ctx = withMaskedPayload(ctx)
	}
	res := &Result{
		Workflow:     wf.Slug,
		WorkflowHash: wf.Hash,
		WorkflowYAML: wf.YAML,
		Status:       out.Running,
		Payload:      payload,
		Started:      clock.Now(),
	}
	if keeper, ok := rec.(ResumeKeeper); ok {
		keeper.StartAt(ResumeSteps(wf, opts.FromStep, opts.Prior, res.Started, out.Running, ""))
	}
	rec.RunStarted(res)
	event := notify.Event{Type: "run.started", Workflow: wf.Slug, RunID: res.ID, Status: out.Running, Started: res.Started}
	notify.Publish(ctx, store, event)
	defer func() {
		switch res.Status {
		case out.Failed:
			event.Type = "run.failed"
		case out.Cancelled:
			event.Type, event.FailedStep = "run.cancelled", ""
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
	// A run cancelled by now runs no step, not even one its if would skip.
	if c, ok := CancelCause(ctx); ok {
		res.Status, res.Error, res.CancelledBy, res.Finished = out.Cancelled, c.Error(), c.By, clock.Now()
		KeepResume(wf, res, opts)
		rec.RunFinished(res)
		return res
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
			sr := reusedStep(st, p, clock.Now())
			vars.StepRan[st.Name] = p.Status != out.Skipped
			if vars.StepRan[st.Name] {
				vars.Steps[st.Name] = p.Output
			}
			res.Steps = append(res.Steps, sr)
			rec.StepFinished(res, sr)
			continue
		}
		var prev *forEachPrior
		if st.Name == opts.FromStep && i < len(opts.Prior) {
			prev = forEachPriorOf(st, opts.Prior[i])
		}
		sr := runStep(ctx, st, vars, clock, onStart, prev, func(sr StepResult) {
			if prev != nil && sr.Output == nil && (sr.Status == out.Failed || sr.Status == out.Cancelled) {
				// It ended before its items: the finished ones still count.
				sr.Input, sr.Output = opts.Prior[i].Input, keptItems(opts.Prior[i].Output)
			}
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
		if sr.Status == out.Failed || sr.Status == out.Cancelled {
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
	cancel, cancelled := CancelCause(ctx)
	cancelled = cancelled && failed
	if cancelled {
		// A cancel is not a failure: no on_failure, and the run says who.
		res.Error, res.CancelledBy = cancel.Error(), cancel.By
	}
	if failed && !cancelled && len(wf.OnFailure) > 0 {
		// Run on_failure steps once (never recursively) with a non-cancelled
		// context so cleanup/notification runs even after cancellation or timeout.
		vars.RunError = res.Error
		vars.RunFailedStep = failedStep
		runFailureSteps(context.WithoutCancel(ctx), wf, res, vars, clock, rec, onStart)
	}
	switch {
	case cancelled:
		res.Status = out.Cancelled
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

// reusedStep is how a resumed run records st, which it does not run: p is
// the step in the run it resumes.
func reusedStep(st *workflow.Step, p StepResult, at time.Time) StepResult {
	sr := StepResult{Name: st.Name, Kind: st.Kind, Status: out.Skipped, Started: at}
	if p.Status != out.Skipped {
		sr.Status, sr.Output = out.Reused, p.Output
	}
	return sr
}

// KeepResume records where a rerun that ended before its first step was going
// to start (ResumeSteps), its starting step cancelled or failed as res is.
// The steps carry the time res finished.
func KeepResume(wf *workflow.Workflow, res *Result, opts Options) {
	_, rec, _ := opts.defaults()
	for _, sr := range ResumeSteps(wf, opts.FromStep, opts.Prior, res.Finished, res.Status, res.Error) {
		res.Steps = append(res.Steps, sr)
		rec.StepFinished(res, sr)
	}
}

// ResumeSteps are the steps that say where a rerun starts, before a step of
// it ran: the steps it reuses, then the step it starts at, with this status
// and error and no attempt. Without them a rerun of that rerun would start at
// the beginning and do finished work again. A rerun that starts at the
// beginning, or cannot resume, has none.
func ResumeSteps(wf *workflow.Workflow, from string, prior []StepResult, at time.Time, status, errText string) []StepResult {
	if from == "" || ValidateResume(wf, from, prior) != nil {
		return nil
	}
	var all []StepResult
	for i, st := range wf.Steps {
		if st.Name != from {
			all = append(all, reusedStep(st, prior[i], at))
			continue
		}
		sr := StepResult{Name: st.Name, Kind: st.Kind, Status: status, Started: at, Error: errText}
		if i < len(prior) && forEachPriorOf(st, prior[i]) != nil {
			sr.Input, sr.Output = prior[i].Input, keptItems(prior[i].Output)
		}
		return append(all, sr)
	}
	return nil
}

// keptItems is the output of a for_each step that ended before any item of it
// ran, from output, the step's in the run being resumed: the finished items
// count, and in this run no item was tried or reached.
func keptItems(output any) any {
	prior, _ := output.(map[string]any)
	results, _ := prior["results"].([]any)
	o := maps.Clone(prior)
	statuses := make([]any, len(results))
	for i, r := range results {
		statuses[i] = "not reached"
		if r != nil {
			statuses[i] = out.OK
		}
	}
	o["statuses"] = statuses
	if _, ok := prior["attempts"]; ok {
		attempts := make([]any, len(results))
		for i := range attempts {
			attempts[i] = int64(0)
		}
		o["attempts"] = attempts
	}
	return o
}

// RunOnFailure runs a workflow's on_failure steps for a run that failed before
// its main steps started (e.g. cancelled while queued or abandoned on shutdown).
// It never recurses.
func RunOnFailure(ctx context.Context, wf *workflow.Workflow, res *Result, opts Options) {
	if len(wf.OnFailure) == 0 {
		return
	}
	clock, rec, store := opts.defaults()
	payload := res.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	fctx := secrets.WithStore(context.WithoutCancel(ctx), store)
	vars := workflow.Vars{
		Trigger:     payload,
		Steps:       map[string]any{},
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
	// Runs that never started have no step-ran flags, even during cleanup.
	runFailureSteps(fctx, wf, res, vars, clock, rec, onStart)
}

func runFailureSteps(fctx context.Context, wf *workflow.Workflow, res *Result, vars workflow.Vars, clock Clock, rec Recorder, onStart func(StepResult)) {
	for _, st := range wf.OnFailure {
		sr := runStep(fctx, st, vars, clock, onStart, nil, func(sr StepResult) {
			res.Steps = append(res.Steps, sr)
			rec.StepFinished(res, sr)
		})
		if vars.StepRan != nil {
			vars.StepRan[st.Name] = sr.Status == out.OK
		}
		if sr.Status == out.OK && sr.Output != nil {
			vars.Steps[st.Name] = sr.Output
		}
		if sr.Status == out.Failed || sr.Stopped {
			break
		}
	}
}

func stepTimeout(st *workflow.Step, kind steps.Kind) time.Duration {
	timeout := st.Timeout
	if d, ok := kind.(steps.DefaultTimeouter); ok && timeout <= 0 {
		timeout = d.DefaultTimeout()
	}
	if timeout <= 0 {
		timeout = workflow.DefaultTimeout
	}
	return timeout
}

func stepFinisher(ctx context.Context, clock Clock, sr *StepResult, emit func(StepResult)) func(string, error) StepResult {
	return func(status string, err error) StepResult {
		status, err = asCancel(ctx, status, err)
		sr.Status = status
		if err != nil {
			sr.Error = err.Error()
		}
		sr.Duration = clock.Now().Sub(sr.Started)
		emit(*sr)
		return *sr
	}
}

// runStep evaluates the step's if, resolves its config and runs it, again
// after a wait while it fails and its retry allows. emit is called once per
// attempt, or once for a skipped step; runStep returns the last attempt.
// prev, when not nil, holds a for_each step's items that finished in the
// run being resumed.
func runStep(ctx context.Context, st *workflow.Step, vars workflow.Vars, clock Clock, onStart func(StepResult), prev *forEachPrior, emit func(StepResult)) StepResult {
	attempts := 1
	if st.Retry != nil {
		attempts = st.Retry.Attempts
	}
	sr := StepResult{Name: st.Name, Kind: st.Kind, Started: clock.Now()}
	finish := stepFinisher(ctx, clock, &sr, emit)
	if st.If != nil {
		if err := checkMasked(ctx, st, "if", st.If, vars); err != nil {
			sr.Attempt, sr.Attempts = 1, attempts
			return finish(out.Failed, err)
		}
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
		return runForEachStep(ctx, st, kind, vars, attempts, clock, sr, onStart, prev, emit)
	}
	if err := checkMasked(ctx, st, "input", st.Config, vars); err != nil {
		return finish(out.Failed, err)
	}
	in, err := workflow.Resolve(ctx, st.Config, vars)
	if err != nil {
		return finish(out.Failed, err)
	}
	timeout := stepTimeout(st, kind)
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

// forEachPrior is what a for_each step did in the run being resumed: its
// items and the results of those that finished, null for the rest.
type forEachPrior struct {
	items   any
	results []any
}

// forEachPriorOf reads a failed or cancelled for_each step's stored output.
// It returns nil for any other step.
func forEachPriorOf(st *workflow.Step, p StepResult) *forEachPrior {
	if st.ForEach == nil || p.Name != st.Name || p.Kind != st.Kind || (p.Status != out.Failed && p.Status != out.Cancelled) {
		return nil
	}
	o, _ := p.Output.(map[string]any)
	in, _ := p.Input.(map[string]any)
	results, ok := o["results"].([]any)
	if _, failed := o["failed_index"]; !ok || !failed || in == nil {
		return nil
	}
	return &forEachPrior{items: in["for_each"], results: results}
}

// reuse is the results to keep for items, or nil when the items are not
// the ones the earlier run had.
func (p *forEachPrior) reuse(items []any) []any {
	if p == nil || len(p.results) != len(items) {
		return nil
	}
	a, err1 := json.Marshal(p.items)
	b, err2 := json.Marshal(items)
	if err1 != nil || err2 != nil || !bytes.Equal(a, b) {
		return nil
	}
	return p.results
}

// asCancel turns a failure into a cancel when a person or a token
// stopped the run.
func asCancel(ctx context.Context, status string, err error) (string, error) {
	if status == out.Failed {
		if c, ok := CancelCause(ctx); ok {
			return out.Cancelled, c
		}
	}
	return status, err
}

// runForEachStep resolves st.ForEach to a bounded list and runs kind once per
// item, sequentially or with bounded concurrency (st.MaxParallel), preserving
// input order in the output's results list. When an item fails, the output
// keeps the results of the items that finished, null for the others, and
// failed_index; prev's finished items are not run again.
func runForEachStep(
	ctx context.Context,
	st *workflow.Step,
	kind steps.Kind,
	vars workflow.Vars,
	attempts int,
	clock Clock,
	sr StepResult,
	onStart func(StepResult),
	prev *forEachPrior,
	emit func(StepResult),
) StepResult {
	finish := stepFinisher(ctx, clock, &sr, emit)
	sr.Attempt, sr.Attempts = 1, 1
	if err := checkMasked(ctx, st, "for_each list", st.ForEach, vars); err != nil {
		return finish(out.Failed, err)
	}
	rawItems, err := workflow.Resolve(ctx, st.ForEach, vars)
	if err != nil {
		return finish(out.Failed, fmt.Errorf("for_each: %w", err))
	}
	items, ok := rawItems.([]any)
	if !ok {
		return finish(out.Failed, fmt.Errorf("for_each: must give a list, got %s", steps.ResolvedType(rawItems)))
	}
	if len(items) > workflow.MaxForEachItems {
		return finish(out.Failed, fmt.Errorf("for_each: has %d items; at most %d are allowed", len(items), workflow.MaxForEachItems))
	}
	maxParallel := st.MaxParallel
	if maxParallel <= 0 {
		maxParallel = workflow.DefaultMaxParallel
	}
	timeout := stepTimeout(st, kind)
	sr.Status = out.Running
	sr.Input = map[string]any{
		"for_each":     items,
		"max_parallel": maxParallel,
	}
	results := make([]any, len(items))
	done := make([]bool, len(items))
	kept := false
	for i, r := range prev.reuse(items) {
		results[i], done[i] = r, r != nil
		kept = kept || done[i]
	}
	if onStart != nil {
		started := sr
		if kept {
			// Stored as the step starts, so a kill does not lose them. How
			// the other items ended is not known until the step ends.
			started.Output = map[string]any{"results": slices.Clone(results), "count": int64(len(items)), "failed_index": int64(firstNull(results))}
		}
		onStart(started)
	}
	if len(items) == 0 {
		sr.Output = map[string]any{
			"results": []any{},
			"count":   int64(0),
		}
		return finish(out.OK, nil)
	}
	// tries is how many attempts each item took in this run: 0 for one
	// reused or not reached. Kept only when the step has a retry.
	tries := make([]int64, len(items))
	// statuses is how each item ended, kept when the step fails: ok, failed
	// (it ran and did not finish), cancelled (stopped by a person, or cut
	// off when another item failed), or not reached.
	statuses := make([]string, len(items))
	for i := range statuses {
		statuses[i] = "not reached"
		if done[i] {
			statuses[i] = out.OK
		}
	}
	output := func(failedIndex int) any {
		o := map[string]any{"results": results, "count": int64(len(items))}
		if failedIndex >= 0 {
			o["failed_index"] = int64(failedIndex)
			_, byPerson := CancelCause(ctx)
			st := make([]any, len(statuses))
			for i, s := range statuses {
				if s == out.Failed && byPerson {
					s = out.Cancelled
				}
				st[i] = s
			}
			o["statuses"] = st
		}
		if st.Retry != nil {
			a := make([]any, len(tries))
			for i, n := range tries {
				a[i] = n
			}
			o["attempts"] = a
		}
		return o
	}
	if maxParallel == 1 {
		for i, item := range items {
			if done[i] {
				continue
			}
			if err := ctx.Err(); err != nil {
				statuses[i] = out.Failed
				sr.Output = output(i)
				return finish(out.Failed, fmt.Errorf("item %d: the run was stopped: %v", i, err))
			}
			outVal, n, err := runForEachItem(ctx, st, kind, vars, item, i, attempts, timeout, clock)
			tries[i] = int64(n)
			if err != nil {
				statuses[i] = out.Failed
				sr.Output = output(i)
				return finish(out.Failed, fmt.Errorf("item %d: %w", i, err))
			}
			results[i], statuses[i] = outVal, out.OK
		}
		sr.Output = output(-1)
		return finish(out.OK, nil)
	}

	gctx, cancelCause := context.WithCancelCause(ctx)
	cancel := func() { cancelCause(errOtherItemFailed) }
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
				if done[i] {
					continue
				}
				outVal, n, err := runForEachItem(gctx, st, kind, vars, items[i], i, attempts, timeout, clock)
				tries[i] = int64(n)
				if err != nil && n == 0 && gctx.Err() != nil {
					// Stopped before its first attempt: not reached.
					return
				}
				if err != nil {
					errMu.Lock()
					switch {
					case cutOff(gctx, ctx, err):
						statuses[i] = out.Cancelled
					case firstErr == nil:
						firstErr, firstErrIdx = err, i
						statuses[i] = out.Failed
					default:
						statuses[i] = out.Failed
					}
					errMu.Unlock()
					cancel()
					return
				}
				results[i], statuses[i] = outVal, out.OK
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		sr.Output = output(firstErrIdx)
		return finish(out.Failed, fmt.Errorf("item %d: %w", firstErrIdx, firstErr))
	}
	if err := ctx.Err(); err != nil {
		sr.Output = output(firstNull(results))
		return finish(out.Failed, fmt.Errorf("the run was stopped: %v", err))
	}
	sr.Output = output(-1)
	return finish(out.OK, nil)
}

// errOtherItemFailed is why a parallel for_each stops its other items.
var errOtherItemFailed = errors.New("another item failed")

// cutOff reports whether an item of a parallel for_each failed with err only
// because another item failed first and stopped it (gctx), not on its own
// and not because the run (ctx) was stopped.
func cutOff(gctx, ctx context.Context, err error) bool {
	if ctx.Err() != nil || !errors.Is(context.Cause(gctx), errOtherItemFailed) {
		return false
	}
	msg := err.Error()
	return errors.Is(err, context.Canceled) || strings.Contains(msg, errOtherItemFailed.Error()) ||
		strings.Contains(msg, "the run was stopped") || strings.Contains(msg, "context canceled")
}

// firstNull is the index of the first item without a result.
func firstNull(results []any) int {
	for i, r := range results {
		if r == nil {
			return i
		}
	}
	return 0
}

// runForEachItem runs one item, again while it fails and the retry allows,
// and returns its output and how many attempts it took.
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
) (any, int, error) {
	itemVars := vars
	itemVars.Item = item
	itemVars.Index = int64(index)
	if err := checkMasked(ctx, st, "input", st.Config, itemVars); err != nil {
		return nil, 0, err
	}
	in, err := workflow.Resolve(ctx, st.Config, itemVars)
	if err != nil {
		return nil, 0, err
	}
	for n := 1; ; n++ {
		if err := ctx.Err(); err != nil {
			return nil, n - 1, fmt.Errorf("the run was stopped: %v", err)
		}
		output, err := runAttempt(ctx, kind, in, timeout)
		if errors.Is(err, steps.ErrStop) {
			return nil, n, errors.New("stop is not allowed inside for_each")
		}
		if err == nil {
			return output, n, nil
		}
		if n >= attempts || ctx.Err() != nil {
			return nil, n, err
		}
		if err := clock.Sleep(ctx, st.Retry.Wait(n)); err != nil {
			return nil, n, err
		}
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
