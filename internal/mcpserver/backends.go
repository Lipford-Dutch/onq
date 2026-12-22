package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// TriggerMCP is the trigger word recorded on runs started through MCP.
const TriggerMCP = "mcp"

// HealthInfo summarizes instance health for get_health and onq://capabilities.
type HealthInfo struct {
	OK         bool   `json:"ok"`
	Version    string `json:"version"`
	Workflows  int    `json:"workflows"`
	Paused     int    `json:"paused"`
	Invalid    int    `json:"invalid"`
	PollErrors int    `json:"poll_errors"`
	Running    int    `json:"running"`
}

// ServedBackend adapts a live `onq serve` to the MCP server. Writes reload
// the Service before returning, and runs fire through serve's Runner with
// trigger "mcp". Construct with NewServedBackend.
type ServedBackend struct {
	db         *store.DB
	service    *triggers.Service
	files      *wfiles.Store
	mcpServers map[string]config.MCPServer
	mcpMgr     *mcp.Manager
	agents     map[string]config.Agent
	docsURL    string
}

// NewServedBackend constructs a ServedBackend with its workflow file store
// initialized upfront so concurrent tool calls share one store and mutex.
func NewServedBackend(db *store.DB, svc *triggers.Service, mcpServers map[string]config.MCPServer, linkCtx func(context.Context, secrets.Store) (context.Context, error)) *ServedBackend {
	return &ServedBackend{
		db:         db,
		service:    svc,
		mcpServers: mcpServers,
		files: wfiles.New(wfiles.Options{
			Dir: svc.Dir(),
			Secrets: func() (secrets.Store, error) {
				return svc.Secrets(), nil
			},
			MCPServers: func() (map[string]config.MCPServer, error) {
				return mcpServers, nil
			},
			LinkContext: linkCtx,
		}),
	}
}

// SetMCP wires serve's shared MCP manager for list_mcp_tools.
func (s *ServedBackend) SetMCP(m *mcp.Manager) { s.mcpMgr = m }

// SetAgents wires serve's configured agents for list_agents.
func (s *ServedBackend) SetAgents(a map[string]config.Agent) { s.agents = a }

// SetDocsURL sets where onq://format links the full docs (config.yaml docs_url).
func (s *ServedBackend) SetDocsURL(u string) { s.docsURL = u }

// DocsURL is where the full docs are.
func (s *ServedBackend) DocsURL() string {
	if s.docsURL == "" {
		return config.DefaultDocsURL
	}
	return s.docsURL
}

// Files returns the workflow file store backed by serve's folder and secrets.
func (s *ServedBackend) Files() *wfiles.Store { return s.files }

// ListWorkflows lists the workflows serve currently has loaded.
func (s *ServedBackend) ListWorkflows(_ context.Context) ([]WorkflowSummary, error) {
	loaded := s.service.Loaded()
	res := make([]WorkflowSummary, 0, len(loaded))
	for _, l := range loaded {
		wf := l.Workflow
		if wf == nil {
			src, _ := os.ReadFile(filepath.Join(s.service.Dir(), l.File))
			wf, _ = workflow.Parse(l.File, src, s.service.Secrets())
		}
		enabled := true
		name, trig, detail, nsteps := "", "", "", 0
		slug := workflow.Slug(l.File)
		if wf != nil {
			slug = wf.Slug
			enabled = wf.Enabled()
			name = wf.Name
			trig = wf.Trigger.Kind
			detail = wf.Trigger.Detail()
			nsteps = len(wf.Steps)
		}
		res = append(res, WorkflowSummary{
			Slug:    slug,
			File:    l.File,
			Name:    name,
			Enabled: enabled,
			Trigger: trig,
			Detail:  detail,
			Steps:   nsteps,
			Valid:   len(l.Invalid) == 0 && l.Workflow != nil,
		})
	}
	return res, nil
}

// AfterChange synchronously rescans serve's workflows folder so a subsequent
// run_workflow uses the new file right away.
func (s *ServedBackend) AfterChange() {
	s.service.Scan()
}

