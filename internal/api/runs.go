package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

type runSummary struct {
	ID           int64   `json:"id"`
	Workflow     string  `json:"workflow"`
	WorkflowHash string  `json:"workflow_hash,omitempty"`
	Trigger      string  `json:"trigger"`
	Status       string  `json:"status"`
	Started      string  `json:"started"`
	Finished     *string `json:"finished"`
	DurationMS   *int64  `json:"duration_ms"`
	Error        string  `json:"error"`
	RerunOf      *int64  `json:"rerun_of"`
	FiredBy      string  `json:"fired_by,omitempty"`
}

type attemptSummary struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Attempt    int    `json:"attempt"`
	Attempts   int    `json:"attempts"`
	Stopped    bool   `json:"stopped"`
	Started    string `json:"started"`
	DurationMS int64  `json:"duration_ms"`
	Input      any    `json:"input,omitempty"`
	Output     any    `json:"output,omitempty"`
	Error      string `json:"error"`
}

type runDetail struct {
	runSummary
	WorkflowYAML string           `json:"workflow_yaml,omitempty"`
	Payload      any              `json:"payload,omitempty"`
	Steps        []attemptSummary `json:"steps"`
}

func (h *Handler) handleListRuns(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	q := r.URL.Query()
	wf := q.Get("workflow")
	if wf != "" && !p.AllowsWorkflow(wf) {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to access workflow %q", p.Name, wf), nil)
		return
	}
	status := q.Get("status")
	if status != "" && !validRunStatus(status) {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid status",
			fmt.Sprintf("unknown status %q; use queued, running, ok, failed or skipped", status), nil)
		return
	}
	cursorRaw := q.Get("cursor")
	if cursorRaw == "" {
		cursorRaw = q.Get("before")
	}
	before, err := parseCursorInt64(cursorRaw)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid cursor", err.Error(), nil)
		return
	}
	after, err := parseCursorInt64(q.Get("after"))
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid after cursor", err.Error(), nil)
		return
	}
	from, err := store.ParseFrom(q.Get("from"))
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid from date", err.Error(), nil)
		return
	}
	to, toExclusive, err := store.ParseTo(q.Get("to"))
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid to date", err.Error(), nil)
		return
	}
	limit := parseLimit(r, 20, 100)
	runs, err := h.opts.DB.List(store.Filter{
		Workflow:    wf,
		Status:      status,
		FiredBy:     q.Get("fired_by"),
		Query:       q.Get("q"),
		From:        from,
		To:          to,
		ToExclusive: toExclusive,
		Before:      before,
		After:       after,
		Limit:       limit + 1,
		Workflows:   p.WorkflowFilter(),
	})
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to list runs", err.Error(), nil)
		return
	}
	red := h.redactor()
	filtered := make([]runSummary, 0, min(len(runs), limit))
	hasMore := false
	for _, run := range runs {
		if len(filtered) == limit {
			hasMore = true
			break
		}
		filtered = append(filtered, formatRunSummary(run, red))
	}
	var nextCursor string
	if hasMore && len(filtered) > 0 {
		nextCursor = strconv.FormatInt(filtered[len(filtered)-1].ID, 10)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runs":        filtered,
		"next_cursor": nextCursor,
		"has_more":    hasMore,
	})
}

func (h *Handler) handleGetRun(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid run id", "run id must be a positive integer", nil)
		return
	}
	run, err := h.opts.DB.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		writeRunNotFound(w, id)
		return
	}
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to read run", err.Error(), nil)
		return
	}
	if !p.AllowsWorkflow(run.Workflow) {
		writeRunNotFound(w, id)
		return
	}
	includeIO := true
	if raw := r.URL.Query().Get("include_io"); raw != "" {
		if b, err := strconv.ParseBool(raw); err == nil {
			includeIO = b
		}
	}
	writeJSON(w, http.StatusOK, formatRunDetail(run, h.redactor(), includeIO))
}

