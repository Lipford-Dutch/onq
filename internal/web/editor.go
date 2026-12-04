package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

// newWorkflowSample is the starter YAML shown on GET /workflows/new, matching
// the sample `onq init` writes.
const newWorkflowSample = `# A sample workflow. Run it by hand: onq run hello
# Every key is described in docs/FORMAT.md.
name: Hello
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
`

type editorPage struct {
	base
	Create        bool
	Slug          string
	Path          string
	Dir           string
	Text          string // unredacted file text as on disk or as typed
	Hash          string
	FormatDocsURL string
	SlugError     string
	ValidMessage  string
	Errors        []string
	Conflict      bool
	ConflictNote  string
	DiskText      string // unredacted current text on disk on a stale-file conflict
}

type deletePage struct {
	base
	Slug string
	Name string
	Path string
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

// workflowNew is GET /workflows/new: form to create a new workflow.
func (s *server) workflowNew(w http.ResponseWriter, r *http.Request) {
	if s.requireEditor(w, r) == nil {
		return
	}
	p := editorPage{
		base:          s.base(w, r, "workflows"),
		Create:        true,
		Dir:           s.clean(s.Workflows.Dir()),
		Text:          newWorkflowSample,
		FormatDocsURL: s.formatDocsURL(),
	}
	s.page(w, http.StatusOK, "editor", p)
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

	p := editorPage{
		base:          s.base(w, r, "workflows"),
		Create:        true,
		Slug:          s.clean(slug),
		Dir:           s.clean(s.Workflows.Dir()),
		Text:          strings.ToValidUTF8(text, ""),
		FormatDocsURL: s.formatDocsURL(),
	}

	var slugErr string
	if slug == "new" {
		slugErr = `"new" is reserved; choose another name.`
	} else if err := wfiles.ValidSlug(slug); err != nil {
		slugErr = slugErrorText(slug, err)
	}

	if action == "check" {
		if slugErr == "" {
			if _, err := ed.Read(slug); err == nil {
				slugErr = fmt.Sprintf("A workflow named %q already exists (%s.yaml).", slug, slug)
			}
		}
		v, err := ed.Validate(r.Context(), slug, text)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if slugErr == "" && v.OK {
			p.ValidMessage = s.clean(fmt.Sprintf("Valid: %s.yaml has no errors.", slug))
			s.page(w, http.StatusOK, "editor", p)
			return
		}
		p.SlugError = s.clean(slugErr)
		p.Errors = s.cleanSlice(v.Messages)
		s.page(w, http.StatusUnprocessableEntity, "editor", p)
		return
	}

	if slugErr != "" {
		p.SlugError = s.clean(slugErr)
		if v, err := ed.Validate(r.Context(), slug, text); err == nil && !v.OK {
			p.Errors = s.cleanSlice(v.Messages)
		}
		s.page(w, http.StatusUnprocessableEntity, "editor", p)
		return
	}

	_, err := ed.Create(r.Context(), slug, text)
	var inv *wfiles.InvalidError
	switch {
	case errors.Is(err, wfiles.ErrExists):
		p.SlugError = s.clean(fmt.Sprintf("A workflow named %q already exists (%s.yaml).", slug, slug))
		s.page(w, http.StatusUnprocessableEntity, "editor", p)
	case errors.Is(err, wfiles.ErrInvalidSlug):
		p.SlugError = s.clean(slugErrorText(slug, err))
		s.page(w, http.StatusUnprocessableEntity, "editor", p)
	case errors.As(err, &inv):
		p.Errors = s.cleanSlice(inv.Messages())
		s.page(w, http.StatusUnprocessableEntity, "editor", p)
	case err != nil:
		s.serverError(w, r, err)
	default:
		http.Redirect(w, r, "/workflows/"+url.PathEscape(slug), http.StatusSeeOther)
	}
}

// workflowEdit is GET /workflows/{slug}/edit: open an existing workflow file
// for editing (even if the file on disk is currently invalid).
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
	p := editorPage{
		base:          s.base(w, r, "workflows"),
		Slug:          s.clean(f.Slug),
		Path:          s.clean(f.Path),
		Text:          strings.ToValidUTF8(f.Text, ""),
		Hash:          f.Hash,
		FormatDocsURL: s.formatDocsURL(),
	}
	if v, err := ed.Validate(r.Context(), f.Slug, f.Text); err == nil && !v.OK {
		p.Errors = s.cleanSlice(v.Messages)
	}
	s.page(w, http.StatusOK, "editor", p)
}

