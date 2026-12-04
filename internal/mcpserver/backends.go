package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
// trigger "mcp".
type ServedBackend struct {
	DB         *store.DB
	Service    *triggers.Service
	MCPServers map[string]config.MCPServer

	files *wfiles.Store
}

// Files returns the workflow file store backed by serve's folder and secrets.
func (s *ServedBackend) Files() *wfiles.Store {
	if s.files == nil {
		s.files = wfiles.New(wfiles.Options{
			Dir: s.Service.Dir(),
			Secrets: func() (secrets.Store, error) {
				return s.Service.Secrets(), nil
			},
			MCPServers: func() (map[string]config.MCPServer, error) {
				return s.MCPServers, nil
			},
		})
	}
	return s.files
}

// ListWorkflows lists the workflows serve currently has loaded.
func (s *ServedBackend) ListWorkflows(_ context.Context) ([]WorkflowSummary, error) {
	loaded := s.Service.Loaded()
	out := make([]WorkflowSummary, 0, len(loaded))
	for _, l := range loaded {
		wf := l.Workflow
		if wf == nil {
			src, _ := os.ReadFile(filepath.Join(s.Service.Dir(), l.File))
			wf, _ = workflow.Parse(l.File, src, s.Service.Secrets())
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
	s.Service.Scan()
}

// RunWorkflow fires slug through serve's runner with trigger "mcp".
func (s *ServedBackend) RunWorkflow(_ context.Context, slug string, payload any, rerunOf int64) (RunResult, error) {
	if err := wfiles.ValidSlug(slug); err != nil {
		return RunResult{}, err
	}
	for _, l := range s.Service.Loaded() {
		if workflow.Slug(l.File) != slug {
			continue
		}
		if l.Workflow == nil {
			return RunResult{}, errors.New(strings.Join(l.Invalid, "\n"))
		}
		f, err := s.Service.Runner().FireMeta(l.Workflow, store.Meta{Trigger: TriggerMCP, RerunOf: rerunOf}, payload)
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

func (s *ServedBackend) ListRuns(f store.Filter) ([]store.Run, error) { return s.DB.List(f) }
func (s *ServedBackend) GetRun(id int64) (*store.Run, error)          { return s.DB.Get(id) }
func (s *ServedBackend) Redactor() (*secrets.Redactor, error) {
	return secrets.NewRedactor(s.Service.Secrets()), nil
}

// FolderBackend operates directly on a data folder, for `onq mcp serve` over
// stdio. Runs behave like `onq run` and `onq rerun` and may run beside a live
// `onq serve` on the same data folder.
type FolderBackend struct {
	DataDir     string
	LoadSecrets func() (secrets.Store, error)
	Clock       engine.Clock // nil: the real clock

	files *wfiles.Store
}

func (f *FolderBackend) secrets() (secrets.Store, error) {
	if f.LoadSecrets == nil {
		return secrets.FromEnv(nil), nil
	}
	return f.LoadSecrets()
}

func (f *FolderBackend) mcpServers() (map[string]config.MCPServer, error) {
	cfg, err := config.Load(f.DataDir)
	if err != nil {
		return nil, err
	}
	return cfg.MCPServers, nil
}

// Files returns the workflow file store for DataDir/workflows.
func (f *FolderBackend) Files() *wfiles.Store {
	if f.files == nil {
		f.files = wfiles.New(wfiles.Options{
			Dir:        filepath.Join(f.DataDir, "workflows"),
			Secrets:    f.secrets,
			MCPServers: f.mcpServers,
		})
	}
	return f.files
}

// ListWorkflows reads and validates every .yaml file in DataDir/workflows.
func (f *FolderBackend) ListWorkflows(ctx context.Context) ([]WorkflowSummary, error) {
	slugs, err := f.Files().List()
	if errors.Is(err, os.ErrNotExist) {
		return []WorkflowSummary{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]WorkflowSummary, 0, len(slugs))
	for _, slug := range slugs {
		file, err := f.Files().Read(slug)
		if err != nil {
			continue
		}
		v, err := f.Files().Validate(ctx, slug, file.Text)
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
// run into the data folder's SQLite history with trigger "mcp".
func (f *FolderBackend) RunWorkflow(ctx context.Context, slug string, payload any, rerunOf int64) (RunResult, error) {
	file, err := f.Files().Read(slug)
	if err != nil {
		return RunResult{}, err
	}
	sec, err := f.secrets()
	if err != nil {
		return RunResult{}, err
	}
	servers, err := f.mcpServers()
	if err != nil {
		return RunResult{}, err
	}
	m := mcp.NewManager(servers, sec)
	defer m.Close()
	rctx := mcp.WithManager(ctx, m)
	wf, errs := workflow.Parse(file.File, []byte(file.Text), sec)
	errs = workflow.Merge(errs, workflow.Link(rctx, wf, false))
	if len(errs) > 0 {
		return RunResult{}, &wfiles.InvalidError{Errors: errs}
	}
	db, err := store.Open(f.DataDir)
	if err != nil {
		return RunResult{}, fmt.Errorf("history: %v", err)
	}
	defer db.Close()
	red := secrets.NewRedactor(sec)
	rec := db.Recorder(red, store.Meta{Trigger: TriggerMCP, RerunOf: rerunOf})
	res := engine.Run(rctx, wf, payload, engine.Options{Secrets: sec, Recorder: rec, Clock: f.Clock})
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
	db, err := store.Open(f.DataDir)
	if err != nil {
		return nil, fmt.Errorf("history: %v", err)
	}
	defer db.Close()
	return db.List(filter)
}

func (f *FolderBackend) GetRun(id int64) (*store.Run, error) {
	db, err := store.Open(f.DataDir)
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
