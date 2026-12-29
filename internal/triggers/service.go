package triggers

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// DefaultScanEvery is how often the workflows folder is checked for changes.
const DefaultScanEvery = 2 * time.Second

// Options are what a Service needs.
type Options struct {
	Dir         string // the workflows folder
	DB          *store.DB
	MCP         *mcp.Manager
	Base        context.Context // what steps need besides the MCP manager, such as the agents; nil: context.Background()
	Log         *Logger
	Secrets     secrets.Store
	SecretsFile string                        // watched: when it changes, LoadSecrets is called; "" to not watch
	LoadSecrets func() (secrets.Store, error) // reads the secrets again
	Clock       Clock                         // schedules and polls; nil: the real clock
	EngineClock engine.Clock                  // runs; nil: the real clock
	MaxRuns     int                           // 0: DefaultMaxRuns
	MaxQueue    int                           // 0: DefaultMaxQueue
	ScanEvery   time.Duration                 // 0: DefaultScanEvery
}

// Service loads the workflows in a folder, runs their triggers and reloads
// them when a file changes.
type Service struct {
	opts   Options
	clock  Clock
	runner *Runner
	log    *Logger

	ctx    context.Context // triggers stop when it is cancelled
	cancel context.CancelFunc
	loop   sync.WaitGroup

	mu       sync.RWMutex
	sec      secrets.Store
	secStat  fileStat
	entries  map[string]*entry             // by file name
	hooks    map[string]*workflow.Workflow // by webhook path
	health   map[string]TriggerHealth      // by workflow slug
	started  bool
	scanning sync.Mutex

	hookLimit *rateLimit // by webhook path
	dedupeMu  sync.Mutex // serializes webhook dedupe check-and-fire
}

// TriggerHealth is the live trigger state of one workflow.
type TriggerHealth struct {
	LastPoll    time.Time `json:"last_poll,omitempty"`
	LastPollErr string    `json:"last_poll_error,omitempty"`
	NextFire    time.Time `json:"next_fire,omitempty"`
}

// entry is one workflow file and the version of it that is running.
type entry struct {
	stat    fileStat
	sum     [32]byte           // of the running version
	wf      *workflow.Workflow // the last good version; nil if there never was one
	invalid []string           // the current file's errors; nil when it is valid
	blocked bool               // invalid only because another workflow has its webhook path: tried again on every scan
	stop    func()             // stops its schedule or poll; nil for a webhook
}

type fileStat struct {
	size  int64
	mtime time.Time
}

// New returns a Service; Start loads the workflows and starts the triggers.
func New(opts Options) *Service {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.ScanEvery <= 0 {
		opts.ScanEvery = DefaultScanEvery
	}
	if opts.Secrets == nil {
		opts.Secrets = secrets.FromEnv(nil)
	}
	if opts.Log == nil {
		opts.Log = NewLogger(nopWriter{}, nil)
	}
	base := opts.Base
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(mcp.WithManager(base, opts.MCP))
	s := &Service{
		opts: opts, clock: opts.Clock, log: opts.Log, ctx: ctx, cancel: cancel,
		runner:  NewRunner(base, opts.DB, opts.MCP, opts.Secrets, opts.Log, opts.EngineClock, opts.MaxRuns, opts.MaxQueue),
		sec:     opts.Secrets,
		secStat: statOf(opts.SecretsFile),
		entries: map[string]*entry{}, hooks: map[string]*workflow.Workflow{}, health: map[string]TriggerHealth{},
		hookLimit: newRateLimit(hookBurst, hookRate),
	}
	s.runner.SetOnFinish(s.onRunFinished)
	return s
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }

// Runner is the Service's runner.
func (s *Service) Runner() *Runner { return s.runner }

// Start loads every workflow, starts the triggers of the valid ones, and
// checks the folder for changes every ScanEvery until Stop.
func (s *Service) Start() {
	s.Scan()
	s.mu.Lock()
	s.started = true
	s.mu.Unlock()
	s.loop.Add(1)
	go func() {
		defer s.loop.Done()
		t := time.NewTicker(s.opts.ScanEvery)
		defer t.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-t.C:
				s.Scan()
			}
		}
	}()
}

