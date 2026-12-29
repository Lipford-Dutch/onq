// Package wfiles is the one place that reads, validates, creates, saves and
// deletes workflow files in a workflows folder.
//
// Workflows are addressed by slug (the file name without .yaml). New files
// must use lowercase letters, digits, hyphens and underscores, starting with a
// letter or digit (ValidSlug). Existing files may be addressed by any safe
// single path element (SafeSlug), matching every .yaml file the loader loads
// while preventing path traversal.
//
// Create and Save validate the text with the same parse and offline link path
// as `onq validate` before writing, and write atomically (temporary file in
// the same folder, fsync, mode 0644, rename) so an invalid or interrupted
// write never alters the file on disk. Save accepts an optional expected
// SHA-256 hex hash from Read and refuses with ErrConflict when the file on
// disk has changed since.
package wfiles

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/fsutil"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// Sentinel errors returned by Store operations.
var (
	ErrInvalidSlug = errors.New("invalid workflow slug")
	ErrNotFound    = errors.New("no such workflow")
	ErrExists      = errors.New("workflow already exists")
	ErrConflict    = errors.New("workflow file changed on disk")
	ErrSymlink     = errors.New("workflow file is a symbolic link")
)

// slugRule matches valid workflow slugs: lowercase letters, digits, hyphens
// and underscores, starting with a letter or digit.
var slugRule = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

const maxSlugLen = 128

// File is one workflow file read from or written to disk.
type File struct {
	Slug string
	File string // "<slug>.yaml"
	Path string // full path on disk
	Text string
	Hash string    // SHA-256 hex digest of Text
	Git  GitResult // outcome of git_commit_on_save on Create/Save
}

// Validation is the result of checking a workflow's text.
type Validation struct {
	OK       bool               `json:"ok"`
	File     string             `json:"file"`
	Workflow *workflow.Workflow `json:"-"`
	Errors   []workflow.Error   `json:"errors"`
	Messages []string           `json:"messages"` // each error in `onq validate` text form
}

// InvalidError is returned by Create and Save when the workflow text fails
// validation. Nothing is written to disk.
type InvalidError struct {
	Errors []workflow.Error
}

func (e *InvalidError) Error() string {
	return strings.Join(e.Messages(), "\n")
}

// Messages returns each error formatted as `onq validate` prints it.
func (e *InvalidError) Messages() []string {
	msgs := make([]string, len(e.Errors))
	for i, err := range e.Errors {
		msgs[i] = err.String()
	}
	return msgs
}

// Options configures a Store.
type Options struct {
	// Dir is the workflows folder (required).
	Dir string
	// Secrets returns the current secrets for validation. Nil means none.
	Secrets func() (secrets.Store, error)
	// MCPServers returns the configured MCP servers for offline link checks.
	// Nil means none.
	MCPServers func() (map[string]config.MCPServer, error)
	// LinkContext optionally enriches the context passed to workflow.Link.
	// The func it returns, when not nil, is called after the check and lets
	// go of what the context holds, such as an MCP manager made for it.
	LinkContext func(ctx context.Context, sec secrets.Store) (context.Context, func(), error)
}

// Store manages workflow files inside one workflows folder. It is safe for
// concurrent use within a process.
type Store struct {
	gitLog      io.Writer
	dir         string
	secrets     func() (secrets.Store, error)
	mcpServers  func() (map[string]config.MCPServer, error)
	linkContext func(context.Context, secrets.Store) (context.Context, func(), error)

	// webhookConflict, when set, names a webhook path another workflow
	// already listens on: serve's own check (SetWebhookConflict).
	webhookConflict func(file string, wf *workflow.Workflow) string

	mu sync.Mutex
}

// SetWebhookConflict makes Create and Save refuse a workflow whose webhook
// path another workflow already listens on, with conflict's sentence. It is
// called at startup, before sharing the store with writers.
func (s *Store) SetWebhookConflict(conflict func(file string, wf *workflow.Workflow) string) {
	s.webhookConflict = conflict
}