// workflowSave is POST /workflows/{slug}/edit: check or save changes.
func (s *server) workflowSave(w http.ResponseWriter, r *http.Request) {
	ed := s.requireEditor(w, r)
	if ed == nil {
		return
	}
	slug := r.PathValue("slug")
	if err := wfiles.SafeSlug(slug); err != nil {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q.", slug), nil)
		return
	}
	text := normalizeNewlines(r.PostFormValue("text"))
	hash := r.PostFormValue("hash")
	action := r.PostFormValue("action")

	cur, readErr := ed.Read(slug)
	path := ""
	if readErr == nil {
		path = cur.Path
	}

	p := editorPage{
		base:          s.base(w, r, "workflows"),
		Slug:          s.clean(slug),
		Path:          s.clean(path),
		Text:          strings.ToValidUTF8(text, ""),
		Hash:          hash,
		FormatDocsURL: s.formatDocsURL(),
	}

	if action == "check" {
		if errors.Is(readErr, wfiles.ErrNotFound) {
			s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
			return
		}
		if readErr != nil {
			s.serverError(w, r, readErr)
			return
		}
		v, err := ed.Validate(r.Context(), slug, text)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if v.OK {
			p.ValidMessage = s.clean(fmt.Sprintf("Valid: %s.yaml has no errors.", slug))
			s.page(w, http.StatusOK, "editor", p)
			return
		}
		p.Errors = s.cleanSlice(v.Messages)
		s.page(w, http.StatusUnprocessableEntity, "editor", p)
		return
	}

	_, err := ed.Save(r.Context(), slug, text, hash)
	var inv *wfiles.InvalidError
	switch {
	case errors.Is(err, wfiles.ErrConflict):
		disk, diskErr := ed.Read(slug)
		p.Conflict = true
		if errors.Is(diskErr, wfiles.ErrNotFound) {
			p.ConflictNote = "This file was removed on disk since you opened it. Nothing was written. Click Save again to write it back."
			p.Hash = ""
		} else if diskErr != nil {
			s.serverError(w, r, diskErr)
			return
		} else {
			p.Path = s.clean(disk.Path)
			p.Hash = disk.Hash
			p.DiskText = strings.ToValidUTF8(disk.Text, "")
			p.ConflictNote = "This file changed on disk since you opened it. Nothing was written. Compare your text with the file on disk below; clicking Save again will overwrite it."
		}
		s.page(w, http.StatusConflict, "editor", p)
	case errors.As(err, &inv):
		p.Errors = s.cleanSlice(inv.Messages())
		s.page(w, http.StatusUnprocessableEntity, "editor", p)
	case errors.Is(err, wfiles.ErrNotFound), errors.Is(err, wfiles.ErrInvalidSlug):
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
	case err != nil:
		s.serverError(w, r, err)
	default:
		http.Redirect(w, r, "/workflows/"+url.PathEscape(slug), http.StatusSeeOther)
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
	err := ed.Delete(slug)
	switch {
	case errors.Is(err, wfiles.ErrNotFound), errors.Is(err, wfiles.ErrInvalidSlug):
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("There is no workflow %q. Each workflow is a .yaml file in %s.", slug, s.Workflows.Dir()), nil)
	case err != nil:
		s.serverError(w, r, err)
	default:
		http.Redirect(w, r, "/", http.StatusSeeOther)
	}
}