// Stop stops every trigger and the folder checks, then stops the runner:
// running runs get up to grace to finish.
func (s *Service) Stop(grace time.Duration) {
	s.cancel()
	s.loop.Wait()
	s.scanning.Lock()
	s.mu.Lock()
	var stops []func()
	for _, e := range s.entries {
		if e.stop != nil {
			stops = append(stops, e.stop)
			e.stop = nil
		}
	}
	s.hooks = map[string]*workflow.Workflow{}
	s.mu.Unlock()
	s.scanning.Unlock()
	for _, stop := range stops {
		stop()
	}
	s.runner.Stop(grace)
}

// Loaded is one workflow file as serve has it.
type Loaded struct {
	File     string             // the file name in the workflows folder
	Workflow *workflow.Workflow // the version that runs; nil if the file was never valid
	Invalid  []string           // the file's errors as it is now; nil when it is valid
	Health   TriggerHealth      // live trigger health (last poll, error, next fire)
}

// Loaded lists every workflow file serve knows, sorted by file name.
func (s *Service) Loaded() []Loaded {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := make([]Loaded, 0, len(s.entries))
	for name, e := range s.entries {
		var h TriggerHealth
		if e.wf != nil {
			h = s.health[e.wf.Slug]
		}
		list = append(list, Loaded{File: name, Workflow: e.wf, Invalid: e.invalid, Health: h})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].File < list[j].File })
	return list
}

// Lookup returns the first loaded file for slug, including invalid files.
func (s *Service) Lookup(slug string) (Loaded, bool) {
	for _, l := range s.Loaded() {
		if workflow.Slug(l.File) == slug {
			return l, true
		}
	}
	return Loaded{}, false
}

// Dir is the workflows folder.
func (s *Service) Dir() string { return s.opts.Dir }

// Secrets is the secrets serve uses now; they change when the file does.
func (s *Service) Secrets() secrets.Store { return s.secrets() }

// Health counts the workflows running, paused, invalid and with failing polls.
type Health struct {
	Workflows  int `json:"workflows"`
	Paused     int `json:"paused"`
	Invalid    int `json:"invalid"`
	PollErrors int `json:"poll_errors"`
}

// Health returns the counts.
func (s *Service) Health() Health {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var h Health
	for _, e := range s.entries {
		if e.wf != nil {
			h.Workflows++
			if !e.wf.Enabled() {
				h.Paused++
			}
			if th, ok := s.health[e.wf.Slug]; ok && th.LastPollErr != "" {
				h.PollErrors++
			}
		}
		if e.invalid != nil {
			h.Invalid++
		}
	}
	return h
}

// setNextFire records the next scheduled fire time for a workflow.
func (s *Service) setNextFire(slug string, next time.Time) {
	s.mu.Lock()
	h := s.health[slug]
	h.NextFire = next
	s.health[slug] = h
	s.mu.Unlock()
	if s.opts.DB != nil {
		_ = s.opts.DB.SetTriggerHealth(slug, store.TriggerHealth{
			LastPoll: h.LastPoll, LastPollErr: h.LastPollErr, NextFire: h.NextFire,
		})
	}
}

// recordPoll records the outcome of one poll attempt and the next poll time.
func (s *Service) recordPoll(slug string, at time.Time, err error, next time.Time) {
	errMsg := ""
	if err != nil {
		errMsg = secrets.NewRedactor(s.secrets()).String(err.Error())
	}
	h := TriggerHealth{LastPoll: at, LastPollErr: errMsg, NextFire: next}
	s.mu.Lock()
	s.health[slug] = h
	s.mu.Unlock()
	if s.opts.DB != nil {
		_ = s.opts.DB.SetTriggerHealth(slug, store.TriggerHealth{
			LastPoll: h.LastPoll, LastPollErr: h.LastPollErr, NextFire: h.NextFire,
		})
	}
}

func (s *Service) clearHealth(slug string) {
	s.mu.Lock()
	delete(s.health, slug)
	s.mu.Unlock()
	if s.opts.DB != nil {
		_ = s.opts.DB.ClearTriggerHealth(slug)
	}
}