// RunWorkflow fires slug through serve's runner with trigger "mcp".
func (s *ServedBackend) RunWorkflow(ctx context.Context, slug string, payload any, rerun *Rerun) (RunResult, error) {
	if err := wfiles.SafeSlug(slug); err != nil {
		return RunResult{}, err
	}
	for _, l := range s.service.Loaded() {
		if workflow.Slug(l.File) != slug {
			continue
		}
		if l.Workflow == nil {
			return RunResult{}, errors.New(strings.Join(l.Invalid, "\n"))
		}
		meta, err := rerun.meta(secrets.WithStore(ctx, s.service.Secrets()), l.Workflow, payload)
		if err != nil {
			return RunResult{}, err
		}
		f, err := s.service.Runner().FireMeta(l.Workflow, meta, payload)
		if err != nil {
			return RunResult{}, err
		}
		return rerun.result(RunResult{RunID: f.ID, Workflow: slug, Status: f.Status}), nil
	}
	return RunResult{}, fmt.Errorf("no workflow %q: %w", slug, wfiles.ErrNotFound)
}

// Rerun is a rerun of Old: by default from the step that failed or was
// cancelled; From names another step, All runs every step.
type Rerun struct {
	Old  *store.Run
	From string
	All  bool
}

// meta is what a run started through MCP records, planned as REST plans a
// rerun (api.PlanRerun) when r is not nil.
func (r *Rerun) meta(ctx context.Context, wf *workflow.Workflow, payload any) (store.Meta, error) {
	var m store.Meta
	if r != nil {
		var err error
		if m, err = api.PlanRerun(ctx, r.Old, wf, r.From, r.All, payload); err != nil {
			return store.Meta{}, err
		}
	}
	m.Trigger = TriggerMCP
	if p, ok := tokens.PrincipalFrom(ctx); ok {
		m.FiredBy = p.FiredBy()
	}
	return m, nil
}

// result adds rerun_of to res for a rerun.
func (r *Rerun) result(res RunResult) RunResult {
	if r != nil {
		id := r.Old.ID
		res.RerunOf = &id
	}
	return res
}

// DryRun previews slug as serve has it loaded, as REST's dry run does.
func (s *ServedBackend) DryRun(ctx context.Context, slug string, payload any) (*engine.DryRunResult, error) {
	if err := wfiles.SafeSlug(slug); err != nil {
		return nil, err
	}
	for _, l := range s.service.Loaded() {
		if workflow.Slug(l.File) != slug {
			continue
		}
		if l.Workflow == nil {
			return nil, &wfiles.InvalidError{Errors: invalidErrors(l.File, l.Invalid)}
		}
		sec := s.service.Secrets()
		return engine.DryRun(ctx, l.Workflow, payload, engine.DryRunOptions{Secrets: sec, Redactor: secrets.NewRedactor(sec)}), nil
	}
	return nil, fmt.Errorf("no workflow %q: %w", slug, wfiles.ErrNotFound)
}

// invalidErrors turns serve's messages for an invalid file into errors.
func invalidErrors(file string, msgs []string) []workflow.Error {
	errs := make([]workflow.Error, 0, len(msgs))
	for _, m := range msgs {
		errs = append(errs, workflow.Error{File: file, Message: strings.TrimPrefix(m, file+": ")})
	}
	return errs
}

func (s *ServedBackend) ListRuns(f store.Filter) ([]store.Run, error) { return s.db.List(f) }
func (s *ServedBackend) GetRun(id int64) (*store.Run, error)          { return s.db.Get(id) }
func (s *ServedBackend) Redactor() (*secrets.Redactor, error) {
	return secrets.NewRedactor(s.service.Secrets()), nil
}

func (s *ServedBackend) CancelRun(id int64, by string) (bool, error) {
	if _, err := s.db.Get(id); err != nil {
		return false, err
	}
	return s.service.Runner().Cancel(id, by), nil
}

func (s *ServedBackend) WaitRun(ctx context.Context, runID int64, timeoutMS int) (*store.Run, bool) {
	return waitForRunDB(ctx, s.db, runID, timeoutMS)
}

