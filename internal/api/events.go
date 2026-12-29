package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

func (h *Handler) handleEvents(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	q := r.URL.Query()
	afterRaw := q.Get("after")
	if afterRaw == "" {
		afterRaw = r.Header.Get("Last-Event-ID")
	}
	after, err := parseCursorInt64(afterRaw)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid after cursor", err.Error(), nil)
		return
	}
	wf := q.Get("workflow")
	if wf != "" && !p.AllowsWorkflow(wf) {
		writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden", fmt.Sprintf("token %q is not allowed to access workflow %q", p.Name, wf), nil)
		return
	}
	// tail=N is the newest N events: the page after the cursor that they
	// follow, in the usual ascending order. has_more then says whether
	// older events exist.
	limit, ok := parseLimit(w, r, 100, store.MaxEventsPage)
	if !ok {
		return
	}
	tail := false
	if raw := q.Get("tail"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > store.MaxEventsPage {
			writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid tail", fmt.Sprintf("tail %q must be a number from 1 to %d", raw, store.MaxEventsPage), nil)
			return
		}
		if afterRaw != "" {
			writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Conflicting options", "choose after (or Last-Event-ID) or tail", nil)
			return
		}
		if wantsSSE(r) {
			writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Conflicting options", "tail does not apply to a stream; read the tail, then stream with after=<next_cursor>", nil)
			return
		}
		limit, tail = n, true
		after, err = h.opts.DB.TailCursor(store.EventFilter{Workflow: wf, Workflows: p.WorkflowFilter()}, limit)
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to list events", err.Error(), nil)
			return
		}
	}

	if wantsSSE(r) {
		h.streamEventsSSE(w, r, p, after, wf)
		return
	}

	events, err := h.opts.DB.ListEvents(store.EventFilter{
		After:     after,
		Workflow:  wf,
		Limit:     limit + 1,
		Workflows: p.WorkflowFilter(),
	})
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to list events", err.Error(), nil)
		return
	}
	red := h.redactor()
	filtered := make([]store.Event, 0, min(len(events), limit))
	hasMore := false
	for _, ev := range events {
		if len(filtered) == limit {
			hasMore = true
			break
		}
		ev.Data = red.Value(ev.Data)
		filtered = append(filtered, ev)
	}
	// The cursor never goes back: with nothing new it stays where it was.
	nextCursor := ""
	if len(filtered) > 0 {
		nextCursor = strconv.FormatInt(filtered[len(filtered)-1].Seq, 10)
	} else if after > 0 {
		nextCursor = strconv.FormatInt(after, 10)
	}
	answer := map[string]any{
		"events":      filtered,
		"next_cursor": nextCursor,
		"has_more":    hasMore,
	}
	if tail {
		// Older events exist when the newest N start after some.
		answer["has_more"], answer["tail"] = after > 0, true
	}
	writeJSON(w, http.StatusOK, answer)
}

func wantsSSE(r *http.Request) bool {
	if r.URL.Query().Get("stream") == "1" || r.URL.Query().Get("stream") == "true" {
		return true
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")
}

func (h *Handler) streamEventsSSE(w http.ResponseWriter, r *http.Request, p tokens.Principal, after int64, wf string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Streaming unsupported", "response writer does not support streaming", nil)
		return
	}
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Time{})
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch, unsub := h.opts.DB.SubscribeEvents()
	defer unsub()

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	poll := time.NewTicker(1 * time.Second)
	defer poll.Stop()

	cursor := after
	sendBatch := func() bool {
		if !h.stillValid(r, p) {
			return false
		}
		events, err := h.opts.DB.ListEvents(store.EventFilter{
			After:     cursor,
			Workflow:  wf,
			Limit:     100,
			Workflows: p.WorkflowFilter(),
		})
		if err != nil {
			return false
		}
		red := h.redactor()
		for _, ev := range events {
			cursor = ev.Seq
			ev.Data = red.Value(ev.Data)
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, b); err != nil {
				return false
			}
		}
		if len(events) > 0 {
			flusher.Flush()
		}
		return true
	}

	if !sendBatch() {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.stopping:
			// serve is stopping: say so, then end the stream.
			_, _ = fmt.Fprint(w, ": server stopping\n\n")
			flusher.Flush()
			return
		case <-ch:
			if !sendBatch() {
				return
			}
		case <-poll.C:
			if !sendBatch() {
				return
			}
		case <-keepalive.C:
			if !h.stillValid(r, p) {
				return
			}
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// stillValid reports whether the request's token still authenticates as
// the same principal: not revoked or expired, with the same scopes and
// workflows. A long stream checks it again as it goes.
func (h *Handler) stillValid(r *http.Request, p tokens.Principal) bool {
	scheme, raw, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		// Only the open loopback UI's admin has no token.
		return r.Header.Get("Authorization") == "" && p.Open
	}
	if h.opts.Auth == nil {
		return false
	}
	cur, valid := h.opts.Auth.Authenticate(strings.TrimSpace(raw), h.opts.Now())
	return valid && cur.ID == p.ID && slices.Equal(cur.Scopes, p.Scopes) && slices.Equal(cur.Workflows, p.Workflows)
}
