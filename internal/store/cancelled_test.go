package store

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

// TestMigrationCancelled walks only migration 12: rows from version 11
// keep every column, cancelled_by is null for them, and the status
// 'cancelled' is accepted on runs and steps.
func TestMigrationCancelled(t *testing.T) {
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	var m12 migration
	for _, m := range ms {
		if m.version == 12 {
			m12 = m
		}
	}
	if m12.version != 12 {
		t.Fatal("no migration 12")
	}
	// The same URI form Open uses, so it works on Windows too.
	path := filepath.ToSlash(filepath.Join(t.TempDir(), "x.db"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	raw, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, m := range ms[:11] {
		if _, err := raw.Exec(m.sql); err != nil {
			t.Fatalf("%s: %v", m.name, err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO runs (id, workflow, trigger, status, started, payload, pid, fired_by, workflow_hash, workflow_yaml)
		VALUES (1, 'w', 'manual', 'failed', '2026-12-01T00:00:00Z', '{}', 1, 'keith', 'h', 'y'),
		       (2, 'w', 'manual', 'ok', '2026-12-02T00:00:00Z', '{}', 1, '', '', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE runs SET rerun_of = 1 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO step_results (run_id, seq, step, kind, status, attempt, attempts, started, duration_ns, input, output)
		VALUES (1, 1, 's', 'command', 'reused', 1, 1, '2026-12-01T00:00:00Z', 5, 'null', '{"a":1}')`); err != nil {
		t.Fatal(err)
	}
	tx, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(m12.sql); err != nil {
		t.Fatalf("%s: %v", m12.name, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var by sql.NullString
	var fired, hash, yaml string
	var rerun sql.NullInt64
	if err := raw.QueryRow(`SELECT cancelled_by, fired_by, workflow_hash, workflow_yaml FROM runs WHERE id = 1`).Scan(&by, &fired, &hash, &yaml); err != nil {
		t.Fatal(err)
	}
	if by.Valid || fired != "keith" || hash != "h" || yaml != "y" {
		t.Fatalf("run 1: %v %q %q %q", by, fired, hash, yaml)
	}
	if err := raw.QueryRow(`SELECT rerun_of FROM runs WHERE id = 2`).Scan(&rerun); err != nil || rerun.Int64 != 1 {
		t.Fatalf("rerun_of %v %v", rerun, err)
	}
	var n int
	if err := raw.QueryRow(`SELECT count(*) FROM step_results WHERE run_id = 1 AND output = '{"a":1}'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("steps kept %d %v", n, err)
	}
	if _, err := raw.Exec(`UPDATE runs SET status = 'cancelled', cancelled_by = 'token:ci' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE step_results SET status = 'cancelled' WHERE run_id = 1`); err != nil {
		t.Fatal(err)
	}
	// The cascade from runs to steps still holds.
	if _, err := raw.Exec(`DELETE FROM runs WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`SELECT count(*) FROM step_results`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("cascade left %d steps %v", n, err)
	}
}

// A queued run that is cancelled is stored cancelled, with who.
func TestCancelQueued(t *testing.T) {
	db := open(t, t.TempDir())
	rec := db.Recorder(secrets.NewRedactor(secrets.Map{}), Meta{Trigger: "webhook"})
	id, err := rec.ReserveQueued("w", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Cancel(time.Now(), "token:ci"); err != nil {
		t.Fatal(err)
	}
	run, err := db.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != out.Cancelled || run.CancelledBy != "token:ci" || run.Error != "cancelled by token:ci" || run.Finished.IsZero() {
		t.Fatalf("%+v", run)
	}
	runs, err := db.List(Filter{Status: out.Cancelled})
	if err != nil || len(runs) != 1 {
		t.Fatalf("filter cancelled: %v %v", runs, err)
	}
	// Prune treats it as finished.
	if _, err := db.Recorder(secrets.NewRedactor(secrets.Map{}), Meta{Trigger: "manual"}).Skipped("w", nil, time.Now(), "x"); err != nil {
		t.Fatal(err)
	}
	n, err := db.Prune(context.Background(), Limits{Keep: 1})
	if err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
}
