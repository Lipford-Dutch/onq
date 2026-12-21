package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

const (
	maxWorkflowText = 1 << 20 // 1 MiB decoded workflow YAML
	maxEditorBody   = 4 << 20 // 4 MiB URL-encoded form body for editor POSTs
)

// newWorkflowSample returns the starter YAML shown on GET /new. It starts with
// enabled: false so saving a draft does not immediately activate triggers.
func newWorkflowSample(formatDocsURL string) string {
	return fmt.Sprintf(`# A sample workflow. Give it a name above and create it, then run it by hand
# with the Run button on its page, or: onq run <name>
# Every key is described in the workflow format docs: %s
name: Hello
enabled: false
on:
  schedule:
    cron: "0 9 * * 1-5"
steps:
  - name: greet
    command:
      argv: [echo, Hello from OnQ]
  - name: nothing_said
    if: ${steps.greet.stdout == ""}
    stop: the greeting was empty
  - name: repeat
    command:
      argv: [echo, "greet printed ${size(steps.greet.stdout)} characters"]
`, formatDocsURL)
}

type editorPage struct {
	base
	Create        bool
	Slug          string
	Path          string
	Dir           string
	Text          string // unredacted file text as on disk or as typed
	Hash          string
	Removed       bool // true after a removed-on-disk refusal when the file can be written back
	ReadOnly      bool // true when the file on disk is larger than 1 MiB
	FormatDocsURL string
	SlugError     string
	ValidMessage  string
	Errors        []string
	ProblemNote   string // top-level problem sentence (conflict, removed, missing hash, too large, read-only)
	DiskText      string // redacted current text on disk (stale-file conflict or read-only view)
	Rows          int
	Lines         []int
	SecretNames   []string
	MCPNames      []string
	AgentNames    []string
}

func (s *server) renderEditor(w http.ResponseWriter, status int, p editorPage) {
	// The gutter numbers every row of the box; the box has room for ten
	// more lines than the text, so typed lines stay numbered until Check.
	lineCount := strings.Count(p.Text, "\n") + 1
	rows := max(30, lineCount+10)
	p.Rows = rows
	p.Lines = make([]int, rows)
	for i := range rows {
		p.Lines[i] = i + 1
	}
	if raw := s.secretNames(); len(raw) > 0 {
		p.SecretNames = make([]string, len(raw))
		for i, n := range raw {
			p.SecretNames[i] = s.clean(n)
		}
		sort.Strings(p.SecretNames)
	}
	if len(s.Settings.MCPServers) > 0 {
		p.MCPNames = make([]string, 0, len(s.Settings.MCPServers))
		for n := range s.Settings.MCPServers {
			p.MCPNames = append(p.MCPNames, s.clean(n))
		}
		sort.Strings(p.MCPNames)
	}
	if len(s.Settings.Agents) > 0 {
		p.AgentNames = make([]string, 0, len(s.Settings.Agents))
		for n := range s.Settings.Agents {
			p.AgentNames = append(p.AgentNames, s.clean(n))
		}
		sort.Strings(p.AgentNames)
	}
	s.page(w, status, "editor", p)
}

type deletePage struct {
	base
	Slug string
	Name string
	Path string
}

type gitDeleter interface {
	DeleteResult(ctx context.Context, slug string) (wfiles.GitResult, error)
}

// gitNotice is the Git outcome of a save or delete, shown once on the next
// page: a skipped commit is a .notice, a failed one a .problem.
type gitNotice struct {
	Text    string
	Problem bool
}

func (s *server) putNotice(n gitNotice) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	s.noticesMu.Lock()
	defer s.noticesMu.Unlock()
	if s.notices == nil {
		s.notices = map[string]gitNotice{}
	}
	if len(s.notices) >= 64 {
		clear(s.notices)
	}
	s.notices[id] = n
	return id
}

func (s *server) takeNotice(id string) gitNotice {
	if id == "" {
		return gitNotice{}
	}
	s.noticesMu.Lock()
	defer s.noticesMu.Unlock()
	n := s.notices[id]
	delete(s.notices, id)
	return n
}