// checkConflicts adds the webhook path check to a validation that passed.
func (s *Store) checkConflicts(v Validation) error {
	if !v.OK {
		return &InvalidError{Errors: v.Errors}
	}
	if s.webhookConflict == nil || v.Workflow == nil {
		return nil
	}
	if msg := s.webhookConflict(v.File, v.Workflow); msg != "" {
		return &InvalidError{Errors: []workflow.Error{{File: v.File, Message: strings.TrimPrefix(msg, v.File+": ")}}}
	}
	return nil
}

// New returns a Store for opts.Dir.
func New(opts Options) *Store {
	return &Store{
		dir:         filepath.Clean(opts.Dir),
		secrets:     opts.Secrets,
		mcpServers:  opts.MCPServers,
		linkContext: opts.LinkContext,
	}
}

// Dir is the workflows folder.
func (s *Store) Dir() string { return s.dir }

// ValidSlug checks that slug is a valid name for a new workflow file.
func ValidSlug(slug string) error {
	if slug == "" {
		return fmt.Errorf("%w: slug is required", ErrInvalidSlug)
	}
	if len(slug) > maxSlugLen {
		return fmt.Errorf("%w: %q is longer than %d characters", ErrInvalidSlug, slug, maxSlugLen)
	}
	if !slugRule.MatchString(slug) {
		return fmt.Errorf("%w: %q must use lowercase letters, digits, - and _, starting with a letter or digit", ErrInvalidSlug, slug)
	}
	return nil
}

// SafeSlug checks that slug is one safe path element for an existing workflow
// file: non-empty, at most 128 bytes, no path separators or NUL, not starting
// with '.', and filepath.Base(slug+".yaml") == slug+".yaml".
func SafeSlug(slug string) error {
	if slug == "" {
		return fmt.Errorf("%w: slug is required", ErrInvalidSlug)
	}
	if len(slug) > maxSlugLen {
		return fmt.Errorf("%w: %q is longer than %d characters", ErrInvalidSlug, slug, maxSlugLen)
	}
	if strings.ContainsAny(slug, "/\\\x00") || strings.HasPrefix(slug, ".") {
		return fmt.Errorf("%w: %q is not a safe workflow slug", ErrInvalidSlug, slug)
	}
	file := slug + ".yaml"
	if filepath.Base(file) != file {
		return fmt.Errorf("%w: %q is not a safe workflow slug", ErrInvalidSlug, slug)
	}
	return nil
}

// Hash returns the SHA-256 hex digest of b.
func Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// newPathFor enforces the strict ValidSlug rule for creating a new file.
func (s *Store) newPathFor(slug string) (string, error) {
	if err := ValidSlug(slug); err != nil {
		return "", err
	}
	return s.joinSafe(slug)
}

// existingPathFor enforces the SafeSlug rule for addressing an existing file.
func (s *Store) existingPathFor(slug string) (string, error) {
	if err := SafeSlug(slug); err != nil {
		return "", err
	}
	return s.joinSafe(slug)
}

func (s *Store) joinSafe(slug string) (string, error) {
	file := slug + ".yaml"
	p := filepath.Join(s.dir, file)
	if filepath.Dir(p) != s.dir || filepath.Base(p) != file {
		return "", fmt.Errorf("%w: %q", ErrInvalidSlug, slug)
	}
	return p, nil
}

// List returns the slugs of all .yaml files in the workflows folder, sorted.
func (s *Store) List() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var slugs []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			slugs = append(slugs, strings.TrimSuffix(e.Name(), ".yaml"))
		}
	}
	sort.Strings(slugs)
	return slugs, nil
}

// Read reads one workflow file by slug and returns its text and SHA-256 hash.
func (s *Store) Read(slug string) (File, error) {
	path, err := s.existingPathFor(slug)
	if err != nil {
		return File{}, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return File{}, fmt.Errorf("no workflow %q: %w", slug, ErrNotFound)
	}
	if err != nil {
		return File{}, err
	}
	return File{
		Slug: slug,
		File: slug + ".yaml",
		Path: path,
		Text: string(b),
		Hash: Hash(b),
	}, nil
}