func (h *Handler) handleRerun(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid run id", "run id must be a positive integer", nil)
		return
	}
	old, err := h.opts.DB.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		writeRunNotFound(w, id)
		return
	}
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to read run", err.Error(), nil)
		return
	}
	if !p.AllowsWorkflow(old.Workflow) {
		writeRunNotFound(w, id)
		return
	}
	var body struct {
		From          string          `json:"from_step"`
		All           bool            `json:"all"`
		Payload       json.RawMessage `json:"payload"`
		Wait          bool            `json:"wait"`
		WaitTimeoutMS int             `json:"wait_timeout_ms"`
	}
	if err := h.decodeBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON", err.Error(), nil)
		return
	}

	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	idemScope := fmt.Sprintf("rerun:%d", id)
	if body.All && body.From != "" {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Conflicting options", "choose all or from_step", nil)
		return
	}
	if body.Payload != nil {
		old.Payload, err = steps.DecodeJSON(bytes.NewReader(body.Payload))
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "INVALID_JSON", "Invalid payload", err.Error(), nil)
			return
		}
	}
	idemFP := store.Fingerprint(idemScope, map[string]any{"run_id": id, "from_step": body.From, "all": body.All, "payload": body.Payload})
	claim, answered := h.claimIdempotency(w, r, idemScope, idemKey, idemFP, map[string]any{"workflow": old.Workflow, "rerun_of": old.ID}, body.Wait, body.WaitTimeoutMS)
	if answered {
		return
	}
	defer claim.release()

	var target *workflow.Workflow
	for _, l := range h.opts.Service.Loaded() {
		if workflow.Slug(l.File) == old.Workflow {
			if l.Workflow == nil {
				writeProblem(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Workflow is invalid", strings.Join(l.Invalid, "\n"), l.Invalid)
				return
			}
			target = l.Workflow
			break
		}
	}
	if target == nil {
		writeWorkflowNotFound(w, old.Workflow)
		return
	}

	meta := old.Rerun(body.From, body.All)
	meta.Trigger, meta.FiredBy = TriggerAPI, p.FiredBy()
	if err := engine.ValidateResume(target, meta.FromStep, meta.Prior); err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Cannot resume", err.Error(), nil)
		return
	}
	fired, err := h.opts.Service.Runner().FireMeta(target, meta, old.Payload)
	if err != nil {
		if errors.Is(err, triggers.ErrStopping) {
			writeProblem(w, http.StatusServiceUnavailable, "STOPPING", "Server is stopping", err.Error(), nil)
			return
		}
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to start rerun", err.Error(), nil)
		return
	}
	claim.started(fired.ID)

	resp := map[string]any{
		"run_id":   fired.ID,
		"workflow": old.Workflow,
		"status":   fired.Status,
		"rerun_of": old.ID,
	}
	status := h.answerRun(w, r, resp, fired.ID, body.Wait, body.WaitTimeoutMS)
	claim.finish(status, resp)
	writeJSON(w, status, resp)
}

func (h *Handler) handleCancelRun(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid run id", "run id must be a positive integer", nil)
		return
	}
	run, err := h.opts.DB.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		writeRunNotFound(w, id)
		return
	}
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to read run", err.Error(), nil)
		return
	}
	if !p.AllowsWorkflow(run.Workflow) {
		writeRunNotFound(w, id)
		return
	}
	cancelled := h.opts.Service.Runner().Cancel(id)
	writeJSON(w, http.StatusOK, map[string]any{
		"run_id":    id,
		"cancelled": cancelled,
	})
}

func (h *Handler) waitForRun(ctx context.Context, runID int64, timeoutMS int) (*store.Run, bool) {
	timeout := 30 * time.Second
	if timeoutMS > 0 {
		timeout = min(time.Duration(timeoutMS)*time.Millisecond, 5*time.Minute)
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ch, unsub := h.opts.DB.SubscribeEvents()
	defer unsub()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		run, err := h.opts.DB.Get(runID)
		if err == nil && run.Status != out.Running && run.Status != out.Queued {
			return run, true
		}
		select {
		case <-ctx.Done():
			return run, false
		case <-h.stopping:
			return run, false
		case <-deadline.C:
			return run, false
		case <-ch:
		case <-ticker.C:
		}
	}
}

func validRunStatus(s string) bool {
	switch s {
	case out.Queued, out.Running, out.OK, out.Failed, out.Skipped:
		return true
	}
	return false
}

func utcTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func formatRunSummary(r store.Run, red *secrets.Redactor) runSummary {
	errText := r.Error
	if red != nil {
		errText = red.String(errText)
	}
	s := runSummary{
		ID:           r.ID,
		Workflow:     r.Workflow,
		WorkflowHash: r.WorkflowHash,
		Trigger:      r.Trigger,
		Status:       r.Status,
		Started:      utcTime(r.Started),
		Error:        errText,
		FiredBy:      r.FiredBy,
	}
	if !r.Finished.IsZero() {
		f, ms := utcTime(r.Finished), r.Finished.Sub(r.Started).Milliseconds()
		s.Finished, s.DurationMS = &f, &ms
	}
	if r.RerunOf != 0 {
		s.RerunOf = &r.RerunOf
	}
	return s
}

func formatRunDetail(run *store.Run, red *secrets.Redactor, includeIO bool) runDetail {
	wfYAML := run.WorkflowYAML
	if red != nil && wfYAML != "" {
		wfYAML = red.String(wfYAML)
	}
	d := runDetail{
		runSummary:   formatRunSummary(*run, red),
		WorkflowYAML: wfYAML,
		Steps:        make([]attemptSummary, 0, len(run.Steps)),
	}
	if includeIO {
		payload := run.Payload
		if red != nil {
			payload = red.Value(payload)
		}
		d.Payload = payload
	}
	for _, a := range run.Steps {
		errText := a.Error
		if red != nil {
			errText = red.String(errText)
		}
		as := attemptSummary{
			Name:       a.Name,
			Kind:       a.Kind,
			Status:     a.Status,
			Attempt:    a.Attempt,
			Attempts:   a.Attempts,
			Stopped:    a.Stopped,
			Started:    utcTime(a.Started),
			DurationMS: a.Duration.Milliseconds(),
			Error:      errText,
		}
		if includeIO {
			inVal, outVal := a.Input, a.Output
			if red != nil {
				inVal = red.Value(inVal)
				outVal = red.Value(outVal)
			}
			as.Input, as.Output = inVal, outVal
		}
		d.Steps = append(d.Steps, as)
	}
	return d
}