func gitNoticeMessage(verb string, res wfiles.GitResult) gitNotice {
	switch res.Status {
	case wfiles.GitFailed:
		if res.Reason == "" {
			return gitNotice{Text: verb + ", but Git commit failed.", Problem: true}
		}
		return gitNotice{Text: fmt.Sprintf("%s, but Git commit failed: %s", verb, res.Reason), Problem: true}
	case wfiles.GitSkipped:
		if res.Reason == "" || res.Reason == "unchanged workflow" {
			return gitNotice{}
		}
		return gitNotice{Text: fmt.Sprintf("%s, but Git commit was skipped: %s", verb, res.Reason)}
	default:
		return gitNotice{}
	}
}

func (s *server) redirectWithGit(w http.ResponseWriter, r *http.Request, target, verb string, res wfiles.GitResult) {
	if n := gitNoticeMessage(verb, res); n.Text != "" {
		n.Text = s.clean(n.Text)
		target += "?notice=" + s.putNotice(n)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// normalizeNewlines turns browser CRLF (or lone CR) textarea line endings into LF.
func normalizeNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

func (s *server) cleanSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = s.clean(v)
	}
	return out
}

func slugErrorText(slug string, err error) string {
	if slug == "" {
		return "Name is required. Use lowercase letters, digits, hyphens and underscores, starting with a letter or digit."
	}
	return strings.TrimPrefix(err.Error(), wfiles.ErrInvalidSlug.Error()+": ")
}

func (s *server) requireEditor(w http.ResponseWriter, r *http.Request) Editor {
	ed := s.editor()
	if ed == nil {
		s.fail(w, r, http.StatusNotFound, "Not available", "Editing workflows in the browser is not enabled on this server.", nil)
		return nil
	}
	return ed
}

// validateEditorText runs offline validation and serve's webhook-path conflict check.
func (s *server) validateEditorText(ctx context.Context, ed Editor, slug, text string) ([]string, error) {
	v, err := ed.Validate(ctx, slug, text)
	if err != nil {
		return nil, err
	}
	if !v.OK {
		return s.cleanSlice(v.Messages), nil
	}
	if msg := ed.WebhookConflict(v.File, v.Workflow); msg != "" {
		return []string{s.clean(msg)}, nil
	}
	return nil, nil
}

// workflowNew is GET /new: form to create a new workflow.
func (s *server) workflowNew(w http.ResponseWriter, r *http.Request) {
	if s.requireEditor(w, r) == nil {
		return
	}
	b := s.base(w, r, "workflows")
	b.HideTheme = true
	docsURL := s.formatDocsURL()
	p := editorPage{
		base:          b,
		Create:        true,
		Dir:           s.clean(s.Workflows.Dir()),
		Text:          newWorkflowSample(docsURL),
		FormatDocsURL: docsURL,
	}
	s.renderEditor(w, http.StatusOK, p)
}

