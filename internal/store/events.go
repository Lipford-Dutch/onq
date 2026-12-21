package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
)

// Event is one immutable row in the append-only events table.
type Event struct {
	Seq       int64     `json:"seq"`
	Type      string    `json:"type"`
	Workflow  string    `json:"workflow,omitempty"`
	RunID     int64     `json:"run_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Data      any       `json:"data,omitempty"`
}

// eventHub notifies live in-process SSE subscribers when a new event is appended.
type eventHub struct {
	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

func (h *eventHub) subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[chan struct{}]struct{}{}
	}
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *eventHub) broadcast() {
	h.mu.Lock()
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	h.mu.Unlock()
}

// SubscribeEvents returns a channel signalled whenever AppendEvent writes a row.
func (d *DB) SubscribeEvents() (<-chan struct{}, func()) {
	return d.events.subscribe()
}

// AppendEvent redacts data, inserts one event row, and notifies SSE subscribers.
func (d *DB) AppendEvent(typ, workflow string, runID int64, data any, red *secrets.Redactor) (Event, error) {
	now := time.Now().UTC()
	var enc string
	if data == nil {
		enc = "{}"
	} else {
		v := data
		if red != nil {
			v = red.Value(v)
		}
		v = shrink(v)
		b, err := json.Marshal(v)
		if err != nil {
			enc = "{}"
		} else {
			enc = string(b)
		}
	}
	res, err := d.db.Exec(
		`INSERT INTO events (type, workflow, run_id, created_at, data) VALUES (?, ?, ?, ?, ?)`,
		typ, workflow, runID, formatTime(now), enc,
	)
	if err != nil {
		return Event{}, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return Event{}, err
	}
	d.events.broadcast()
	var decoded any
	if v, err := steps.DecodeJSON(strings.NewReader(enc)); err == nil {
		decoded = v
	}
	return Event{
		Seq:       seq,
		Type:      typ,
		Workflow:  workflow,
		RunID:     runID,
		CreatedAt: now,
		Data:      decoded,
	}, nil
}

// EventFilter selects events after a cursor sequence number.
type EventFilter struct {
	After    int64
	Workflow string
	Limit    int
	// Workflows, when not nil, keeps to events of these workflows and
	// events of no workflow: a token's allow-list.
	Workflows []string
}

// MaxEventsPage is the most events a page may ask for. ListEvents returns
// one more, so a caller can tell whether there are more.
const MaxEventsPage = 500

// eventWhere is the WHERE clause of f, without its cursor.
func eventWhere(f EventFilter) (string, []any) {
	q, args := ` WHERE 1 = 1`, []any{}
	if f.Workflow != "" {
		q += ` AND workflow = ?`
		args = append(args, f.Workflow)
	}
	if f.Workflows != nil {
		q += ` AND (workflow = '' OR workflow IN (` + placeholders(len(f.Workflows)) + `))`
		for _, w := range f.Workflows {
			args = append(args, w)
		}
	}
	return q, args
}

// TailCursor is the cursor that the newest n events f selects follow: a
// page after it holds them. It is 0 when f selects n events or fewer.
func (d *DB) TailCursor(f EventFilter, n int) (int64, error) {
	where, args := eventWhere(f)
	var seq int64
	err := d.db.QueryRow(`SELECT seq FROM events`+where+` ORDER BY seq DESC LIMIT 1 OFFSET ?`, append(args, n)...).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

// ListEvents returns events with seq > f.After in ascending seq order.
func (d *DB) ListEvents(f EventFilter) ([]Event, error) {
	where, args := eventWhere(f)
	q := `SELECT seq, type, workflow, run_id, created_at, data FROM events` + where + ` AND seq > ?`
	args = append(args, f.After)
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > MaxEventsPage+1 {
		limit = MaxEventsPage + 1
	}
	q += ` ORDER BY seq ASC LIMIT ?`
	args = append(args, limit)
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		var e Event
		var createdAt, raw string
		if err := rows.Scan(&e.Seq, &e.Type, &e.Workflow, &e.RunID, &createdAt, &raw); err != nil {
			return nil, err
		}
		e.CreatedAt = parseTime(createdAt)
		e.Data = decode(raw)
		events = append(events, e)
	}
	return events, rows.Err()
}
