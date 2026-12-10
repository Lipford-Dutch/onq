package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

var pruneNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// addRun stores one run with a step, started days ago.
func addRun(t *testing.T, db *DB, workflow, trigger, status string, days int) int64 {
	t.Helper()
	at := pruneNow.Add(-time.Duration(days) * 24 * time.Hour)
	rec := db.Recorder(secrets.NewRedactor(secrets.Map{}), Meta{Trigger: trigger})
	var id int64
	var err error
	if status == out.Running {
		id, err = rec.Reserve(workflow, nil, at)
	} else {
		id, err = rec.insert(workflow, status, at, at, nil, "")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(`INSERT INTO step_results (run_id, seq, step, kind, status, attempt, attempts, started, duration_ns, input, output)
		VALUES (?, 1, 's', 'command', 'ok', 1, 1, '', 0, 'null', 'null')`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func left(t *testing.T, db *DB) string {
	t.Helper()
	runs, err := db.List(Filter{Limit: 100000})
	if err != nil {
		t.Fatal(err)
	}
	s := ""
	for i := len(runs) - 1; i >= 0; i-- {
		s += fmt.Sprintf("%d ", runs[i].ID)
	}
	var steps int
	db.db.QueryRow(`SELECT count(*) FROM step_results`).Scan(&steps)
	if steps != len(runs) {
		t.Errorf("%d step results for %d runs", steps, len(runs))
	}
	return s
}

func TestPrune(t *testing.T) {
	day := func(n int) time.Time { return pruneNow.Add(-time.Duration(n) * 24 * time.Hour) }
	for _, c := range []struct {
		name    string
		l       Limits
		deleted int
		left    string
	}{
		{"no limits", Limits{}, 0, "1 2 3 4 5 6 7 8 "},
		{"age", Limits{Before: day(10)}, 3, "1 3 6 7 8 "}, // 1 is running, 3 the last scheduled run of a
		{"keep 1", Limits{Keep: 1}, 4, "1 3 7 8 "},        // 7 is b's newest, 8 a's
		{"keep 2", Limits{Keep: 2}, 2, "1 3 5 6 7 8 "},
		{"either", Limits{Before: day(5), Keep: 2}, 3, "1 3 6 7 8 "},
		{"all", Limits{Before: day(-1)}, 5, "1 3 8 "}, // the newest run of all stays
	} {
		t.Run(c.name, func(t *testing.T) {
			db := open(t, t.TempDir())
			defer db.Close()
			addRun(t, db, "a", "manual", out.Running, 40)
			addRun(t, db, "a", "schedule", out.OK, 30)
			addRun(t, db, "a", "schedule", out.OK, 29)
			addRun(t, db, "a", "manual", out.Failed, 20)
			addRun(t, db, "b", "webhook", out.Skipped, 15)
			addRun(t, db, "a", "manual", out.OK, 2)
			addRun(t, db, "b", "webhook", out.OK, 1)
			addRun(t, db, "a", "manual", out.OK, 0)
			n, err := db.Prune(context.Background(), c.l)
			if err != nil || n != c.deleted {
				t.Errorf("deleted %d, %v; want %d", n, err, c.deleted)
			}
			if got := left(t, db); got != c.left {
				t.Errorf("left %q, want %q", got, c.left)
			}
		})
	}
}

// Pruning takes more runs than one batch, forgets a pruned run as the one
// another re-ran, and stops when told to.
func TestPruneMany(t *testing.T) {
	db := open(t, t.TempDir())
	defer db.Close()
	first := addRun(t, db, "a", "manual", out.OK, 9)
	rec := db.Recorder(secrets.NewRedactor(secrets.Map{}), Meta{Trigger: "manual", RerunOf: first})
	tx, _ := db.db.Begin()
	for i := 0; i < 2*pruneBatch+10; i++ {
		tx.Exec(`INSERT INTO runs (workflow, trigger, status, started, payload, pid) VALUES ('a', 'manual', 'ok', ?, 'null', 1)`, formatTime(pruneNow.Add(-48*time.Hour)))
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	again, err := rec.insert("a", out.OK, pruneNow, pruneNow, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.Prune(ctx, Limits{Keep: 1}); err == nil {
		t.Error("a cancelled prune said nothing")
	}
	n, err := db.Prune(context.Background(), Limits{Keep: 1})
	if err != nil || n != 2*pruneBatch+11 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	r, err := db.Get(again)
	if err != nil || r.RerunOf != 0 {
		t.Errorf("the run left: %+v, %v", r, err)
	}
}