// workflowCreate is POST /workflows: check or create a new workflow file.
func (s *server) workflowCreate(w http.ResponseWriter, r *http.Request) {
	ed := s.requireEditor(w, r)
	if ed == nil {
		return
	}
	slug := strings.TrimSpace(r.PostFormValue("slug"))
	text := normalizeNewlines(r.PostFormValue("text"))
	action := r.PostFormValue("action")

	b := s.base(w, r, "workflows")
	b.HideTheme = true
	p := editorPage{
		base:          b,
		Create:        true,
		Slug:          s.clean(slug),
		Dir:           s.clean(s.Workflows.Dir()),
		Text:          s.clean(strings.ToValidUTF8(text, "")),
		FormatDocsURL: s.formatDocsURL(),
	}

	if len(text) > maxWorkflowText {
		p.ProblemNote = fmt.Sprintf("The workflow text is %d bytes, larger than the 1 MiB browser editor limit. Nothing was written.", len(text))
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
		return
	}

	var slugErr string
	if err := wfiles.ValidSlug(slug); err != nil {
		slugErr = slugErrorText(slug, err)
	} else if _, err := ed.Read(slug); err == nil {
		slugErr = fmt.Sprintf("A workflow named %q already exists (%s.yaml).", slug, slug)
	}

	if action == "check" {
		errs, err := s.validateEditorText(r.Context(), ed, slug, text)
		if err != nil {
			p.ProblemNote = s.clean("Could not validate workflow: " + err.Error())
			s.renderEditor(w, http.StatusInternalServerError, p)
			return
		}
		if slugErr == "" && len(errs) == 0 {
			p.ValidMessage = s.clean(fmt.Sprintf("Valid: %s.yaml has no errors.", slug))
			s.renderEditor(w, http.StatusOK, p)
			return
		}
		p.SlugError = s.clean(slugErr)
		p.Errors = errs
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
		return
	}

	if slugErr != "" {
		p.SlugError = s.clean(slugErr)
		if errs, err := s.validateEditorText(r.Context(), ed, slug, text); err == nil && len(errs) > 0 {
			p.Errors = errs
		}
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
		return
	}

	errs, err := s.validateEditorText(r.Context(), ed, slug, text)
	if err != nil {
		p.ProblemNote = s.clean("Could not validate workflow: " + err.Error())
		s.renderEditor(w, http.StatusInternalServerError, p)
		return
	}
	if len(errs) > 0 {
		p.Errors = errs
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
		return
	}

	saved, err := ed.Create(r.Context(), slug, text)
	var inv *wfiles.InvalidError
	switch {
	case errors.Is(err, wfiles.ErrExists):
		p.SlugError = s.clean(fmt.Sprintf("A workflow named %q already exists (%s.yaml).", slug, slug))
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
	case errors.Is(err, wfiles.ErrSymlink):
		p.ProblemNote = s.clean(fmt.Sprintf("%s.yaml is a symbolic link, so nothing was written. Edit the linked file on disk instead.", slug))
		s.renderEditor(w, http.StatusConflict, p)
	case errors.Is(err, wfiles.ErrInvalidSlug):
		p.SlugError = s.clean(slugErrorText(slug, err))
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
	case errors.As(err, &inv):
		p.Errors = s.cleanSlice(inv.Messages())
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
	case err != nil:
		p.ProblemNote = s.clean("Could not create workflow: " + err.Error())
		s.renderEditor(w, http.StatusInternalServerError, p)
	default:
		s.redirectWithGit(w, r, "/workflows/"+url.PathEscape(slug), "Saved", saved.Git)
	}
}

