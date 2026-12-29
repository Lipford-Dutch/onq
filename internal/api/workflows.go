package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// WorkflowSummary is the common workflow listing for REST and MCP.
type WorkflowSummary struct {
	Slug    string `json:"slug"`
	File    string `json:"file"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Trigger string `json:"trigger"`
	Detail  string `json:"detail"`
	Steps   int    `json:"steps"`
	Valid   bool   `json:"valid"`
}

type workflowSummary struct {
	WorkflowSummary
	Errors []string                `json:"errors,omitempty"`
	Health *triggers.TriggerHealth `json:"health,omitempty"`
}

type workflowDetail struct {
	Slug string            `json:"slug"`
	File string            `json:"file"`
	Text string            `json:"text"`
	Hash string            `json:"hash"`
	Git  *wfiles.GitResult `json:"git,omitempty"` // a write with git_commit_on_save on
}

// GitOutcome is what git_commit_on_save did, for an answer: nil when it is
// off, so the answer leaves it out.
func GitOutcome(g wfiles.GitResult) *wfiles.GitResult {
	if g.Status == wfiles.GitDisabled {
		return nil
	}
	return &g
}

// SummarizeWorkflow includes the parsed fields of an invalid file when available.
// The caller filters by token and redacts the display fields before sending them.
func SummarizeWorkflow(svc *triggers.Service, l triggers.Loaded) WorkflowSummary {
	wf := l.Workflow
	if wf == nil {
		src, _ := os.ReadFile(filepath.Join(svc.Dir(), l.File))
		wf, _ = workflow.Parse(l.File, src, svc.Secrets())
	}
	summary := WorkflowSummary{
		Slug: workflow.Slug(l.File), File: l.File, Enabled: true,
		Valid: len(l.Invalid) == 0 && l.Workflow != nil,
	}
	if wf != nil {
		summary.Slug = wf.Slug
		summary.Enabled = wf.Enabled()
		summary.Name = wf.Name
		summary.Trigger = wf.Trigger.Kind
		summary.Detail = wf.Trigger.Detail()
		summary.Steps = len(wf.Steps)
	}
	return summary
}

func (h *Handler) handleListWorkflows(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	loaded := h.opts.Service.Loaded()
	red := h.redactor()
	out := make([]workflowSummary, 0, len(loaded))
	for _, l := range loaded {
		slug := workflow.Slug(l.File)
		if !p.AllowsWorkflow(slug) {
			continue
		}
		summary := SummarizeWorkflow(h.opts.Service, l)
		summary.Slug = slug
		summary.Name = red.String(summary.Name)
		summary.Detail = red.String(summary.Detail)
		var errs []string
		for _, e := range l.Invalid {
			errs = append(errs, red.String(e))
		}
		var th *triggers.TriggerHealth
		if !l.Health.LastPoll.IsZero() || l.Health.LastPollErr != "" || !l.Health.NextFire.IsZero() {
			cp := l.Health
			cp.LastPollErr = red.String(cp.LastPollErr)
			th = &cp
		}
		out = append(out, workflowSummary{
			WorkflowSummary: summary,
			Errors:          errs,
			Health:          th,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"workflows": out})
}

func (h *Handler) handleGetWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeWorkflowNotFound(w, slug)
		return
	}
	f, err := h.opts.Files.Read(slug)
	if err != nil {
		writeFileError(w, slug, err)
		return
	}
	red := h.redactor()
	w.Header().Set("ETag", fmt.Sprintf("%q", f.Hash))
	writeJSON(w, http.StatusOK, workflowDetail{
		Slug: f.Slug,
		File: f.File,
		Text: red.String(f.Text),
		Hash: f.Hash,
		Git:  GitOutcome(f.Git),
	})
}

func (h *Handler) handleCreateWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	var body struct {
		Slug string `json:"slug"`
		Text string `json:"text"`
	}
	if err := h.decodeBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON", err.Error(), nil)
		return
	}
	if !p.AllowsWorkflow(body.Slug) {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to modify workflow %q", p.Name, body.Slug), nil)
		return
	}
	if msg := RunTriggerOutside(p, body.Text); msg != "" {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", msg, nil)
		return
	}
	f, err := h.opts.Files.Create(r.Context(), body.Slug, body.Text)
	if err != nil {
		writeFileError(w, body.Slug, err)
		return
	}
	h.opts.Service.Scan()
	red := h.redactor()
	w.Header().Set("ETag", fmt.Sprintf("%q", f.Hash))
	writeJSON(w, http.StatusCreated, workflowDetail{
		Slug: f.Slug,
		File: f.File,
		Text: red.String(f.Text),
		Hash: f.Hash,
		Git:  GitOutcome(f.Git),
	})
}

func (h *Handler) handlePutWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeWorkflowNotFound(w, slug)
		return
	}
	var body struct {
		Text         string `json:"text"`
		ExpectedHash string `json:"expected_hash"`
	}
	if err := h.decodeBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON", err.Error(), nil)
		return
	}
	if msg := RunTriggerOutside(p, body.Text); msg != "" {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", msg, nil)
		return
	}
	expected := body.ExpectedHash
	if ifMatch := strings.TrimSpace(r.Header.Get("If-Match")); ifMatch == "*" && expected == "" {
		// "*" matches any current version: the workflow must exist.
		f, err := h.opts.Files.Read(slug)
		if errors.Is(err, wfiles.ErrNotFound) {
			writeProblem(w, http.StatusPreconditionFailed, "CONFLICT", "Workflow does not exist",
				fmt.Sprintf("If-Match: * needs workflow %q to exist; create it with POST /api/v1/workflows", slug), nil)
			return
		}
		if err != nil {
			writeFileError(w, slug, err)
			return
		}
		expected = f.Hash
	} else if ifMatch != "" && expected == "" {
		tags := etagList(ifMatch)
		expected = tags[0]
		if len(tags) > 1 {
			// A list matches when any of its tags is the current one.
			if f, err := h.opts.Files.Read(slug); err == nil && slices.Contains(tags, f.Hash) {
				expected = f.Hash
			}
		}
	}
	f, err := h.opts.Files.Save(r.Context(), slug, body.Text, expected)
	if err != nil {
		writeFileError(w, slug, err)
		return
	}
	h.opts.Service.Scan()
	red := h.redactor()
	w.Header().Set("ETag", fmt.Sprintf("%q", f.Hash))
	writeJSON(w, http.StatusOK, workflowDetail{
		Slug: f.Slug,
		File: f.File,
		Text: red.String(f.Text),
		Hash: f.Hash,
		Git:  GitOutcome(f.Git),
	})
}

func (h *Handler) handleDeleteWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeWorkflowNotFound(w, slug)
		return
	}
	g, err := h.opts.Files.DeleteResult(r.Context(), slug)
	if err != nil {
		writeFileError(w, slug, err)
		return
	}
	h.opts.Service.Scan()
	answer := map[string]any{"slug": slug, "deleted": true}
	if git := GitOutcome(g); git != nil {
		answer["git"] = git
	}
	writeJSON(w, http.StatusOK, answer)
}

func (h *Handler) handleValidateWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	var body struct {
		Slug   string `json:"slug"`
		Text   string `json:"text"`
		Online bool   `json:"online"`
	}
	if err := h.decodeBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON", err.Error(), nil)
		return
	}
	if slug == "" {
		slug = body.Slug
	}
	if body.Online && !p.HasScope(OnlineScope) {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", LacksScope(p, OnlineScope, WhyOnlineNeedRun), nil)
		return
	}
	text := body.Text
	if text == "" && slug != "" {
		if !p.AllowsWorkflow(slug) {
			writeWorkflowNotFound(w, slug)
			return
		}
		f, err := h.opts.Files.Read(slug)
		if err != nil {
			writeFileError(w, slug, err)
			return
		}
		text = f.Text
	}
	v, err := h.opts.Files.ValidateOnline(r.Context(), slug, text, body.Online)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Validation error", h.redactor().String(err.Error()), nil)
		return
	}
	red := h.redactor()
	for i := range v.Messages {
		v.Messages[i] = red.String(v.Messages[i])
	}
	for i := range v.Errors {
		v.Errors[i].Message = red.String(v.Errors[i].Message)
	}
	writeJSON(w, http.StatusOK, v)
}

func (h *Handler) handlePauseWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	h.setWorkflowEnabled(w, r, p, false)
}

func (h *Handler) handleResumeWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	h.setWorkflowEnabled(w, r, p, true)
}

func (h *Handler) setWorkflowEnabled(w http.ResponseWriter, r *http.Request, p tokens.Principal, enable bool) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeWorkflowNotFound(w, slug)
		return
	}
	f, err := h.opts.Files.Read(slug)
	if err != nil {
		writeFileError(w, slug, err)
		return
	}
	updated := wfiles.SetEnabled(f.Text, enable)
	saved, err := h.opts.Files.Save(r.Context(), slug, updated, f.Hash)
	if err != nil {
		writeFileError(w, slug, err)
		return
	}
	h.opts.Service.Scan()
	w.Header().Set("ETag", fmt.Sprintf("%q", saved.Hash))
	answer := map[string]any{
		"slug":    saved.Slug,
		"enabled": enable,
		"hash":    saved.Hash,
	}
	if git := GitOutcome(saved.Git); git != nil {
		answer["git"] = git
	}
	writeJSON(w, http.StatusOK, answer)
}

func (h *Handler) handleDryRunWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeWorkflowNotFound(w, slug)
		return
	}
	var body struct {
		Payload any `json:"payload"`
	}
	if err := h.decodeBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON", err.Error(), nil)
		return
	}
	payload, err := normalizePayload(body.Payload)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_PAYLOAD", "Invalid payload", err.Error(), nil)
		return
	}

	var target *workflow.Workflow
	for _, l := range h.opts.Service.Loaded() {
		if workflow.Slug(l.File) == slug {
			if l.Workflow == nil {
				writeProblem(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Workflow is invalid", strings.Join(l.Invalid, "\n"), l.Invalid)
				return
			}
			target = l.Workflow
			break
		}
	}
	if target == nil {
		writeWorkflowNotFound(w, slug)
		return
	}

	res := engine.DryRun(r.Context(), target, payload, engine.DryRunOptions{
		Secrets:  h.opts.Service.Secrets(),
		Redactor: h.redactor(),
	})
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleRunWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeWorkflowNotFound(w, slug)
		return
	}
	var body struct {
		Payload       any  `json:"payload"`
		Wait          bool `json:"wait"`
		WaitTimeoutMS int  `json:"wait_timeout_ms"`
	}
	if err := h.decodeBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON", err.Error(), nil)
		return
	}
	payload, err := normalizePayload(body.Payload)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_PAYLOAD", "Invalid payload", err.Error(), nil)
		return
	}

	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	idemScope, idemFP := RunIdempotency(slug, p, payload)
	claim, answered := h.claimIdempotency(w, r, idemScope, idemKey, idemFP, map[string]any{"workflow": slug}, body.Wait, body.WaitTimeoutMS)
	if answered {
		return
	}
	defer claim.Release()

	var target *workflow.Workflow
	for _, l := range h.opts.Service.Loaded() {
		if workflow.Slug(l.File) == slug {
			if l.Workflow == nil {
				writeProblem(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Workflow is invalid", strings.Join(l.Invalid, "\n"), l.Invalid)
				return
			}
			target = l.Workflow
			break
		}
	}
	if target == nil {
		writeWorkflowNotFound(w, slug)
		return
	}

	fired, err := h.opts.Service.Runner().FireMeta(target, store.Meta{
		Trigger: TriggerAPI,
		FiredBy: p.FiredBy(),
	}, payload)
	if err != nil {
		if errors.Is(err, triggers.ErrStopping) {
			writeProblem(w, http.StatusServiceUnavailable, "STOPPING", "Server is stopping", err.Error(), nil)
			return
		}
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to start run", err.Error(), nil)
		return
	}
	claim.Started(fired.ID)

	resp := map[string]any{
		"run_id":   fired.ID,
		"workflow": slug,
		"status":   fired.Status,
	}
	status := h.answerRun(w, r, resp, fired.ID, body.Wait, body.WaitTimeoutMS)
	finishIdempotency(claim, status, resp)
	writeJSON(w, status, resp)
}

func normalizePayload(v any) (any, error) {
	if v == nil {
		return map[string]any{}, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return steps.DecodeJSON(bytes.NewReader(b))
}

func writeFileError(w http.ResponseWriter, slug string, err error) {
	var inv *wfiles.InvalidError
	switch {
	case errors.As(err, &inv):
		writeProblem(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Workflow validation failed", inv.Error(), inv.Errors)
	case errors.Is(err, wfiles.ErrNotFound):
		writeWorkflowNotFound(w, slug)
	case errors.Is(err, wfiles.ErrExists):
		writeProblem(w, http.StatusConflict, "ALREADY_EXISTS", "Workflow already exists", fmt.Sprintf("workflow %q already exists", slug), nil)
	case errors.Is(err, wfiles.ErrConflict):
		writeProblem(w, http.StatusPreconditionFailed, "CONFLICT", "Workflow changed on disk", fmt.Sprintf("workflow %q changed on disk since it was read", slug), nil)
	case errors.Is(err, wfiles.ErrInvalidSlug):
		writeProblem(w, http.StatusBadRequest, "INVALID_SLUG", "Invalid workflow slug", err.Error(), nil)
	case errors.Is(err, wfiles.ErrSymlink):
		writeProblem(w, http.StatusConflict, "SYMLINK_REFUSED", "Symlink refused", err.Error(), nil)
	default:
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Internal error", err.Error(), nil)
	}
}

// writeWorkflowNotFound answers 404 for slug: for a workflow that does not
// exist, and in the same words for one the token may not see.
func writeWorkflowNotFound(w http.ResponseWriter, slug string) {
	writeProblem(w, http.StatusNotFound, "NOT_FOUND", "Workflow not found", fmt.Sprintf("no workflow %q", slug), nil)
}

// etagList splits an If-Match value into its tags, without quotes. A weak
// tag (W/"...") keeps its W/, so it never matches: If-Match compares
// strongly (RFC 9110).
func etagList(v string) []string {
	var tags []string
	for _, t := range strings.Split(v, ",") {
		t = strings.TrimSpace(t)
		weak := strings.HasPrefix(t, "W/")
		if t = strings.Trim(strings.TrimPrefix(t, "W/"), "\""); t != "" {
			if weak {
				t = "W/" + t
			}
			tags = append(tags, t)
		}
	}
	if len(tags) == 0 {
		return []string{strings.TrimSpace(v)}
	}
	return tags
}
