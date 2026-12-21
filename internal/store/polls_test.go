package store

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func TestPollSeen(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir)
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	step := func(hashes ...string) []string {
		t.Helper()
		now = now.Add(time.Minute)
		fresh, err := db.PollSeen("feed", "", hashes, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range fresh {
			if err := db.MarkSeen("feed", h, now); err != nil {
				t.Fatal(err)
			}
		}
		return fresh
	}
	if got := step("a", "b"); got != nil {
		t.Fatalf("the first poll fired %v", got)
	}
	if got := step("a", "b", "c", "c"); !reflect.DeepEqual(got, []string{"c"}) {
		t.Fatalf("got %v, want [c]", got)
	}
	if got := step(); got != nil {
		t.Fatalf("an empty poll fired %v", got)
	}
	// An item returned but not marked (its run could not fire) comes back.
	if fresh, _ := db.PollSeen("feed", "", []string{"a", "x"}, now); !reflect.DeepEqual(fresh, []string{"x"}) {
		t.Fatalf("got %v, want [x]", fresh)
	}
	if got := step("x"); !reflect.DeepEqual(got, []string{"x"}) {
		t.Fatalf("an unmarked item: got %v, want [x]", got)
	}
	// Across a reopen, as after a restart.
	db.Close()
	db = open(t, dir)
	defer db.Close()
	if got := step("b", "d"); !reflect.DeepEqual(got, []string{"d"}) {
		t.Fatalf("after reopening got %v, want [d]", got)
	}
	// Another workflow starts its own first poll.
	if fresh, _ := db.PollSeen("other", "", []string{"a"}, now); fresh != nil {
		t.Errorf("another workflow's first poll fired %v", fresh)
	}
}

func TestPollSeenIsBounded(t *testing.T) {
	db := open(t, t.TempDir())
	defer db.Close()
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	batch := func(from, n int) []string {
		var hs []string
		for i := from; i < from+n; i++ {
			hs = append(hs, fmt.Sprint(i))
		}
		return hs
	}
	db.PollSeen("feed", "", nil, now)
	for i := 0; i < 3; i++ {
		now = now.Add(time.Minute)
		fresh, err := db.PollSeen("feed", "", batch(i*600, 600), now)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range fresh {
			db.MarkSeen("feed", h, now)
		}
	}
	// The bound is applied when the next poll starts.
	db.PollSeen("feed", "", nil, now.Add(time.Second))
	var n int
	db.db.QueryRow(`SELECT count(*) FROM poll_seen WHERE workflow = 'feed'`).Scan(&n)
	if n != MaxSeen {
		t.Errorf("kept %d hashes, want %d", n, MaxSeen)
	}
	// A response larger than the bound keeps every item in it.
	now = now.Add(time.Minute)
	fresh, _ := db.PollSeen("feed", "", batch(0, 1500), now)
	for _, h := range fresh {
		db.MarkSeen("feed", h, now)
	}
	now = now.Add(time.Minute)
	db.PollSeen("feed", "", batch(0, 1500), now)
	db.db.QueryRow(`SELECT count(*) FROM poll_seen WHERE workflow = 'feed'`).Scan(&n)
	if n != 1500 {
		t.Errorf("kept %d hashes, want 1500", n)
	}
	now = now.Add(time.Minute)
	if fresh, _ := db.PollSeen("feed", "", batch(0, 1500), now); fresh != nil {
		t.Errorf("items kept from the last response fired again: %d", len(fresh))
	}
}

func TestReserveSkippedAbandon(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir)
	defer db.Close()
	s := secrets.FromEnv([]string{"ONQ_SECRET_TOKEN=" + token})
	red := secrets.NewRedactor(s)
	fired := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	payload := map[string]any{"body": "has " + token}

	// A reserved run is filled in by the engine's events.
	rec := db.Recorder(red, Meta{Trigger: "webhook"})
	id, err := rec.Reserve("hook", payload, fired)
	if err != nil || id == 0 {
		t.Fatal(id, err)
	}
	res := &engine.Result{Workflow: "hook", Status: out.Running, Started: fired.Add(time.Second)}
	rec.RunStarted(res)
	if res.ID != id {
		t.Fatalf("RunStarted gave id %d, want %d", res.ID, id)
	}
	res.Status, res.Finished = out.OK, fired.Add(2*time.Second)
	rec.RunFinished(res)

	skipped, err := db.Recorder(red, Meta{Trigger: "schedule"}).Skipped("hook", payload, fired, "the previous run is still going")
	if err != nil {
		t.Fatal(err)
	}
	abandoned := db.Recorder(red, Meta{Trigger: "webhook"})
	aid, _ := abandoned.Reserve("hook", payload, fired)
	if err := abandoned.Abandon(fired, "onq stopped before the run started"); err != nil {
		t.Fatal(err)
	}

	runs, _ := db.Runs("hook", 10)
	if len(runs) != 3 {
		t.Fatalf("%d runs", len(runs))
	}
	want := map[int64]string{id: "ok webhook ", skipped: "skipped schedule the previous run is still going", aid: "failed webhook onq stopped before the run started"}
	for _, r := range runs {
		if got := r.Status + " " + r.Trigger + " " + r.Error; got != want[r.ID] {
			t.Errorf("run %d: %q, want %q", r.ID, got, want[r.ID])
		}
		if strings.Contains(fmt.Sprint(r.Payload), token) {
			t.Errorf("run %d stored the secret", r.ID)
		}
		if r.Finished.IsZero() {
			t.Errorf("run %d has no finish", r.ID)
		}
	}
	last, ok, err := db.LastStarted("hook", "schedule")
	if err != nil || !ok || !last.Equal(fired) {
		t.Errorf("LastStarted %v %v %v", last, ok, err)
	}
	if _, ok, _ := db.LastStarted("hook", "poll"); ok {
		t.Error("LastStarted found a poll run")
	}
}

// TestMigrationPollCursorOffset walks only migration 13: existing rows from
// version 12 get cursor_offset=0 and cursor_offset_for=”.
func TestMigrationPollCursorOffset(t *testing.T) {
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	var m13 migration
	for _, m := range ms {
		if m.version == 13 {
			m13 = m
		}
	}
	if m13.version != 13 {
		t.Fatal("no migration 13")
	}
	path := filepath.ToSlash(filepath.Join(t.TempDir(), "x.db"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	raw, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, m := range ms[:12] {
		if _, err := raw.Exec(m.sql); err != nil {
			t.Fatalf("%s: %v", m.name, err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO polls (workflow, first_poll, key_expr, cursor_value, cursor_set, cursor_expr)
		VALUES ('feed', '2026-12-01T00:00:00Z', '', 'c1', 1, '${response.body.next}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(m13.sql); err != nil {
		t.Fatalf("migration 13: %v", err)
	}
	var off int
	var offFor string
	if err := raw.QueryRow(`SELECT cursor_offset, cursor_offset_for FROM polls WHERE workflow = 'feed'`).Scan(&off, &offFor); err != nil {
		t.Fatal(err)
	}
	if off != 0 || offFor != "" {
		t.Fatalf("got offset=%d for=%q, want 0 and empty", off, offFor)
	}
}
