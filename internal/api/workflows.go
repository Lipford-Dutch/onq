package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

type workflowSummary struct {
	Slug    string                  `json:"slug"`
	File    string                  `json:"file"`
	Name    string                  `json:"name"`
	Enabled bool                    `json:"enabled"`
	Trigger string                  `json:"trigger"`
	Detail  string                  `json:"detail"`
	Steps   int                     `json:"steps"`
	Valid   bool                    `json:"valid"`
	Errors  []string                `json:"errors,omitempty"`
	Health  *triggers.TriggerHealth `json:"health,omitempty"`
}

type workflowDetail struct {
	Slug string `json:"slug"`
	File string `json:"file"`
	Text string `json:"text"`
	Hash string `json:"hash"`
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
		wf := l.Workflow
		if wf == nil {
			src, _ := os.ReadFile(filepath.Join(h.opts.Service.Dir(), l.File))
			wf, _ = workflow.Parse(l.File, src, h.opts.Service.Secrets())
		}
		enabled := true
		name, trig, detail, nsteps := "", "", "", 0
		if wf != nil {
			enabled = wf.Enabled()
			name = red.String(wf.Name)
			trig = wf.Trigger.Kind
			detail = red.String(wf.Trigger.Detail())
			nsteps = len(wf.Steps)
		}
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
			Slug:    slug,
			File:    l.File,
			Name:    name,
			Enabled: enabled,
			Trigger: trig,
			Detail:  detail,
			Steps:   nsteps,
			Valid:   len(l.Invalid) == 0 && l.Workflow != nil,
			Errors:  errs,
			Health:  th,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"workflows": out})
}

func (h *Handler) handleGetWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to access workflow %q", p.Name, slug), nil)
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
	})
}

func (h *Handler) handlePutWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to modify workflow %q", p.Name, slug), nil)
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
	expected := body.ExpectedHash
	if ifMatch := strings.TrimSpace(r.Header.Get("If-Match")); ifMatch != "" && expected == "" {
		expected = strings.Trim(ifMatch, "\"")
		expected = strings.TrimPrefix(expected, "W/")
		expected = strings.Trim(expected, "\"")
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
	})
}

func (h *Handler) handleDeleteWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to delete workflow %q", p.Name, slug), nil)
		return
	}
	if err := h.opts.Files.DeleteContext(r.Context(), slug); err != nil {
		writeFileError(w, slug, err)
		return
	}
	h.opts.Service.Scan()
	writeJSON(w, http.StatusOK, map[string]any{"slug": slug, "deleted": true})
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
	text := body.Text
	if text == "" && slug != "" {
		if !p.AllowsWorkflow(slug) {
			writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to access workflow %q", p.Name, slug), nil)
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
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to modify workflow %q", p.Name, slug), nil)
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
	writeJSON(w, http.StatusOK, map[string]any{
		"slug":    saved.Slug,
		"enabled": enable,
		"hash":    saved.Hash,
	})
}

func (h *Handler) handleDryRunWorkflow(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	slug := r.PathValue("slug")
	if !p.AllowsWorkflow(slug) {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to access workflow %q", p.Name, slug), nil)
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
		writeProblem(w, http.StatusNotFound, "NOT_FOUND", "Workflow not found", fmt.Sprintf("no workflow %q", slug), nil)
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
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to run workflow %q", p.Name, slug), nil)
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
	idemScope := "run:" + slug
	idemFP := store.Fingerprint(idemScope, map[string]any{"payload": payload})
	if idemKey != "" && h.opts.DB != nil {
		rec, err := h.opts.DB.GetIdempotency(idemScope, idemKey, h.opts.Now())
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Idempotency lookup failed", err.Error(), nil)
			return
		}
		if rec != nil {
			if rec.Fingerprint != idemFP {
				writeProblem(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency key conflict",
					"Idempotency-Key was already used with a different request payload", nil)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Idempotency-Replayed", "true")
			w.WriteHeader(rec.Status)
			_, _ = w.Write([]byte(rec.Response))
			return
		}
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
		writeProblem(w, http.StatusNotFound, "NOT_FOUND", "Workflow not found", fmt.Sprintf("no workflow %q", slug), nil)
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

	status := http.StatusAccepted
	resp := map[string]any{
		"run_id":   fired.ID,
		"workflow": slug,
		"status":   fired.Status,
	}
	if body.Wait {
		if rc := http.NewResponseController(w); rc != nil {
			_ = rc.SetWriteDeadline(time.Time{})
		}
		run, completed := h.waitForRun(r.Context(), fired.ID, body.WaitTimeoutMS)
		if run != nil {
			red := h.redactor()
			resp["status"] = run.Status
			resp["error"] = red.String(run.Error)
			resp["completed"] = completed
			if completed {
				status = http.StatusOK
				resp["run"] = formatRunDetail(run, red, true)
			}
		}
	}

	if idemKey != "" && h.opts.DB != nil {
		if b, err := json.Marshal(resp); err == nil {
			_ = h.opts.DB.PutIdempotency(store.IdempotencyRecord{
				Scope:       idemScope,
				Key:         idemKey,
				Fingerprint: idemFP,
				Status:      status,
				Response:    string(b),
				CreatedAt:   h.opts.Now(),
			})
		}
	}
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
		writeProblem(w, http.StatusNotFound, "NOT_FOUND", "Workflow not found", fmt.Sprintf("no workflow %q", slug), nil)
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
