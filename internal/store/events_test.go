package store

import (
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func TestEventsAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	sec := secrets.Map{"api_key": "super-secret-value-xyz"}
	red := secrets.NewRedactor(sec)

	ch, unsub := db.SubscribeEvents()
	defer unsub()

	ev1, err := db.AppendEvent("run.started", "deploy", 42, map[string]any{"msg": "used super-secret-value-xyz"}, red)
	if err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("expected event notification")
	}
	if ev1.Seq != 1 {
		t.Fatalf("seq = %d, want 1", ev1.Seq)
	}
	m, _ := ev1.Data.(map[string]any)
	if s, _ := m["msg"].(string); strings.Contains(s, "super-secret-value-xyz") {
		t.Fatalf("secret leaked in event data: %q", s)
	}

	_, err = db.AppendEvent("run.finished", "other", 43, map[string]any{"status": "ok"}, red)
	if err != nil {
		t.Fatalf("AppendEvent 2: %v", err)
	}

	all, err := db.ListEvents(EventFilter{After: 0, Limit: 10})
	if err != nil || len(all) != 2 {
		t.Fatalf("ListEvents = %v, err=%v", all, err)
	}
	onlyOther, err := db.ListEvents(EventFilter{After: 1, Workflow: "other", Limit: 10})
	if err != nil || len(onlyOther) != 1 || onlyOther[0].Seq != 2 {
		t.Fatalf("filtered ListEvents = %v, err=%v", onlyOther, err)
	}

	// Idempotency keys
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fp := Fingerprint("run:deploy", map[string]any{"b": 2, "a": 1})
	fp2 := Fingerprint("run:deploy", map[string]any{"a": 1, "b": 2})
	if fp != fp2 {
		t.Fatalf("canonical fingerprint mismatch: %s vs %s", fp, fp2)
	}
	err = db.PutIdempotency(IdempotencyRecord{
		Scope:       "run:deploy",
		Key:         "key-1",
		Fingerprint: fp,
		Status:      202,
		Response:    `{"run_id":42}`,
		CreatedAt:   now,
		ExpiresAt:   now.Add(IdempotencyTTL),
	})
	if err != nil {
		t.Fatalf("PutIdempotency: %v", err)
	}
	got, err := db.GetIdempotency("run:deploy", "key-1", now.Add(time.Hour))
	if err != nil || got == nil || got.Response != `{"run_id":42}` {
		t.Fatalf("GetIdempotency = %+v, err=%v", got, err)
	}
	// Expired returns nil.
	got, err = db.GetIdempotency("run:deploy", "key-1", now.Add(IdempotencyTTL+time.Second))
	if err != nil || got != nil {
		t.Fatalf("expired GetIdempotency = %+v, err=%v", got, err)
	}
}
