package triggers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// Defaults when config.yaml does not say: how many runs execute at once,
// and how many firings of one workflow may wait with overlap: queue.
const (
	DefaultMaxRuns  = 8
	DefaultMaxQueue = 100
)

// Errors from Fire. Nothing is stored for them: the sender can try again
// (a webhook) or the item is offered again next time (a poll).
var (
	ErrStopping  = errors.New("onq is stopping")
	ErrQueueFull = errors.New("too many runs of this workflow are waiting")
	ErrBusy      = errors.New("a run of this workflow is still going (overlap: skip)")
)

// Runner starts runs for triggers through the same engine call and the
// same recorder as `onq run`. It keeps each workflow's overlap rule and
// bounds how many runs execute at once.
type Runner struct {
	db    *store.DB
	mcp   *mcp.Manager
	log   *Logger
	clock engine.Clock // nil: the real clock
	slots chan struct{}
	queue int // the most firings of one workflow that may wait

	ctx    context.Context // runs stop when it is cancelled
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	completed map[string]uint64
	sec       secrets.Store
	busy      map[string]*busy // by workflow slug
	cancels   map[int64]context.CancelCauseFunc
	onFinish  func(wf *workflow.Workflow, kind string, res *engine.Result)
	stopping  bool
}

// busy is one workflow's runs: how many have started and not finished, and
// the firings waiting their turn.
type busy struct {
	active  int
	skipped int
	queue   []*firing
}

// firing is one run that has fired and is stored as running.
type firing struct {
	meta      store.Meta
	wf        *workflow.Workflow
	kind      string
	payload   any
	rec       *store.Recorder
	red       *secrets.Redactor // secrets + this run's masked webhook values
	id        int64
	responder *syncResponder // non-nil for synchronous webhooks
}

// Queued is the status Fire gives a firing waiting its turn; the run is
// stored as running meanwhile.
const Queued = out.Queued