// SetEnabled sets or inserts a top-level `enabled: true|false` line while
// preserving the rest of the workflow YAML file verbatim.
func SetEnabled(src string, enable bool) string {
	val := "false"
	if enable {
		val = "true"
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n"), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "enabled:") {
			rest := strings.TrimPrefix(line, "enabled:")
			comment := ""
			if idx := strings.Index(rest, " #"); idx >= 0 {
				comment = rest[idx:]
			}
			lines[i] = "enabled: " + val + comment
			return strings.Join(lines, "\n")
		}
	}
	for i, line := range lines {
		if strings.HasPrefix(line, "name:") {
			out := make([]string, 0, len(lines)+1)
			out = append(out, lines[:i+1]...)
			out = append(out, "enabled: "+val)
			out = append(out, lines[i+1:]...)
			return strings.Join(out, "\n")
		}
	}
	return "enabled: " + val + "\n" + src
}

// Validate parses and links text the way `onq validate` does (without
// --online) and returns structured errors and their text form. Nothing is
// written to disk. name may be a slug, a file name ending in .yaml, or "".
func (s *Store) Validate(ctx context.Context, name, text string) (Validation, error) {
	return s.ValidateOnline(ctx, name, text, false)
}

// ValidateOnline is Validate with optional online MCP server tool/schema checks.
func (s *Store) ValidateOnline(ctx context.Context, name, text string, online bool) (Validation, error) {
	fileName := strings.TrimSpace(name)
	if fileName == "" {
		fileName = "workflow.yaml"
	} else {
		fileName = filepath.Base(fileName)
		if !strings.HasSuffix(fileName, ".yaml") {
			fileName += ".yaml"
		}
	}
	sec := secrets.Store(secrets.FromEnv(nil))
	if s.secrets != nil {
		var err error
		sec, err = s.secrets()
		if err != nil {
			return Validation{}, err
		}
	}
	lctx := ctx
	if lctx == nil {
		lctx = context.Background()
	}
	var closeMgr func()
	if s.mcpServers != nil {
		servers, err := s.mcpServers()
		if err != nil {
			return Validation{}, err
		}
		m := mcp.NewManager(servers, sec)
		if online {
			closeMgr = func() { _ = m.Close() }
			defer closeMgr()
		}
		lctx = mcp.WithManager(lctx, m)
	}
	if s.linkContext != nil {
		var release func()
		var err error
		lctx, release, err = s.linkContext(lctx, sec)
		if err != nil {
			return Validation{}, err
		}
		if release != nil {
			defer release()
		}
	}
	wf, errs := workflow.Parse(fileName, []byte(text), sec)
	errs = workflow.Merge(errs, workflow.Link(lctx, wf, online))
	if line := redactionMarkLine(text); line > 0 {
		errs = workflow.Merge(errs, []workflow.Error{{
			File:    fileName,
			Line:    line,
			Message: "contains a hidden secret value (" + secrets.Mask + "); a hidden secret cannot be written back, use ${secrets.<name>} instead",
		}})
	}
	if errs == nil {
		errs = []workflow.Error{}
	}
	msgs := make([]string, len(errs))
	for i, e := range errs {
		msgs[i] = e.String()
	}
	return Validation{
		OK:       len(errs) == 0,
		File:     fileName,
		Workflow: wf,
		Errors:   errs,
		Messages: msgs,
	}, nil
}

// Create validates text and writes a new workflow file for slug. It refuses
// with ErrExists if the slug already exists on disk, or *InvalidError if text
// does not validate.
func (s *Store) Create(ctx context.Context, slug, text string) (File, error) {
	path, err := s.newPathFor(slug)
	if err != nil {
		return File{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return File{}, fmt.Errorf("%s.yaml is a symbolic link; edit the linked file on disk instead: %w", slug, ErrSymlink)
		}
		return File{}, fmt.Errorf("workflow %q already exists: %w", slug, ErrExists)
	} else if !errors.Is(err, os.ErrNotExist) {
		return File{}, err
	}
	v, err := s.Validate(ctx, slug, text)
	if err != nil {
		return File{}, err
	}
	if err := s.checkConflicts(v); err != nil {
		return File{}, err
	}
	if err := writeAtomic(s.dir, path, []byte(text)); err != nil {
		return File{}, err
	}
	gitRes := s.commit(ctx, path, false)
	return File{
		Slug: slug,
		File: slug + ".yaml",
		Path: path,
		Text: text,
		Hash: Hash([]byte(text)),
		Git:  gitRes,
	}, nil
}