// idemClaim is an Idempotency-Key this request holds while it fires a run.
// A nil claim (no key, or no store) does nothing.
type idemClaim struct {
	db         *store.DB
	scope, key string
	fp         string
	now        time.Time
	fired      bool
}

// claimIdempotency reserves key for this request before its run is fired,
// so two requests with one key start one run. When another request holds
// the key it answers here, and answered is true: the stored answer for a
// finished request, a conflict for a different request, or, while the
// first is still going, the same run (waited on when wait is set). base is
// the answer's fields other than run_id and status.
func (h *Handler) claimIdempotency(w http.ResponseWriter, r *http.Request, scope, key, fp string, base map[string]any, wait bool, waitMS int) (claim *idemClaim, answered bool) {
	if key == "" || h.opts.DB == nil {
		return nil, false
	}
	deadline := time.Now().Add(idemStartWait)
	for {
		rec, err := h.opts.DB.ReserveIdempotency(scope, key, fp, h.opts.Now())
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Idempotency lookup failed", err.Error(), nil)
			return nil, true
		}
		if rec == nil {
			return &idemClaim{db: h.opts.DB, scope: scope, key: key, fp: fp, now: h.opts.Now()}, false
		}
		if rec.Fingerprint != fp {
			writeProblem(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency key conflict",
				"Idempotency-Key was already used with a different request", nil)
			return nil, true
		}
		w.Header().Set("Idempotency-Replayed", "true")
		if rec.Status != store.IdempotencyPending {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rec.Status)
			_, _ = w.Write([]byte(rec.Response))
			return nil, true
		}
		if id := rec.PendingRunID(); id > 0 {
			resp := map[string]any{"run_id": id}
			for k, v := range base {
				resp[k] = v
			}
			if run, err := h.opts.DB.Get(id); err == nil {
				resp["status"] = run.Status
			}
			status := h.answerRun(w, r, resp, id, wait, waitMS)
			writeJSON(w, status, resp)
			return nil, true
		}
		if time.Now().After(deadline) {
			w.Header().Del("Idempotency-Replayed")
			writeProblem(w, http.StatusConflict, "IDEMPOTENCY_IN_PROGRESS", "Request in progress",
				"a request with this Idempotency-Key is still starting its run; try again in a moment", nil)
			return nil, true
		}
		select {
		case <-r.Context().Done():
			return nil, true
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// idemStartWait is how long a second request with a key waits for the
// first to fire its run.
const idemStartWait = 5 * time.Second

// started records the run the claim's request fired.
func (c *idemClaim) started(runID int64) {
	if c == nil {
		return
	}
	c.fired = true
	_ = c.db.PendingIdempotency(c.scope, c.key, runID)
}

// finish stores the answer, for a retry with the key to replay.
func (c *idemClaim) finish(status int, resp map[string]any) {
	if c == nil {
		return
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_ = c.db.PutIdempotency(store.IdempotencyRecord{
		Scope: c.scope, Key: c.key, Fingerprint: c.fp,
		Status: status, Response: string(b), CreatedAt: c.now,
	})
}

// release frees the key when the request fired no run, so a retry may.
func (c *idemClaim) release() {
	if c == nil || c.fired {
		return
	}
	_ = c.db.ReleaseIdempotency(c.scope, c.key)
}

// answerRun fills resp for a run fired by the API: with wait, it waits for
// the run to end (or the wait to run out, or serve to stop) and adds the
// outcome. It returns the HTTP status: 200 for an ended run, 202 otherwise.
func (h *Handler) answerRun(w http.ResponseWriter, r *http.Request, resp map[string]any, runID int64, wait bool, waitMS int) int {
	if !wait {
		return http.StatusAccepted
	}
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Time{})
	}
	run, completed := h.waitForRun(r.Context(), runID, waitMS)
	if run == nil {
		return http.StatusAccepted
	}
	red := h.redactor()
	resp["status"] = run.Status
	resp["error"] = red.String(run.Error)
	resp["completed"] = completed
	if completed {
		resp["run"] = formatRunDetail(run, red, true)
		return http.StatusOK
	}
	return http.StatusAccepted
}

// writeRunNotFound answers 404 for run id: for a run that does not exist,
// and in the same words for one of a workflow the token may not see.
func writeRunNotFound(w http.ResponseWriter, id int64) {
	writeProblem(w, http.StatusNotFound, "NOT_FOUND", "Run not found", fmt.Sprintf("no run %d", id), nil)
}