// onRunFinished fires any enabled on.run workflows matching res.Status.
// A run that was itself triggered by on.run NEVER triggers on.run again.
func (s *Service) onRunFinished(wf *workflow.Workflow, triggerKind string, res *engine.Result) {
	if triggerKind == workflow.Run || wf == nil || res == nil {
		return
	}
	s.mu.RLock()
	var watchers []*workflow.Workflow
	for _, e := range s.entries {
		if e.wf == nil || !e.wf.Enabled() || e.wf.Trigger.Kind != workflow.Run {
			continue
		}
		if e.wf.Slug == wf.Slug {
			continue
		}
		if e.wf.Trigger.RunStatus != res.Status {
			continue
		}
		if len(e.wf.Trigger.RunWorkflows) > 0 && !slices.Contains(e.wf.Trigger.RunWorkflows, wf.Slug) {
			continue
		}
		watchers = append(watchers, e.wf)
	}
	s.mu.RUnlock()
	if len(watchers) == 0 {
		return
	}
	payload := map[string]any{
		"run_id":      res.ID,
		"workflow":    wf.Slug,
		"status":      res.Status,
		"error":       res.Error,
		"trigger":     triggerKind,
		"started_at":  res.Started.UTC().Format(time.RFC3339),
		"finished_at": res.Finished.UTC().Format(time.RFC3339),
	}
	for _, w := range watchers {
		s.fire(w, workflow.Run, payload)
	}
}

func (s *Service) secrets() secrets.Store {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sec
}

func statOf(path string) fileStat {
	if path == "" {
		return fileStat{}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return fileStat{}
	}
	return fileStat{fi.Size(), fi.ModTime()}
}

// Scan checks the folder once: a new or changed file is loaded, and its
// trigger swapped in when it is valid; an invalid one keeps the last good
// version running; a removed one stops. A changed secrets file is read
// again and every workflow checked against it.
func (s *Service) Scan() {
	s.scanning.Lock()
	defer s.scanning.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	force := false
	if st := statOf(s.opts.SecretsFile); st != s.secStat && s.opts.LoadSecrets != nil {
		s.secStat = st
		sec, err := s.opts.LoadSecrets()
		if err != nil {
			s.log.Log("secrets-invalid", "error", err)
		} else {
			s.mu.Lock()
			s.sec = sec
			s.mu.Unlock()
			s.runner.SetSecrets(sec)
			if s.opts.MCP != nil {
				s.opts.MCP.SetSecrets(sec)
			}
			s.log.SetRedactor(secrets.NewRedactor(sec))
			s.log.Log("secrets-reloaded")
			force = true
		}
	}
	files, err := s.files()
	if err != nil {
		s.log.Log("scan-failed", "dir", s.opts.Dir, "error", err)
		return
	}
	seen := map[string]bool{}
	for _, name := range files {
		seen[name] = true
	}
	// Removed files go first, so a renamed file does not find its webhook
	// path still held by its old name.
	s.mu.Lock()
	var removed []*entry
	for name, e := range s.entries {
		if !seen[name] {
			removed = append(removed, e)
			delete(s.entries, name)
			delete(s.health, workflow.Slug(name))
			s.log.Log("removed", "workflow", workflow.Slug(name))
		}
	}
	s.rebuildHooks()
	s.mu.Unlock()
	for _, e := range removed {
		if e.stop != nil {
			e.stop()
		}
		if e.wf != nil && s.opts.DB != nil {
			_ = s.opts.DB.ClearTriggerHealth(e.wf.Slug)
		}
	}
	for _, name := range files {
		s.load(name, force)
	}
	// A file loaded above may have given up the path an earlier one wants.
	for _, name := range files {
		if s.isBlocked(name) {
			s.load(name, false)
		}
	}
}

// isBlocked reports whether a file waits for another's webhook path.
func (s *Service) isBlocked(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e := s.entries[name]
	return e != nil && e.blocked
}