func (s *ServedBackend) IdempotencyDB() (*store.DB, func(), error) {
	return s.db, func() {}, nil
}

func (s *ServedBackend) SecretNames() ([]string, error) {
	names := s.service.Secrets().Names()
	sort.Strings(names)
	return names, nil
}

func (s *ServedBackend) MCPServers() (map[string]config.MCPServer, error) {
	return s.mcpServers, nil
}

func (s *ServedBackend) ListMCPTools(ctx context.Context, server string) ([]mcp.Tool, error) {
	if _, ok := s.mcpServers[server]; !ok {
		return nil, fmt.Errorf("MCP server %q is not in %s", server, config.FileName)
	}
	if s.mcpMgr != nil {
		return s.mcpMgr.Tools(ctx, server)
	}
	m := mcp.NewManager(s.mcpServers, s.service.Secrets())
	defer m.Close()
	return m.Tools(ctx, server)
}

func (s *ServedBackend) Agents() (map[string]config.Agent, error) {
	return s.agents, nil
}

func (s *ServedBackend) Health(version string) HealthInfo {
	h := s.service.Health()
	return HealthInfo{
		OK:         true,
		Version:    version,
		Workflows:  h.Workflows,
		Paused:     h.Paused,
		Invalid:    h.Invalid,
		PollErrors: h.PollErrors,
		Running:    s.service.Runner().Running(),
	}
}

// FolderOptions configures a FolderBackend.
type FolderOptions struct {
	DataDir     string
	LoadSecrets func() (secrets.Store, error)
	Clock       engine.Clock    // nil: the real clock
	RunContext  context.Context // cancelled only on process shutdown (SIGINT/SIGTERM); nil: context.Background()
	StepContext func(ctx context.Context, sec secrets.Store) (context.Context, func(), error)
}

// FolderBackend operates directly on a data folder, for `onq mcp serve` over stdio.
type FolderBackend struct {
	dataDir     string
	loadSecrets func() (secrets.Store, error)
	clock       engine.Clock
	runCtx      context.Context
	stepContext func(context.Context, secrets.Store) (context.Context, func(), error)
	files       *wfiles.Store
	wg          sync.WaitGroup
}

// NewFolderBackend constructs a FolderBackend with its workflow file store initialized upfront.
func NewFolderBackend(opts FolderOptions) *FolderBackend {
	runCtx := opts.RunContext
	if runCtx == nil {
		runCtx = context.Background()
	}
	b := &FolderBackend{
		dataDir:     opts.DataDir,
		loadSecrets: opts.LoadSecrets,
		clock:       opts.Clock,
		runCtx:      runCtx,
		stepContext: opts.StepContext,
	}
	wopts := wfiles.Options{
		Dir:     filepath.Join(opts.DataDir, "workflows"),
		Secrets: b.secrets,
	}
	if opts.StepContext != nil {
		wopts.LinkContext = func(ctx context.Context, sec secrets.Store) (context.Context, error) {
			sctx, _, err := opts.StepContext(ctx, sec)
			return sctx, err
		}
	} else {
		wopts.MCPServers = b.mcpServers
	}
	b.files = wfiles.New(wopts)
	// No serve runs to say which paths are taken: the folder does.
	b.files.SetWebhookConflict(b.files.FolderWebhookConflict)
	return b
}

func (f *FolderBackend) secrets() (secrets.Store, error) {
	if f.loadSecrets == nil {
		return secrets.FromEnv(nil), nil
	}
	return f.loadSecrets()
}

func (f *FolderBackend) mcpServers() (map[string]config.MCPServer, error) {
	cfg, err := config.Load(f.dataDir)
	if err != nil {
		return nil, err
	}
	return cfg.MCPServers, nil
}

func (f *FolderBackend) Files() *wfiles.Store { return f.files }

// DocsURL is config.yaml's docs_url, or the default.
func (f *FolderBackend) DocsURL() string {
	cfg, err := config.Load(f.dataDir)
	if err != nil {
		return config.DefaultDocsURL
	}
	return cfg.Docs()
}

