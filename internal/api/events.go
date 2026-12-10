package api

import (
	"encoding/json"
	"fmt"
	"net/http"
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

	if wantsSSE(r) {
		h.streamEventsSSE(w, r, p, after, wf)
		return
	}

	limit := parseLimit(r, 100, 500)
	events, err := h.opts.DB.ListEvents(store.EventFilter{
		After:    after,
		Workflow: wf,
		Limit:    limit + 1,
	})
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to list events", err.Error(), nil)
		return
	}
	red := h.redactor()
	filtered := make([]store.Event, 0, min(len(events), limit))
	hasMore := false
	for _, ev := range events {
		if ev.Workflow != "" && !p.AllowsWorkflow(ev.Workflow) {
			continue
		}
		if len(filtered) == limit {
			hasMore = true
			break
		}
		ev.Data = red.Value(ev.Data)
		filtered = append(filtered, ev)
	}
	nextCursor := ""
	if len(filtered) > 0 {
		nextCursor = strconv.FormatInt(filtered[len(filtered)-1].Seq, 10)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events":      filtered,
		"next_cursor": nextCursor,
		"has_more":    hasMore,
	})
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
		events, err := h.opts.DB.ListEvents(store.EventFilter{
			After:    cursor,
			Workflow: wf,
			Limit:    100,
		})
		if err != nil {
			return false
		}
		red := h.redactor()
		for _, ev := range events {
			cursor = ev.Seq
			if ev.Workflow != "" && !p.AllowsWorkflow(ev.Workflow) {
				continue
			}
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
		case <-ch:
			if !sendBatch() {
				return
			}
		case <-poll.C:
			if !sendBatch() {
				return
			}
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
