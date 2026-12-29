package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// Folder gives the UI a data folder: its workflow files, its history and
// a way to start runs, the way the CLI's run and rerun do. It satisfies
// History, Workflows, Editor and Runner.
type Folder struct {
	*store.DB
	Data    string        // the data folder
	Secrets secrets.Store // what workflows may use; also what is redacted
	Clock   engine.Clock  // nil: the real clock

	mu    sync.Mutex
	store *wfiles.Store
	wg    sync.WaitGroup
}

// Dir is the folder that holds the workflow files.
func (f *Folder) Dir() string { return filepath.Join(f.Data, "workflows") }

// SecretNames returns the names of secrets this folder knows (never values).
func (f *Folder) SecretNames() []string {
	if f.Secrets == nil {
		return nil
	}
	return f.Secrets.Names()
}

// Workflows loads and validates every workflow file, sorted by slug. A
// missing folder holds no workflows.
func (f *Folder) Workflows() ([]File, error) {
	entries, err := os.ReadDir(f.Dir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(f.Data)
	if err != nil {
		return nil, err
	}
	m := mcp.NewManager(cfg.MCPServers, f.Secrets)
	defer m.Close()
	ctx := mcp.WithManager(cfg.WithNetwork(context.Background()), m)
	var files []File
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		path := filepath.Join(f.Dir(), e.Name())
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		wf, errs := workflow.Parse(e.Name(), src, f.Secrets)
		errs = workflow.Merge(errs, workflow.Link(ctx, wf, false))
		files = append(files, File{Path: path, Source: src, Workflow: wf, Errors: errorStrings(errs), Active: len(errs) == 0})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Workflow.Slug < files[j].Workflow.Slug })
	return files, nil
}

// Start loads the workflow file as it is now and starts a run of it in the
// background, returning the run's id once it is stored.
func (f *Folder) Start(slug string, payload any, meta store.Meta) (int64, error) {
	if slug == "" || strings.ContainsAny(slug, `/\`) || strings.HasPrefix(slug, ".") {
		return 0, ErrNoWorkflow
	}
	path := filepath.Join(f.Dir(), slug+".yaml")
	src, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, ErrNoWorkflow
	}
	if err != nil {
		return 0, err
	}
	cfg, err := config.Load(f.Data)
	if err != nil {
		return 0, err
	}
	m := mcp.NewManager(cfg.MCPServers, f.Secrets)
	ctx, err := notify.With(context.Background(), cfg, f.Secrets)
	if err != nil {
		m.Close()
		return 0, err
	}
	ctx = mcp.WithManager(ctx, m)
	ctx = steps.WithUploadDir(ctx, filepath.Join(f.Data, "uploads"))
	wf, errs := workflow.Parse(filepath.Base(path), src, f.Secrets)
	errs = workflow.Merge(errs, workflow.Link(ctx, wf, false))
	if len(errs) > 0 {
		m.Close()
		return 0, &InvalidError{Errors: errorStrings(errs)}
	}
	if err := engine.ValidateResume(wf, meta.FromStep, meta.Prior); err != nil {
		m.Close()
		return 0, &InvalidError{Errors: []string{engine.ForRun(err.Error(), meta.RerunOf)}}
	}
	rec := f.DB.Recorder(secrets.NewRedactor(f.Secrets), meta)
	started := &startSignal{Recorder: rec, id: make(chan int64, 1)}
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		defer notify.Wait(ctx)
		defer m.Close()
		engine.Run(ctx, wf, payload, engine.Options{FromStep: meta.FromStep, Prior: meta.Prior, Rerun: meta.RerunOf != 0, Secrets: f.Secrets, Recorder: started, Clock: f.Clock})
	}()
	id := <-started.id
	if err := rec.Err(); err != nil || id == 0 {
		return 0, errors.Join(errors.New("the run could not be stored"), err)
	}
	return id, nil
}

// errorStrings prints validation errors as onq validate does.
func errorStrings(errs []workflow.Error) []string {
	var out []string
	for _, e := range errs {
		out = append(out, e.String())
	}
	return out
}

// Wait waits for every run Start began.
func (f *Folder) Wait() { f.wg.Wait() }

func (f *Folder) files() *wfiles.Store {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.store == nil {
		f.store = wfiles.New(wfiles.Options{
			Dir: f.Dir(),
			Secrets: func() (secrets.Store, error) {
				if f.Secrets == nil {
					return secrets.FromEnv(nil), nil
				}
				return f.Secrets, nil
			},
			MCPServers: func() (map[string]config.MCPServer, error) {
				cfg, err := config.Load(f.Data)
				if err != nil {
					return nil, err
				}
				return cfg.MCPServers, nil
			},
			LinkContext: func(ctx context.Context, _ secrets.Store) (context.Context, func(), error) {
				cfg, err := config.Load(f.Data)
				if err != nil {
					return nil, nil, err
				}
				return steps.WithAgents(cfg.WithNetwork(ctx), cfg.Agents), nil, nil
			},
		})
	}
	return f.store
}

// Read reads one workflow file from disk.
func (f *Folder) Read(slug string) (wfiles.File, error) {
	return f.files().Read(slug)
}

// Validate checks text against the data folder's secrets, MCP servers and agents.
func (f *Folder) Validate(ctx context.Context, name, text string) (wfiles.Validation, error) {
	return f.files().Validate(ctx, name, text)
}

// WebhookConflict returns "" for the devserver folder backend.
func (f *Folder) WebhookConflict(string, *workflow.Workflow) string { return "" }

// Create validates and writes a new workflow file.
func (f *Folder) Create(ctx context.Context, slug, text string) (wfiles.File, error) {
	return f.files().Create(ctx, slug, text)
}

// Save validates and writes an existing workflow file.
func (f *Folder) Save(ctx context.Context, slug, text, expectedHash string) (wfiles.File, error) {
	return f.files().Save(ctx, slug, text, expectedHash)
}

// Delete removes a workflow file.
func (f *Folder) Delete(ctx context.Context, slug string) error {
	_, err := f.DeleteResult(ctx, slug)
	return err
}

// DeleteResult removes a workflow file and returns the git_commit_on_save outcome.
func (f *Folder) DeleteResult(ctx context.Context, slug string) (wfiles.GitResult, error) {
	return f.files().DeleteResult(ctx, slug)
}

// startSignal passes the run's id on as soon as the recorder has stored it.
type startSignal struct {
	*store.Recorder
	id chan int64
}

func (s *startSignal) RunStarted(res *engine.Result) {
	s.Recorder.RunStarted(res)
	s.id <- res.ID
}
