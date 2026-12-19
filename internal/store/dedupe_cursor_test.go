package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestWebhookDedupe(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "onq.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	got, err := db.GetWebhookDedupe("wf", "k1", now)
	if err != nil || got != nil {
		t.Fatalf("empty lookup: got=%+v err=%v", got, err)
	}

	if err := db.PutWebhookDedupe(WebhookDedupeRecord{
		Workflow:  "wf",
		Key:       "k1",
		RunID:     42,
		Status:    "running",
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	got, err = db.GetWebhookDedupe("wf", "k1", now.Add(time.Hour))
	if err != nil || got == nil {
		t.Fatalf("hit lookup: got=%+v err=%v", got, err)
	}
	if got.RunID != 42 || got.Status != "running" {
		t.Errorf("got %+v, want run_id=42 status=running", got)
	}

	// Different workflow is isolated.
	other, err := db.GetWebhookDedupe("other", "k1", now.Add(time.Hour))
	if err != nil || other != nil {
		t.Fatalf("other workflow: got=%+v err=%v", other, err)
	}

	// Expired key returns nil and is pruned.
	exp, err := db.GetWebhookDedupe("wf", "k1", now.Add(WebhookDedupeTTL+time.Second))
	if err != nil || exp != nil {
		t.Fatalf("expired lookup: got=%+v err=%v", exp, err)
	}
}

func TestPollCursor(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "onq.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	if v, ok, err := db.PollCursor("wf", "${item.id}"); err != nil || ok || v != "" {
		t.Fatalf("initial: v=%q ok=%v err=%v", v, ok, err)
	}

	if err := db.SetPollCursor("wf", "${item.id}", "101", now); err != nil {
		t.Fatal(err)
	}
	v, ok, err := db.PollCursor("wf", "${item.id}")
	if err != nil || !ok || v != "101" {
		t.Fatalf("after set: v=%q ok=%v err=%v", v, ok, err)
	}

	// Updating cursor value overwrites cleanly.
	if err := db.SetPollCursor("wf", "${item.id}", "102", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	v, ok, err = db.PollCursor("wf", "${item.id}")
	if err != nil || !ok || v != "102" {
		t.Fatalf("after update: v=%q ok=%v err=%v", v, ok, err)
	}

	// Changing cursor expression invalidates old cursor.
	if v, ok, err := db.PollCursor("wf", "${item.seq}"); err != nil || ok || v != "" {
		t.Fatalf("after expr change: v=%q ok=%v err=%v", v, ok, err)
	}

	// Empty string cursor value is distinguishable from unset.
	if err := db.SetPollCursor("wf", "${item.seq}", "", now); err != nil {
		t.Fatal(err)
	}
	v, ok, err = db.PollCursor("wf", "${item.seq}")
	if err != nil || !ok || v != "" {
		t.Fatalf("empty value: v=%q ok=%v err=%v", v, ok, err)
	}
}