func (f *FolderBackend) Wait() { f.wg.Wait() }

func (f *FolderBackend) ListWorkflows(ctx context.Context) ([]WorkflowSummary, error) {
	slugs, err := f.files.List()
	if errors.Is(err, os.ErrNotExist) {
		return []WorkflowSummary{}, nil
	}
	if err != nil {
		return nil, err
	}
	res := make([]WorkflowSummary, 0, len(slugs))
	for _, slug := range slugs {
		raw, err := os.ReadFile(filepath.Join(f.files.Dir(), slug+".yaml"))
		if err != nil {
			continue
		}
		v, err := f.files.Validate(ctx, slug, string(raw))
		if err != nil {
			return nil, err
		}
		wf := v.Workflow
		res = append(res, WorkflowSummary{
			Slug:    wf.Slug,
			File:    wf.File,
			Name:    wf.Name,
			Enabled: wf.Enabled(),
			Trigger: wf.Trigger.Kind,
			Detail:  wf.Trigger.Detail(),
			Steps:   len(wf.Steps),
			Valid:   v.OK,
		})
	}
	return res, nil
}

func (f *FolderBackend) AfterChange() {}

func (f *FolderBackend) RunWorkflow(ctx context.Context, slug string, payload any, rerun *Rerun) (RunResult, error) {
	f.wg.Add(1)
	defer f.wg.Done()

	file, err := f.files.Read(slug)
	if err != nil {
		return RunResult{}, err
	}
	sec, err := f.secrets()
	if err != nil {
		return RunResult{}, err
	}
	var rctx context.Context
	if f.stepContext != nil {
		var closeStep func()
		rctx, closeStep, err = f.stepContext(f.runCtx, sec)
		if err != nil {
			return RunResult{}, err
		}
		if closeStep != nil {
			defer closeStep()
		}
	} else {
		cfg, err := config.Load(f.dataDir)
		if err != nil {
			return RunResult{}, err
		}
		m := mcp.NewManager(cfg.MCPServers, sec)
		defer m.Close()
		rctx, err = notify.With(f.runCtx, cfg, sec)
		if err != nil {
			return RunResult{}, err
		}
		rctx = mcp.WithManager(rctx, m)
	}
	wf, errs := workflow.Parse(file.File, []byte(file.Text), sec)
	errs = workflow.Merge(errs, workflow.Link(rctx, wf, false))
	if len(errs) > 0 {
		return RunResult{}, &wfiles.InvalidError{Errors: errs}
	}
	meta, err := rerun.meta(secrets.WithStore(ctx, sec), wf, payload)
	if err != nil {
		return RunResult{}, err
	}
	db, err := store.Open(f.dataDir)
	if err != nil {
		return RunResult{}, fmt.Errorf("history: %v", err)
	}
	defer db.Close()
	red := secrets.NewRedactor(sec)
	rec := db.Recorder(red, meta)
	defer notify.Wait(rctx)
	res := engine.Run(rctx, wf, payload, engine.Options{FromStep: meta.FromStep, Prior: meta.Prior, Rerun: meta.RerunOf != 0, Secrets: sec, Recorder: rec, Clock: f.clock})
	if err := rec.Err(); err != nil {
		return RunResult{}, err
	}
	return rerun.result(RunResult{
		RunID:    res.ID,
		Workflow: res.Workflow,
		Status:   res.Status,
		Error:    red.String(res.Error),
	}), nil
}

// DryRun previews slug as the file in the folder reads, without running it.
func (f *FolderBackend) DryRun(ctx context.Context, slug string, payload any) (*engine.DryRunResult, error) {
	file, err := f.files.Read(slug)
	if err != nil {
		return nil, err
	}
	v, err := f.files.Validate(ctx, slug, file.Text)
	if err != nil {
		return nil, err
	}
	if !v.OK {
		return nil, &wfiles.InvalidError{Errors: v.Errors}
	}
	sec, err := f.secrets()
	if err != nil {
		return nil, err
	}
	return engine.DryRun(ctx, v.Workflow, payload, engine.DryRunOptions{Secrets: sec, Redactor: secrets.NewRedactor(sec)}), nil
}

