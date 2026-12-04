package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// TriggerMCP is the trigger word recorded on runs started through MCP.
const TriggerMCP = "mcp"

// ServedBackend adapts a live `onq serve` to the MCP server. Writes reload
// the Service before returning, and runs fire through serve's Runner with
// trigger "mcp". Construct with NewServedBackend.
type ServedBackend struct {
	db      *store.DB
	service *triggers.Service
	files   *wfiles.Store
}

// NewServedBackend constructs a ServedBackend with its workflow file store
// initialized upfront so concurrent tool calls share one store and mutex.
// linkCtx optionally enriches the validation link context (e.g. with
// configured agents from config.yaml).
func NewServedBackend(db *store.DB, svc *triggers.Service, mcpServers map[string]config.MCPServer, linkCtx func(context.Context, secrets.Store) (context.Context, error)) *ServedBackend {
	return &ServedBackend{
		db:      db,
		service: svc,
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

// Files returns the workflow file store backed by serve's folder and secrets.
func (s *ServedBackend) Files() *wfiles.Store { return s.files }

// ListWorkflows lists the workflows serve currently has loaded.
func (s *ServedBackend) ListWorkflows(_ context.Context) ([]WorkflowSummary, error) {
	loaded := s.service.Loaded()
	out := make([]WorkflowSummary, 0, len(loaded))
	for _, l := range loaded {
		wf := l.Workflow
		if wf == nil {
			src, _ := os.ReadFile(filepath.Join(s.service.Dir(), l.File))
			wf, _ = workflow.Parse(l.File, src, s.service.Secrets())
		}
		out = append(out, WorkflowSummary{
			Slug:    wf.Slug,
			File:    l.File,
			Name:    wf.Name,
			Trigger: wf.Trigger.Kind,
			Detail:  wf.Trigger.Detail(),
			Steps:   len(wf.Steps),
			Valid:   len(l.Invalid) == 0 && l.Workflow != nil,
		})
	}
	return out, nil
}

// AfterChange synchronously rescans serve's workflows folder so a subsequent
// run_workflow uses the new file right away.
func (s *ServedBackend) AfterChange() {
	s.service.Scan()
}

// RunWorkflow fires slug through serve's runner with trigger "mcp".
func (s *ServedBackend) RunWorkflow(_ context.Context, slug string, payload any, rerunOf int64) (RunResult, error) {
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
		f, err := s.service.Runner().FireMeta(l.Workflow, store.Meta{Trigger: TriggerMCP, RerunOf: rerunOf}, payload)
		if err != nil {
			return RunResult{}, err
		}
		res := RunResult{RunID: f.ID, Workflow: slug, Status: f.Status}
		if rerunOf != 0 {
			res.RerunOf = &rerunOf
		}
		return res, nil
	}
	return RunResult{}, fmt.Errorf("no workflow %q: %w", slug, wfiles.ErrNotFound)
}

func (s *ServedBackend) ListRuns(f store.Filter) ([]store.Run, error) { return s.db.List(f) }
func (s *ServedBackend) GetRun(id int64) (*store.Run, error)          { return s.db.Get(id) }
func (s *ServedBackend) Redactor() (*secrets.Redactor, error) {
	return secrets.NewRedactor(s.service.Secrets()), nil
}

// FolderOptions configures a FolderBackend.
type FolderOptions struct {
	DataDir     string
	LoadSecrets func() (secrets.Store, error)
	Clock       engine.Clock    // nil: the real clock
	RunContext  context.Context // cancelled only on process shutdown (SIGINT/SIGTERM); nil: context.Background()
	// StepContext optionally attaches everything step linkers and runners
	// need from config.yaml (MCP servers, agents) to ctx, returning a close
	// function for any resources created. When nil, FolderBackend attaches
	// MCP servers from config.yaml.
	StepContext func(ctx context.Context, sec secrets.Store) (context.Context, func(), error)
}

// FolderBackend operates directly on a data folder, for `onq mcp serve` over
// stdio. Runs execute on RunContext (detached from per-request cancellation
// and stdin EOF) and are tracked so Wait lets in-flight runs finish before
// the process exits. Construct with NewFolderBackend.
type FolderBackend struct {
	dataDir     string
	loadSecrets func() (secrets.Store, error)
	clock       engine.Clock
	runCtx      context.Context
	stepContext func(context.Context, secrets.Store) (context.Context, func(), error)
	files       *wfiles.Store
	wg          sync.WaitGroup
}

// NewFolderBackend constructs a FolderBackend with its workflow file store
// initialized upfront so concurrent tool calls share one store and mutex.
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
			// Offline link checks start no processes, so the cleanup function is a no-op.
			sctx, _, err := opts.StepContext(ctx, sec)
			return sctx, err
		}
	} else {
		wopts.MCPServers = b.mcpServers
	}
	b.files = wfiles.New(wopts)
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

// Files returns the workflow file store for DataDir/workflows.
func (f *FolderBackend) Files() *wfiles.Store { return f.files }

// Wait blocks until every run started through RunWorkflow has finished.
func (f *FolderBackend) Wait() { f.wg.Wait() }

// ListWorkflows reads and validates every .yaml file in DataDir/workflows,
// matching what `onq list` loads.
func (f *FolderBackend) ListWorkflows(ctx context.Context) ([]WorkflowSummary, error) {
	slugs, err := f.files.List()
	if errors.Is(err, os.ErrNotExist) {
		return []WorkflowSummary{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]WorkflowSummary, 0, len(slugs))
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
		out = append(out, WorkflowSummary{
			Slug:    wf.Slug,
			File:    wf.File,
			Name:    wf.Name,
			Trigger: wf.Trigger.Kind,
			Detail:  wf.Trigger.Detail(),
			Steps:   len(wf.Steps),
			Valid:   v.OK,
		})
	}
	return out, nil
}

func (f *FolderBackend) AfterChange() {}

// RunWorkflow validates, links and executes slug synchronously, recording the
// run into the data folder's SQLite history with trigger "mcp". The run uses
// RunContext rather than the tool request's context so a cancelled tool call
// or closed stdin does not abort a run in flight.
func (f *FolderBackend) RunWorkflow(_ context.Context, slug string, payload any, rerunOf int64) (RunResult, error) {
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
		servers, err := f.mcpServers()
		if err != nil {
			return RunResult{}, err
		}
		m := mcp.NewManager(servers, sec)
		defer m.Close()
		rctx = mcp.WithManager(f.runCtx, m)
	}
	wf, errs := workflow.Parse(file.File, []byte(file.Text), sec)
	errs = workflow.Merge(errs, workflow.Link(rctx, wf, false))
	if len(errs) > 0 {
		return RunResult{}, &wfiles.InvalidError{Errors: errs}
	}
	db, err := store.Open(f.dataDir)
	if err != nil {
		return RunResult{}, fmt.Errorf("history: %v", err)
	}
	defer db.Close()
	red := secrets.NewRedactor(sec)
	rec := db.Recorder(red, store.Meta{Trigger: TriggerMCP, RerunOf: rerunOf})
	res := engine.Run(rctx, wf, payload, engine.Options{Secrets: sec, Recorder: rec, Clock: f.clock})
	if err := rec.Err(); err != nil {
		return RunResult{}, err
	}
	out := RunResult{
		RunID:    res.ID,
		Workflow: res.Workflow,
		Status:   res.Status,
		Error:    red.String(res.Error),
	}
	if rerunOf != 0 {
		out.RerunOf = &rerunOf
	}
	return out, nil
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