// workflowEdit is GET /workflows/{slug}/edit: open an existing workflow file
// for editing (even if the file on disk is currently invalid). Files larger
// than 1 MiB open read-only.
func (s *server) workflowEdit(w http.ResponseWriter, r *http.Request) {
	ed := s.requireEditor(w, r)
	if ed == nil {
		return
	}
	slug := r.PathValue("slug")
	f, err := ed.Read(slug)
	if errors.Is(err, wfiles.ErrNotFound) || errors.Is(err, wfiles.ErrInvalidSlug) {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	b := s.base(w, r, "workflows")
	b.HideTheme = true
	p := editorPage{
		base:          b,
		Slug:          s.clean(f.Slug),
		Path:          s.clean(f.Path),
		FormatDocsURL: s.formatDocsURL(),
	}
	if len(f.Text) > maxWorkflowText {
		p.ReadOnly = true
		p.ProblemNote = s.clean(fmt.Sprintf("This file is %d bytes, larger than the 1 MiB limit, so it is too large to edit here. Edit %s on disk instead.", len(f.Text), f.Path))
		p.DiskText = s.clean(f.Text)
		s.renderEditor(w, http.StatusOK, p)
		return
	}
	p.Text = s.clean(strings.ToValidUTF8(f.Text, ""))
	p.Hash = f.Hash
	if errs, err := s.validateEditorText(r.Context(), ed, f.Slug, f.Text); err == nil && len(errs) > 0 {
		p.Errors = errs
	}
	s.renderEditor(w, http.StatusOK, p)
}

func removedSlugNote(slug string, canRecreate bool) string {
	if !canRecreate {
		return fmt.Sprintf("This file was removed on disk and cannot be created again under the name %q (new workflow names must use lowercase letters, digits, hyphens and underscores, starting with a letter or digit). Copy your text and create a new workflow with a valid name.", slug)
	}
	return "This file was removed on disk since you opened it. Nothing was written. Click Save again to write it back."
}

// workflowSave is POST /workflows/{slug}/edit: check or save changes.
// Every refusal after the form is parsed re-renders the form with the typed text.
func (s *server) workflowSave(w http.ResponseWriter, r *http.Request) {
	ed := s.requireEditor(w, r)
	if ed == nil {
		return
	}
	slug := r.PathValue("slug")
	text := normalizeNewlines(r.PostFormValue("text"))
	hash := r.PostFormValue("hash")
	recreate := r.PostFormValue("recreate") == "1"
	action := r.PostFormValue("action")

	if err := wfiles.SafeSlug(slug); err != nil {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q.", slug), nil)
		return
	}

	cur, readErr := ed.Read(slug)
	path := ""
	if readErr == nil {
		path = cur.Path
	}

	b := s.base(w, r, "workflows")
	b.HideTheme = true
	p := editorPage{
		base:          b,
		Slug:          s.clean(slug),
		Path:          s.clean(path),
		Text:          s.clean(strings.ToValidUTF8(text, "")),
		Hash:          hash,
		Removed:       recreate,
		FormatDocsURL: s.formatDocsURL(),
	}

	if len(text) > maxWorkflowText {
		p.ProblemNote = fmt.Sprintf("The workflow text is %d bytes, larger than the 1 MiB browser editor limit. Nothing was written.", len(text))
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
		return
	}

	canRecreate := wfiles.ValidSlug(slug) == nil

	if action == "check" {
		errs, err := s.validateEditorText(r.Context(), ed, slug, text)
		if err != nil {
			p.ProblemNote = s.clean("Could not validate workflow: " + err.Error())
			s.renderEditor(w, http.StatusInternalServerError, p)
			return
		}
		if errors.Is(readErr, wfiles.ErrNotFound) {
			p.Removed = canRecreate
			p.Hash = ""
			p.ProblemNote = s.clean(removedSlugNote(slug, canRecreate))
			p.Errors = errs
			s.renderEditor(w, http.StatusConflict, p)
			return
		}
		if readErr != nil {
			p.ProblemNote = s.clean("Could not read workflow on disk: " + readErr.Error())
			s.renderEditor(w, http.StatusInternalServerError, p)
			return
		}
		if len(errs) == 0 {
			p.ValidMessage = s.clean(fmt.Sprintf("Valid: %s.yaml has no errors.", slug))
			s.renderEditor(w, http.StatusOK, p)
			return
		}
		p.Errors = errs
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
		return
	}

	// Save action: handle file absent on disk vs file present on disk.
	if errors.Is(readErr, wfiles.ErrNotFound) {
		if !canRecreate {
			p.Removed = false
			p.Hash = ""
			p.ProblemNote = s.clean(removedSlugNote(slug, false))
			s.renderEditor(w, http.StatusUnprocessableEntity, p)
			return
		}
		if !recreate {
			p.Hash = ""
			if hash == "" {
				p.Removed = false
				p.ProblemNote = "The form is missing the file's version hash and the file does not exist on disk. Nothing was written."
			} else {
				p.Removed = true
				p.ProblemNote = s.clean(removedSlugNote(slug, true))
			}
			s.renderEditor(w, http.StatusConflict, p)
			return
		}
		// Explicit deliberate recreate after the removed-on-disk page.
		p.Removed = true
		p.Hash = ""
		errs, err := s.validateEditorText(r.Context(), ed, slug, text)
		if err != nil {
			p.ProblemNote = s.clean("Could not validate workflow: " + err.Error())
			s.renderEditor(w, http.StatusInternalServerError, p)
			return
		}
		if len(errs) > 0 {
			p.Errors = errs
			s.renderEditor(w, http.StatusUnprocessableEntity, p)
			return
		}
		saved, err := ed.Create(r.Context(), slug, text)
		var inv *wfiles.InvalidError
		switch {
		case errors.Is(err, wfiles.ErrExists):
			if disk, diskErr := ed.Read(slug); diskErr == nil {
				p.Removed = false
				p.Path = s.clean(disk.Path)
				p.Hash = disk.Hash
				p.DiskText = s.clean(disk.Text)
				p.ProblemNote = "This file reappeared on disk before it could be written back. Nothing was written. Compare your text with the file on disk below; clicking Save again will overwrite it."
			} else {
				p.ProblemNote = "This file changed on disk before it could be written back. Nothing was written."
			}
			s.renderEditor(w, http.StatusConflict, p)
		case errors.As(err, &inv):
			p.Errors = s.cleanSlice(inv.Messages())
			s.renderEditor(w, http.StatusUnprocessableEntity, p)
		case err != nil:
			p.ProblemNote = s.clean("Could not write workflow: " + err.Error())
			s.renderEditor(w, http.StatusInternalServerError, p)
		default:
			s.redirectWithGit(w, r, "/workflows/"+url.PathEscape(slug), "Saved", saved.Git)
		}
		return
	}
	if readErr != nil {
		p.ProblemNote = s.clean("Could not read workflow on disk: " + readErr.Error())
		s.renderEditor(w, http.StatusInternalServerError, p)
		return
	}

	// File exists on disk: recreate is never honored, and a matching hash is required.
	p.Removed = false
	if hash == "" {
		p.Hash = cur.Hash
		p.DiskText = s.clean(cur.Text)
		p.ProblemNote = "The form is missing the file's version hash, so nothing was written. Compare your text with the file on disk below; clicking Save again will overwrite it."
		s.renderEditor(w, http.StatusConflict, p)
		return
	}
	if hash != cur.Hash {
		p.Hash = cur.Hash
		p.DiskText = s.clean(cur.Text)
		p.ProblemNote = "This file changed on disk since you opened it. Nothing was written. Compare your text with the file on disk below; clicking Save again will overwrite it."
		s.renderEditor(w, http.StatusConflict, p)
		return
	}

	errs, err := s.validateEditorText(r.Context(), ed, slug, text)
	if err != nil {
		p.ProblemNote = s.clean("Could not validate workflow: " + err.Error())
		s.renderEditor(w, http.StatusInternalServerError, p)
		return
	}
	if len(errs) > 0 {
		p.Errors = errs
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
		return
	}

	saved, err := ed.Save(r.Context(), slug, text, hash)
	var inv *wfiles.InvalidError
	switch {
	case errors.Is(err, wfiles.ErrConflict):
		disk, diskErr := ed.Read(slug)
		if errors.Is(diskErr, wfiles.ErrNotFound) {
			p.Hash = ""
			p.Removed = canRecreate
			p.ProblemNote = s.clean(removedSlugNote(slug, canRecreate))
			status := http.StatusConflict
			if !canRecreate {
				status = http.StatusUnprocessableEntity
			}
			s.renderEditor(w, status, p)
			return
		}
		if diskErr != nil {
			p.ProblemNote = s.clean("This file changed on disk and could not be read: " + diskErr.Error())
			s.renderEditor(w, http.StatusInternalServerError, p)
			return
		}
		p.Path = s.clean(disk.Path)
		p.Hash = disk.Hash
		p.DiskText = s.clean(disk.Text)
		p.ProblemNote = "This file changed on disk since you opened it. Nothing was written. Compare your text with the file on disk below; clicking Save again will overwrite it."
		s.renderEditor(w, http.StatusConflict, p)
	case errors.Is(err, wfiles.ErrSymlink):
		p.ProblemNote = s.clean(fmt.Sprintf("%s.yaml is a symbolic link, so nothing was written. Edit the linked file on disk instead.", slug))
		s.renderEditor(w, http.StatusConflict, p)
	case errors.As(err, &inv):
		p.Errors = s.cleanSlice(inv.Messages())
		s.renderEditor(w, http.StatusUnprocessableEntity, p)
	case err != nil:
		p.ProblemNote = s.clean("Could not save workflow: " + err.Error())
		s.renderEditor(w, http.StatusInternalServerError, p)
	default:
		s.redirectWithGit(w, r, "/workflows/"+url.PathEscape(slug), "Saved", saved.Git)
	}
}

// workflowDeleteAsk is GET /workflows/{slug}/delete: confirm deletion.
func (s *server) workflowDeleteAsk(w http.ResponseWriter, r *http.Request) {
	ed := s.requireEditor(w, r)
	if ed == nil {
		return
	}
	slug := r.PathValue("slug")
	f, err := ed.Read(slug)
	if errors.Is(err, wfiles.ErrNotFound) || errors.Is(err, wfiles.ErrInvalidSlug) {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	name := ""
	if wf, ok, err := s.findWorkflow(slug); err == nil && ok && wf.Workflow != nil {
		name = s.clean(wf.Workflow.Name)
	}
	p := deletePage{
		base: s.base(w, r, "workflows"),
		Slug: s.clean(f.Slug),
		Name: name,
		Path: s.clean(f.Path),
	}
	s.page(w, http.StatusOK, "delete", p)
}

// workflowDelete is POST /workflows/{slug}/delete: remove the workflow file.
func (s *server) workflowDelete(w http.ResponseWriter, r *http.Request) {
	ed := s.requireEditor(w, r)
	if ed == nil {
		return
	}
	slug := r.PathValue("slug")
	var gitRes wfiles.GitResult
	var err error
	if gd, ok := ed.(gitDeleter); ok {
		gitRes, err = gd.DeleteResult(r.Context(), slug)
	} else {
		err = ed.Delete(r.Context(), slug)
	}
	switch {
	case errors.Is(err, wfiles.ErrNotFound), errors.Is(err, wfiles.ErrInvalidSlug):
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
	case err != nil:
		s.serverError(w, r, err)
	default:
		s.redirectWithGit(w, r, "/", "Deleted", gitRes)
	}
}

// workflowToggle is POST /workflows/{slug}/toggle: atomically toggle enabled:
// true|false in the workflow file and redirect back to /workflows/{slug}.
func (s *server) workflowToggle(w http.ResponseWriter, r *http.Request) {
	ed := s.requireEditor(w, r)
	if ed == nil {
		return
	}
	slug := r.PathValue("slug")
	f, err := ed.Read(slug)
	if errors.Is(err, wfiles.ErrNotFound) || errors.Is(err, wfiles.ErrInvalidSlug) {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	enable := r.PostFormValue("enabled") == "true"
	updated := toggleEnabledYAML(normalizeNewlines(f.Text), enable)
	saved, err := ed.Save(r.Context(), slug, updated, f.Hash)
	var inv *wfiles.InvalidError
	switch {
	case errors.Is(err, wfiles.ErrConflict):
		s.fail(w, r, http.StatusConflict, "Changed on disk", "This workflow changed on disk before it could be updated. Reload the page and try again.", nil)
	case errors.Is(err, wfiles.ErrSymlink):
		s.fail(w, r, http.StatusConflict, "Refused", fmt.Sprintf("%s.yaml is a symbolic link, so nothing was written.", slug), nil)
	case errors.As(err, &inv):
		s.fail(w, r, http.StatusUnprocessableEntity, "Invalid workflow", "The workflow file has validation errors and could not be toggled:", s.cleanSlice(inv.Messages()))
	case err != nil:
		s.serverError(w, r, err)
	default:
		s.redirectWithGit(w, r, "/workflows/"+url.PathEscape(slug), "Saved", saved.Git)
	}
}

// toggleEnabledYAML sets or inserts a top-level `enabled: true|false` line
// while preserving the rest of the workflow file verbatim.
func toggleEnabledYAML(src string, enable bool) string {
	val := "false"
	if enable {
		val = "true"
	}
	lines := strings.Split(src, "\n")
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
	// Insert after top-level name: line if present, else at top.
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
