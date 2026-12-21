package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// Served gives the UI what onq serve has loaded: the workflows serve runs,
// its history, and its runner, so a run fired from a page obeys the same
// overlap rules, max_runs, shutdown and logging as a trigger. It satisfies
// History, Workflows, Editor, Runner and Redactor.
type Served struct {
	*store.DB
	Service *triggers.Service
	// Files is the workflow file store shared with serve's MCP backend so
	// validation uses the same link context and concurrent writes serialize.
	// If nil, a store over Service.Dir and Service.Secrets is created lazily.
	Files *wfiles.Store

	mu  sync.Mutex
	sec secrets.Store
	red *secrets.Redactor
}

// Dir is the workflows folder.
func (s *Served) Dir() string { return s.Service.Dir() }

// Workflows lists the files serve knows. A file that was never valid is
// parsed again only to show its name; its errors are serve's.
func (s *Served) Workflows() ([]File, error) {
	var files []File
	for _, l := range s.Service.Loaded() {
		path := filepath.Join(s.Dir(), l.File)
		src, _ := os.ReadFile(path)
		wf := l.Workflow
		if wf == nil {
			wf, _ = workflow.Parse(l.File, src, s.Service.Secrets())
		}
		files = append(files, File{Path: path, Source: src, Workflow: wf, Errors: l.Invalid, Active: l.Workflow != nil, Health: l.Health})
	}
	return files, nil
}

// Start fires the version of the workflow serve runs, as kind manual,
// through serve's runner. A busy workflow with overlap: skip stores the
// firing as a skipped run with the reason, which the page then shows.
func (s *Served) Start(slug string, payload any, meta store.Meta) (int64, error) {
	for _, l := range s.Service.Loaded() {
		if workflow.Slug(l.File) != slug {
			continue
		}
		if l.Workflow == nil {
			return 0, &InvalidError{Errors: l.Invalid}
		}
		if err := engine.ValidateResume(l.Workflow, meta.FromStep, meta.Prior); err != nil {
			return 0, &InvalidError{Errors: []string{engine.ForRun(err.Error(), meta.RerunOf)}}
		}
		f, err := s.Service.Runner().FireMeta(l.Workflow, meta, payload)
		if errors.Is(err, triggers.ErrStopping) {
			return 0, errors.New("onq is stopping, so the run was not started")
		}
		return f.ID, err
	}
	return 0, ErrNoWorkflow
}

// Cancel stops a running or queued run in serve's runner.
func (s *Served) Cancel(runID int64, by string) bool {
	return s.Service.Runner().Cancel(runID, by)
}

// redactor follows the secrets serve uses, which change when the file does.
func (s *Served) redactor() *secrets.Redactor {
	sec := s.Service.Secrets()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.red == nil || !sameStore(sec, s.sec) {
		s.sec, s.red = sec, secrets.NewRedactor(sec)
	}
	return s.red
}

// sameStore reports whether a and b hold the same names and values.
func sameStore(a, b secrets.Store) bool {
	if a == nil || b == nil {
		return a == b
	}
	an, bn := a.Names(), b.Names()
	if len(an) != len(bn) {
		return false
	}
	for i, n := range an {
		av, _ := a.Get(n)
		bv, _ := b.Get(bn[i])
		if n != bn[i] || av != bv {
			return false
		}
	}
	return true
}

func (s *Served) String(text string) string { return s.redactor().String(text) }
func (s *Served) Value(v any) any           { return s.redactor().Value(v) }

// SecretNames returns the names of secrets serve currently knows (never values).
func (s *Served) SecretNames() []string {
	sec := s.Service.Secrets()
	if sec == nil {
		return nil
	}
	return sec.Names()
}

func (s *Served) files() *wfiles.Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Files == nil {
		s.Files = wfiles.New(wfiles.Options{
			Dir: s.Service.Dir(),
			Secrets: func() (secrets.Store, error) {
				return s.Service.Secrets(), nil
			},
		})
	}
	return s.Files
}

// Read reads one workflow file from disk.
func (s *Served) Read(slug string) (wfiles.File, error) {
	return s.files().Read(slug)
}

// Validate checks text against serve's secrets, MCP servers and agents.
func (s *Served) Validate(ctx context.Context, name, text string) (wfiles.Validation, error) {
	return s.files().Validate(ctx, name, text)
}

// WebhookConflict reports whether another running workflow already uses wf's webhook path.
func (s *Served) WebhookConflict(file string, wf *workflow.Workflow) string {
	return s.Service.WebhookConflict(file, wf)
}

// Create validates and writes a new workflow file, then synchronously reloads serve.
func (s *Served) Create(ctx context.Context, slug, text string) (wfiles.File, error) {
	f, err := s.files().Create(ctx, slug, text)
	if err == nil {
		s.Service.Scan()
	}
	return f, err
}

// Save validates and writes an existing workflow file, then synchronously reloads serve.
func (s *Served) Save(ctx context.Context, slug, text, expectedHash string) (wfiles.File, error) {
	f, err := s.files().Save(ctx, slug, text, expectedHash)
	if err == nil {
		s.Service.Scan()
	}
	return f, err
}

// Delete removes a workflow file, then synchronously reloads serve.
func (s *Served) Delete(ctx context.Context, slug string) error {
	_, err := s.DeleteResult(ctx, slug)
	return err
}

// DeleteResult removes a workflow file, synchronously reloads serve, and
// returns the git_commit_on_save outcome.
func (s *Served) DeleteResult(ctx context.Context, slug string) (wfiles.GitResult, error) {
	res, err := s.files().DeleteResult(ctx, slug)
	if err == nil {
		s.Service.Scan()
	}
	return res, err
}