func (f *FolderBackend) ListRuns(filter store.Filter) ([]store.Run, error) {
	db, err := store.Open(f.dataDir)
	if err != nil {
		return nil, fmt.Errorf("history: %v", err)
	}
	defer db.Close()
	return db.List(filter)
}

func (f *FolderBackend) GetRun(id int64) (*store.Run, error) {
	db, err := store.Open(f.dataDir)
	if err != nil {
		return nil, fmt.Errorf("history: %v", err)
	}
	defer db.Close()
	return db.Get(id)
}

func (f *FolderBackend) Redactor() (*secrets.Redactor, error) {
	sec, err := f.secrets()
	if err != nil {
		return nil, err
	}
	return secrets.NewRedactor(sec), nil
}

func (f *FolderBackend) CancelRun(id int64, _ string) (bool, error) {
	db, err := store.Open(f.dataDir)
	if err != nil {
		return false, fmt.Errorf("history: %v", err)
	}
	defer db.Close()
	if _, err := db.Get(id); err != nil {
		return false, err
	}
	// FolderBackend executes synchronously without a background runner.
	return false, nil
}

func (f *FolderBackend) WaitRun(ctx context.Context, runID int64, timeoutMS int) (*store.Run, bool) {
	db, err := store.Open(f.dataDir)
	if err != nil {
		return nil, false
	}
	defer db.Close()
	return waitForRunDB(ctx, db, runID, timeoutMS)
}

func (f *FolderBackend) IdempotencyDB() (*store.DB, func(), error) {
	db, err := store.Open(f.dataDir)
	if err != nil {
		return nil, nil, err
	}
	return db, func() { db.Close() }, nil
}

func (f *FolderBackend) SecretNames() ([]string, error) {
	sec, err := f.secrets()
	if err != nil {
		return nil, err
	}
	names := sec.Names()
	sort.Strings(names)
	return names, nil
}

func (f *FolderBackend) MCPServers() (map[string]config.MCPServer, error) {
	return f.mcpServers()
}

func (f *FolderBackend) ListMCPTools(ctx context.Context, server string) ([]mcp.Tool, error) {
	servers, err := f.mcpServers()
	if err != nil {
		return nil, err
	}
	if _, ok := servers[server]; !ok {
		return nil, fmt.Errorf("MCP server %q is not in %s", server, config.FileName)
	}
	sec, err := f.secrets()
	if err != nil {
		return nil, err
	}
	m := mcp.NewManager(servers, sec)
	defer m.Close()
	return m.Tools(ctx, server)
}

func (f *FolderBackend) Agents() (map[string]config.Agent, error) {
	cfg, err := config.Load(f.dataDir)
	if err != nil {
		return nil, err
	}
	return cfg.Agents, nil
}

func (f *FolderBackend) Health(version string) HealthInfo {
	wfs, _ := f.ListWorkflows(context.Background())
	h := HealthInfo{OK: true, Version: version}
	for _, w := range wfs {
		if w.Valid {
			h.Workflows++
			if !w.Enabled {
				h.Paused++
			}
		} else {
			h.Invalid++
		}
	}
	return h
}

func waitForRunDB(ctx context.Context, db *store.DB, runID int64, timeoutMS int) (*store.Run, bool) {
	timeout := 30 * time.Second
	if timeoutMS > 0 {
		timeout = min(time.Duration(timeoutMS)*time.Millisecond, 5*time.Minute)
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ch, unsub := db.SubscribeEvents()
	defer unsub()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		run, err := db.Get(runID)
		if err == nil && run.Status != out.Running && run.Status != out.Queued {
			return run, true
		}
		select {
		case <-ctx.Done():
			return run, false
		case <-deadline.C:
			return run, false
		case <-ch:
		case <-ticker.C:
		}
	}
}