// Save validates text and creates or replaces the workflow file for slug.
// Existing files may use any SafeSlug; creating a new file requires ValidSlug.
// When expectedHash is non-empty, Save refuses with ErrConflict if the file
// on disk does not exist or has a different SHA-256 hash. An invalid text is
// never written.
func (s *Store) Save(ctx context.Context, slug, text, expectedHash string) (File, error) {
	path, err := s.existingPathFor(slug)
	if err != nil {
		return File{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return File{}, fmt.Errorf("%s.yaml is a symbolic link; edit the linked file on disk instead: %w", slug, ErrSymlink)
	}
	cur, readErr := os.ReadFile(path)
	if errors.Is(readErr, os.ErrNotExist) {
		if expectedHash != "" {
			return File{}, fmt.Errorf("workflow %q was removed on disk: %w", slug, ErrConflict)
		}
		if err := ValidSlug(slug); err != nil {
			return File{}, err
		}
	} else if readErr != nil {
		return File{}, readErr
	} else if expectedHash != "" && Hash(cur) != expectedHash {
		return File{}, fmt.Errorf("workflow %q changed on disk since it was read: %w", slug, ErrConflict)
	}
	v, err := s.Validate(ctx, slug, text)
	if err != nil {
		return File{}, err
	}
	if err := s.checkConflicts(v); err != nil {
		return File{}, err
	}
	if err := writeAtomic(s.dir, path, []byte(text)); err != nil {
		return File{}, err
	}
	var gitRes GitResult
	if string(cur) != text {
		gitRes = s.commit(ctx, path, false)
	} else if s.gitLog != nil {
		gitRes = GitResult{Status: GitSkipped, Reason: "unchanged workflow"}
		fmt.Fprintln(s.gitLog, "onq: unchanged workflow, skipping Git commit")
	}
	return File{
		Slug: slug,
		File: slug + ".yaml",
		Path: path,
		Text: text,
		Hash: Hash([]byte(text)),
		Git:  gitRes,
	}, nil
}

// Delete removes the workflow file for slug. It returns ErrNotFound if no
// such file exists.
func (s *Store) Delete(slug string) error { return s.DeleteContext(context.Background(), slug) }

func (s *Store) DeleteContext(ctx context.Context, slug string) error {
	_, err := s.DeleteResult(ctx, slug)
	return err
}

// DeleteResult removes the workflow file for slug and returns the outcome of
// git_commit_on_save. It returns ErrNotFound if no such file exists.
func (s *Store) DeleteResult(ctx context.Context, slug string) (GitResult, error) {
	path, err := s.existingPathFor(slug)
	if err != nil {
		return GitResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return GitResult{}, fmt.Errorf("no workflow %q: %w", slug, ErrNotFound)
	}
	if err != nil {
		return GitResult{}, err
	}
	return s.commit(ctx, path, true), nil
}

// redactionMarkLine returns the 1-based line number of the first occurrence
// of secrets.Mask in text, or 0 if absent.
func redactionMarkLine(text string) int {
	for i, line := range strings.Split(text, "\n") {
		if strings.Contains(line, secrets.Mask) {
			return i + 1
		}
	}
	return 0
}

// writeAtomic writes data to a temporary file in dir, fsyncs it, sets mode
// 0644 and renames it to path. Any failure removes the temporary file.
func writeAtomic(dir, path string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".onq-wfiles-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o644); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := fsutil.Rename(tmpPath, path); err != nil {
		return err
	}
	ok = true
	return nil
}