// files lists the .yaml files in the folder, sorted.
func (s *Service) files() ([]string, error) {
	des, err := os.ReadDir(s.opts.Dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, d := range des {
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".yaml") {
			names = append(names, d.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// load (re)loads one file when it changed, when force is set, or while it
// waits for another's webhook path. Entries
// are replaced, never changed in place, so Health reads them safely.
func (s *Service) load(name string, force bool) {
	path := filepath.Join(s.opts.Dir, name)
	st := statOf(path)
	s.mu.RLock()
	old := s.entries[name]
	catchUp := !s.started
	s.mu.RUnlock()
	if old != nil && old.stat == st && !force && !old.blocked {
		return
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return // removed since the listing; the next scan drops it
	}
	var e entry
	if old != nil {
		e = *old
	}
	e.stat, e.blocked = st, false
	sum := sha256.Sum256(src)
	if e.wf != nil && e.invalid == nil && sum == e.sum && !force {
		s.put(name, &e) // touched, not changed
		return
	}
	wf, errs := workflow.Parse(name, src, s.secrets())
	if len(errs) == 0 {
		errs = workflow.Link(s.ctx, wf, false)
	}
	var msgs []string
	for _, err := range errs {
		msgs = append(msgs, err.String())
	}
	if len(msgs) == 0 {
		if msg := s.pathTaken(name, wf); msg != "" {
			msgs = append(msgs, msg)
			e.blocked = true
		}
	}
	if len(msgs) > 0 {
		if e.blocked && old != nil && old.blocked && slices.Equal(old.invalid, msgs) {
			s.put(name, &e) // still waiting, and already logged
			return
		}
		for _, m := range msgs {
			s.log.Log("invalid", "workflow", wf.Slug, "error", m)
		}
		if e.wf != nil {
			s.log.Log("kept", "workflow", wf.Slug, "reason", "the file is invalid, so the last good version keeps running")
		}
		e.invalid = msgs
		s.put(name, &e)
		return
	}
	e.invalid = nil
	if e.wf != nil && sum == e.sum {
		s.put(name, &e) // the same content, valid again
		return
	}
	event := "loaded"
	if e.wf != nil {
		event = "reloaded"
	}
	if e.stop != nil {
		e.stop()
	}
	s.clearHealth(wf.Slug)
	e.wf, e.sum = wf, sum
	e.stop = s.startTrigger(wf, catchUp)
	s.put(name, &e)
	s.log.Log(event, "workflow", wf.Slug, "trigger", wf.Trigger.Kind, "overlap", wf.Overlap, "enabled", wf.Enabled())
}

// put stores an entry and remaps the webhook paths.
func (s *Service) put(name string, e *entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[name] = e
	s.rebuildHooks()
}

// WebhookConflict returns serve's error message when another running workflow
// already listens on wf's webhook path, or "" if there is no conflict.
func (s *Service) WebhookConflict(file string, wf *workflow.Workflow) string {
	if wf == nil {
		return ""
	}
	return s.pathTaken(file, wf)
}

// pathTaken returns an error message when another running workflow
// already listens on wf's webhook path.
func (s *Service) pathTaken(name string, wf *workflow.Workflow) string {
	if wf.Trigger.Kind != workflow.Webhook {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for other, e := range s.entries {
		if other != name && e.wf != nil && e.wf.Trigger.Kind == workflow.Webhook && e.wf.Trigger.Path == wf.Trigger.Path {
			return fmt.Sprintf("%s: on.webhook.path: %s is already used by %s", name, wf.Trigger.Path, other)
		}
	}
	return ""
}

// rebuildHooks maps each webhook path to its running workflow. s.mu is held.
func (s *Service) rebuildHooks() {
	s.hooks = map[string]*workflow.Workflow{}
	for _, e := range s.entries {
		if e.wf != nil && e.wf.Trigger.Kind == workflow.Webhook {
			s.hooks[e.wf.Trigger.Path] = e.wf
		}
	}
}

// startTrigger starts a schedule's or a poll's loop and returns what stops
// it; a webhook, on.run or paused workflow needs no loop.
func (s *Service) startTrigger(wf *workflow.Workflow, startup bool) func() {
	if !wf.Enabled() {
		return nil
	}
	var loop func(context.Context)
	switch wf.Trigger.Kind {
	case workflow.Schedule:
		loop = func(ctx context.Context) { s.schedule(ctx, wf, startup) }
	case workflow.Poll:
		loop = func(ctx context.Context) { s.poll(ctx, wf) }
	default:
		return nil
	}
	ctx, cancel := context.WithCancel(s.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

// fire hands one firing to the runner and logs a failure to.
func (s *Service) fire(wf *workflow.Workflow, kind string, payload any) {
	if _, err := s.runner.Fire(wf, kind, payload); err != nil && !errors.Is(err, ErrStopping) {
		s.log.Log("fire-failed", "workflow", wf.Slug, "trigger", kind, "error", err)
	}
}