// Fired says what became of a firing: its run id, and out.Running, Queued
// or out.Skipped. Duplicate is true when a webhook's dedupe key matched an
// earlier delivery.
type Fired struct {
	ID        int64  `json:"run_id"`
	Status    string `json:"status"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

// NewRunner returns a Runner; maxRuns or maxQueue below 1 means the default.
// Runs start from base, with m added; nil base is context.Background().
func NewRunner(base context.Context, db *store.DB, m *mcp.Manager, sec secrets.Store, log *Logger, clock engine.Clock, maxRuns, maxQueue int) *Runner {
	if maxRuns < 1 {
		maxRuns = DefaultMaxRuns
	}
	if maxQueue < 1 {
		maxQueue = DefaultMaxQueue
	}
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(mcp.WithManager(base, m))
	return &Runner{completed: make(map[string]uint64), db: db, mcp: m, log: log, clock: clock, slots: make(chan struct{}, maxRuns), queue: maxQueue,
		ctx: ctx, cancel: cancel, sec: sec, busy: map[string]*busy{}, cancels: map[int64]context.CancelCauseFunc{}}
}

// SetOnFinish sets a callback invoked whenever a run finishes (or is abandoned).
func (r *Runner) SetOnFinish(fn func(wf *workflow.Workflow, kind string, res *engine.Result)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onFinish = fn
}

// SetSecrets swaps the secrets later runs use.
func (r *Runner) SetSecrets(sec secrets.Store) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sec = sec
}

func (r *Runner) now() time.Time {
	if r.clock != nil {
		return r.clock.Now()
	}
	return time.Now()
}

// Fire starts a run of wf, or queues or skips it as wf.Overlap says, and
// returns at once. kind is the trigger: schedule, webhook or poll. A firing
// that cannot run now is stored as a skipped run for a schedule, and for a
// webhook with overlap: skip; otherwise Fire stores nothing and returns
// ErrBusy or ErrQueueFull.
func (r *Runner) Fire(wf *workflow.Workflow, kind string, payload any) (Fired, error) {
	return r.FireMeta(wf, store.Meta{Trigger: kind}, payload)
}

// FireMeta is Fire with the run's stored trigger kind and the run it
// re-runs. The web UI fires by hand and re-runs through it, as kind
// manual, which a busy workflow stores as skipped, as a schedule does.
func (r *Runner) FireMeta(wf *workflow.Workflow, meta store.Meta, payload any) (Fired, error) {
	return r.fireWithResponder(wf, meta, payload, nil)
}

func (r *Runner) fireWithResponder(wf *workflow.Workflow, meta store.Meta, payload any, resp *syncResponder) (Fired, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return Fired{}, ErrStopping
	}
	kind := meta.Trigger
	if meta.WorkflowHash == "" {
		meta.WorkflowHash = wf.Hash
	}
	if meta.WorkflowYAML == "" {
		meta.WorkflowYAML = wf.YAML
	}
	stored, maskedVals := storedWebhookPayload(kind, payload)
	secRed := secrets.NewRedactor(r.sec)
	runRed := secRed.WithValues(maskedVals...)
	// Trigger payload is already masked field-by-field; use secRed when storing
	// the initial run row so sender-chosen values cannot blank unrelated fields,
	// then switch rec to runRed for step input, output, errors and events.
	rec := r.db.Recorder(secRed, meta)
	b := r.busy[wf.Slug]
	if b == nil {
		b = &busy{}
		r.busy[wf.Slug] = b
	}
	reason, full := "", false
	switch {
	case b.active == 0:
	case wf.Overlap == workflow.OverlapAllow && b.active < cap(r.slots)+r.queue:
	case wf.Overlap == workflow.OverlapAllow:
		reason, full = fmt.Sprintf("%d runs of this workflow are already active (overlap: allow)", b.active), true
	case wf.Overlap == workflow.OverlapQueue && len(b.queue) < r.queue:
	case wf.Overlap == workflow.OverlapQueue:
		reason, full = fmt.Sprintf("%d runs of this workflow are already waiting (overlap: queue)", r.queue), true
	default:
		reason = "the previous run of this workflow is still going (overlap: skip)"
		if kind == workflow.Webhook && b.skipped >= r.queue {
			full = true
		}
	}
	if reason != "" && (kind == workflow.Poll || (kind == workflow.Webhook && full)) {
		r.log.Log("not-fired", "workflow", wf.Slug, "trigger", kind, "reason", reason)
		if full {
			return Fired{}, ErrQueueFull
		}
		return Fired{}, ErrBusy
	}
	if reason != "" {
		id, err := rec.Skipped(wf.Slug, stored, r.now(), reason)
		if err != nil {
			return Fired{}, err
		}
		if kind == workflow.Webhook {
			b.skipped++
		}
		r.completed[out.Skipped]++
		r.log.Log("skipped", "workflow", wf.Slug, "trigger", kind, "run", id, "reason", reason)
		return Fired{ID: id, Status: out.Skipped}, nil
	}
	now := r.now()
	rec.SetRedactor(runRed)
	rec.StartAt(engine.ResumeSteps(wf, meta.FromStep, meta.Prior, now, out.Running, ""))
	rec.SetRedactor(secRed)
	if b.active > 0 && wf.Overlap == workflow.OverlapQueue {
		id, err := rec.ReserveQueued(wf.Slug, stored, now)
		if err != nil {
			return Fired{}, err
		}
		rec.SetRedactor(runRed)
		f := &firing{meta: meta, wf: wf, kind: kind, payload: payload, rec: rec, red: runRed, id: id, responder: resp}
		b.queue = append(b.queue, f)
		r.log.Log("queued", "workflow", wf.Slug, "trigger", kind, "run", id, "waiting", len(b.queue))
		return Fired{ID: id, Status: Queued}, nil
	}
	id, err := rec.Reserve(wf.Slug, stored, now)
	if err != nil {
		return Fired{}, err
	}
	rec.SetRedactor(runRed)
	f := &firing{meta: meta, wf: wf, kind: kind, payload: payload, rec: rec, red: runRed, id: id, responder: resp}
	b.active++
	r.start(f)
	return Fired{ID: id, Status: out.Running}, nil
}

// Cancel stops a running or queued run by id for by: an account, or
// token:<name>. It returns true if the run was found and cancelled (active
// process groups are killed via context cancel; queued runs are removed
// from the queue). Either way the run ends cancelled, not failed, and runs
// no on_failure steps.
func (r *Runner) Cancel(runID int64, by string) bool {
	r.mu.Lock()
	if cancel, ok := r.cancels[runID]; ok {
		r.mu.Unlock()
		cancel(engine.Cancelled{By: by})
		return true
	}
	var removed *firing
	var sec secrets.Store
	for _, b := range r.busy {
		for i, f := range b.queue {
			if f.id == runID {
				removed = f
				b.queue = append(b.queue[:i], b.queue[i+1:]...)
				sec = r.sec
				break
			}
		}
		if removed != nil {
			break
		}
	}
	r.mu.Unlock()
	if removed != nil {
		r.cancelQueued(removed, sec, by)
		return true
	}
	return false
}

// start runs f in its own goroutine. r.mu is held, and f can be cancelled
// before it is released: a caller may cancel a run as soon as it has the id.
func (r *Runner) start(f *firing) {
	r.log.Log("fired", "workflow", f.wf.Slug, "trigger", f.kind, "run", f.id)
	sec := r.sec
	runCtx, runCancel := context.WithCancelCause(r.ctx)
	r.cancels[f.id] = runCancel
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		r.execute(runCtx, f, sec)
		r.done(f.wf.Slug)
	}()
}

// execute waits for a free slot, then runs f through the engine. A run
// stopped before that runs no step.
func (r *Runner) execute(runCtx context.Context, f *firing, sec secrets.Store) {
	defer func() {
		r.mu.Lock()
		runCancel := r.cancels[f.id]
		delete(r.cancels, f.id)
		r.mu.Unlock()
		runCancel(nil)
	}()
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-runCtx.Done():
	}
	if runCtx.Err() != nil {
		// The first cause stands: a shutdown after a cancel does not undo it.
		if c, ok := engine.CancelCause(runCtx); ok {
			r.cancelQueued(f, sec, c.By)
			return
		}
		r.abandonWithReason(f, sec, "onq stopped before the run started")
		return
	}
	execCtx := notify.WithRedactor(runCtx, f.red)
	if f.responder != nil {
		execCtx = steps.WithResponder(execCtx, f.responder)
	}
	res := engine.Run(execCtx, f.wf, f.payload, engine.Options{FromStep: f.meta.FromStep, Prior: f.meta.Prior, Rerun: f.meta.RerunOf != 0, Secrets: sec, Recorder: f.rec, Clock: r.clock})
	if f.responder != nil {
		f.responder.Finish(res)
	}
	kv := []any{"workflow", f.wf.Slug, "run", f.id, "status", res.Status, "duration", res.Finished.Sub(res.Started)}
	if res.Error != "" {
		kv = append(kv, "error", f.red.String(res.Error))
	}
	r.log.Log("finished", kv...)
	if err := f.rec.Err(); err != nil {
		r.log.Log("history-failed", "workflow", f.wf.Slug, "run", f.id, "error", f.red.String(err.Error()))
	}
	r.notifyFinished(f.wf, f.kind, res)
}

func (r *Runner) notifyFinished(wf *workflow.Workflow, kind string, res *engine.Result) {
	r.mu.Lock()
	r.completed[res.Status]++
	fn := r.onFinish
	r.mu.Unlock()
	if fn != nil {
		fn(wf, kind, res)
	}
}

// done notes a run of slug finished and starts the next one waiting.
func (r *Runner) done(slug string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.busy[slug]
	b.active--
	if len(b.queue) > 0 && !r.stopping {
		f := b.queue[0]
		b.queue = b.queue[1:]
		b.active++
		r.start(f)
	} else if b.active == 0 {
		b.skipped = 0
	}
}

// abandon records a firing that never started as failed.
func (r *Runner) abandon(f *firing) {
	r.mu.Lock()
	sec := r.sec
	r.mu.Unlock()
	r.abandonWithReason(f, sec, "onq stopped before the run started")
}

// abandonWithReason is abandon with the reason the run failed. A rerun keeps
// where it was going to start.
func (r *Runner) abandonWithReason(f *firing, sec secrets.Store, reason string) {
	now := r.now()
	res := &engine.Result{
		ID:       f.id,
		Workflow: f.wf.Slug,
		Status:   out.Failed,
		Payload:  f.payload,
		Started:  now,
		Finished: now,
		Error:    reason,
	}
	engine.KeepResume(f.wf, res, engine.Options{FromStep: f.meta.FromStep, Prior: f.meta.Prior, Recorder: f.rec, Clock: r.clock})
	if len(f.wf.OnFailure) > 0 {
		failCtx := r.ctx
		if f.responder != nil {
			failCtx = steps.WithResponder(failCtx, f.responder)
		}
		engine.RunOnFailure(failCtx, f.wf, res, engine.Options{Secrets: sec, Recorder: f.rec, Clock: r.clock})
		now = r.now()
		res.Finished = now
	}
	notify.Publish(notify.WithRedactor(r.ctx, f.red), sec, notify.Event{Type: "run.failed", Workflow: f.wf.Slug, RunID: f.id, Status: out.Failed, Error: reason, Started: res.Started, Finished: &now})
	if err := f.rec.Abandon(now, reason); err != nil {
		r.log.Log("history-failed", "workflow", f.wf.Slug, "run", f.id, "error", f.red.String(err.Error()))
	}
	if f.responder != nil {
		f.responder.Finish(res)
	}
	r.log.Log("finished", "workflow", f.wf.Slug, "run", f.id, "status", out.Failed, "error", f.red.String(reason))
	r.notifyFinished(f.wf, f.kind, res)
}

// cancelQueued records a firing that never started as cancelled by who.
// It runs no on_failure steps. A rerun keeps where it was going to start.
func (r *Runner) cancelQueued(f *firing, sec secrets.Store, by string) {
	now := r.now()
	reason := engine.Cancelled{By: by}.Error()
	res := &engine.Result{
		ID:          f.id,
		Workflow:    f.wf.Slug,
		Status:      out.Cancelled,
		Payload:     f.payload,
		Started:     now,
		Finished:    now,
		Error:       reason,
		CancelledBy: by,
	}
	engine.KeepResume(f.wf, res, engine.Options{FromStep: f.meta.FromStep, Prior: f.meta.Prior, Recorder: f.rec, Clock: r.clock})
	notify.Publish(r.ctx, sec, notify.Event{Type: "run.cancelled", Workflow: f.wf.Slug, RunID: f.id, Status: out.Cancelled, Error: reason, Started: now, Finished: &now})
	if err := f.rec.Cancel(now, by); err != nil {
		r.log.Log("history-failed", "workflow", f.wf.Slug, "run", f.id, "error", err)
	}
	if f.responder != nil {
		f.responder.Finish(res)
	}
	r.log.Log("finished", "workflow", f.wf.Slug, "run", f.id, "status", out.Cancelled, "error", reason)
	r.notifyFinished(f.wf, f.kind, res)
}

// Running is how many runs have started and not finished.
func (r *Runner) Running() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, b := range r.busy {
		n += b.active
	}
	return n
}

// Stop refuses new firings, records those still waiting as failed, lets
// running runs finish for up to grace, then cancels them (their steps are
// stopped and they are recorded failed) and waits for them to end.
func (r *Runner) Stop(grace time.Duration) {
	r.mu.Lock()
	r.stopping = true
	var waiting []*firing
	for _, b := range r.busy {
		waiting = append(waiting, b.queue...)
		b.queue = nil
	}
	r.mu.Unlock()
	for _, f := range waiting {
		r.abandon(f)
	}
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		r.log.Log("stopping-runs", "running", r.Running(), "grace", grace)
		r.cancel()
		<-done
	}
	r.cancel()
}

// Kill cancels every run at once, for a second signal.
func (r *Runner) Kill() { r.cancel() }

// Wait returns when every run has ended.
func (r *Runner) Wait() { r.wg.Wait() }

// Completed counts terminal results since this runner started, including
// cancelled queued runs. History retention never decreases these counters.
func (r *Runner) Completed() map[string]uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.completed)
}
