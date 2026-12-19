package store

import (
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func seedSearchRun(t *testing.T, db *DB, wf, status string, started time.Time, payload any, runErr string, step *engine.StepResult) int64 {
	t.Helper()
	rec := db.Recorder(secrets.NewRedactor(secrets.Map{}), Meta{Trigger: "manual"})
	res := &engine.Result{
		Workflow: wf,
		Status:   out.Running,
		Payload:  payload,
		Started:  started,
	}
	rec.RunStarted(res)
	if step != nil {
		rec.StepFinished(res, *step)
	}
	res.Status = status
	res.Error = runErr
	res.Finished = started.Add(time.Second)
	rec.RunFinished(res)
	if err := rec.Err(); err != nil {
		t.Fatalf("seed run %s: %v", wf, err)
	}
	return res.ID
}

func TestRunSearchAndWildcardEscaping(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	id1 := seedSearchRun(t, db, "alpha-billing", out.OK, base, map[string]any{"note": "100% paid"}, "", &engine.StepResult{
		Name: "charge_card", Kind: "http", Status: out.OK, Attempt: 1, Attempts: 1, Started: base,
	})
	id2 := seedSearchRun(t, db, "beta-alerts", out.Failed, base.Add(time.Hour), map[string]any{"user": "ada_lovelace"}, "connection refused", &engine.StepResult{
		Name: "notify", Kind: "command", Status: out.Failed, Attempt: 1, Attempts: 1, Started: base.Add(time.Hour), Error: "exit status 42",
	})
	id3 := seedSearchRun(t, db, "gamma-sync", out.OK, base.Add(2*time.Hour), map[string]any{"path": `c:\temp\file`}, "", &engine.StepResult{
		Name: "fetch", Kind: "mcp", Status: out.OK, Attempt: 1, Attempts: 1, Started: base.Add(2 * time.Hour),
	})

	// Match by workflow slug
	got, err := db.List(Filter{Query: "alpha"})
	if err != nil || len(got) != 1 || got[0].ID != id1 {
		t.Fatalf("query alpha: got %+v, err=%v", got, err)
	}

	// Match by run error text
	got, err = db.List(Filter{Query: "connection refused"})
	if err != nil || len(got) != 1 || got[0].ID != id2 {
		t.Fatalf("query run error: got %+v, err=%v", got, err)
	}

	// Match by payload text
	got, err = db.List(Filter{Query: "ada_lovelace"})
	if err != nil || len(got) != 1 || got[0].ID != id2 {
		t.Fatalf("query payload: got %+v, err=%v", got, err)
	}

	// Match by step name
	got, err = db.List(Filter{Query: "charge_card"})
	if err != nil || len(got) != 1 || got[0].ID != id1 {
		t.Fatalf("query step name: got %+v, err=%v", got, err)
	}

	// Match by step kind
	got, err = db.List(Filter{Query: "mcp"})
	if err != nil || len(got) != 1 || got[0].ID != id3 {
		t.Fatalf("query step kind: got %+v, err=%v", got, err)
	}

	// Match by step error
	got, err = db.List(Filter{Query: "exit status 42"})
	if err != nil || len(got) != 1 || got[0].ID != id2 {
		t.Fatalf("query step error: got %+v, err=%v", got, err)
	}

	// LIKE wildcard escaping: "%" must ONLY match literal "%", NOT all rows!
	got, err = db.List(Filter{Query: "%"})
	if err != nil || len(got) != 1 || got[0].ID != id1 {
		t.Fatalf("query literal %%: want only id1 (%d), got %+v, err=%v", id1, got, err)
	}

	// LIKE wildcard escaping: "_" must ONLY match literal "_", NOT any single char!
	got, err = db.List(Filter{Query: "_"})
	if err != nil || len(got) != 2 {
		t.Fatalf("query literal _: want id1 (charge_card) and id2 (ada_lovelace), got %d rows: %+v, err=%v", len(got), got, err)
	}
	for _, r := range got {
		if r.ID == id3 {
			t.Fatalf("query literal _ unexpectedly matched id3 (%d)", id3)
		}
	}

	// LIKE wildcard escaping: "\" must match literal backslash
	got, err = db.List(Filter{Query: `\`})
	if err != nil || len(got) != 1 || got[0].ID != id3 {
		t.Fatalf("query literal \\: want only id3 (%d), got %+v, err=%v", id3, got, err)
	}
}

func TestRunDateRangeAndCursorComposition(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed runs across three days, including exact midnight and sub-second timestamps.
	t1 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 1, 12, 30, 0, 500_000_000, time.UTC)
	t3 := time.Date(2026, 12, 1, 23, 59, 59, 999_000_000, time.UTC)
	t4 := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	t5 := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)

	id1 := seedSearchRun(t, db, "daily", out.OK, t1, map[string]any{"tag": "match"}, "", nil)
	id2 := seedSearchRun(t, db, "daily", out.OK, t2, map[string]any{"tag": "match"}, "", nil)
	id3 := seedSearchRun(t, db, "daily", out.OK, t3, map[string]any{"tag": "match"}, "", nil)
	id4 := seedSearchRun(t, db, "daily", out.OK, t4, map[string]any{"tag": "match"}, "", nil)
	_ = seedSearchRun(t, db, "daily", out.Failed, t5, map[string]any{"tag": "other"}, "", nil)

	// Date-only range 2026-12-01..2026-12-01 must include t1, t2, t3 and exclude t4 (next midnight).
	from, err := ParseFrom("2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	to, toExcl, err := ParseTo("2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	if !toExcl {
		t.Fatal("ParseTo YYYY-MM-DD should set exclusive=true")
	}
	got, err := db.List(Filter{From: from, To: to, ToExclusive: toExcl})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != id3 || got[1].ID != id2 || got[2].ID != id1 {
		t.Fatalf("2026-12-01 day filter: want [%d %d %d], got %+v", id3, id2, id1, got)
	}

	// Sub-second RFC3339Nano bounds: from t2 exact should exclude t1 and include t2, t3.
	fromSub, err := ParseFrom("2026-12-01T12:30:00.5Z")
	if err != nil {
		t.Fatal(err)
	}
	toSub, toSubExcl, err := ParseTo("2026-12-02T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	got, err = db.List(Filter{From: fromSub, To: toSub, ToExclusive: toSubExcl})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != id4 || got[1].ID != id3 || got[2].ID != id2 {
		t.Fatalf("sub-second range: want [%d %d %d], got %+v", id4, id3, id2, got)
	}

	// Cursor pagination composed with query + status + workflow + date range:
	// Page 1 (limit 2): should return [id4, id3]
	page1, err := db.List(Filter{
		Workflow: "daily",
		Status:   out.OK,
		Query:    "match",
		From:     from,
		To:       toSub,
		Limit:    2,
	})
	if err != nil || len(page1) != 2 || page1[0].ID != id4 || page1[1].ID != id3 {
		t.Fatalf("page1: want [%d %d], got %+v, err=%v", id4, id3, page1, err)
	}
	// Page 2 (Before = id3, limit 2): should return [id2, id1]
	page2, err := db.List(Filter{
		Workflow: "daily",
		Status:   out.OK,
		Query:    "match",
		From:     from,
		To:       toSub,
		Before:   page1[len(page1)-1].ID,
		Limit:    2,
	})
	if err != nil || len(page2) != 2 || page2[0].ID != id2 || page2[1].ID != id1 {
		t.Fatalf("page2: want [%d %d], got %+v, err=%v", id2, id1, page2, err)
	}
	// Page 3 (Before = id1, limit 2): should return []
	page3, err := db.List(Filter{
		Workflow: "daily",
		Status:   out.OK,
		Query:    "match",
		From:     from,
		To:       toSub,
		Before:   page2[len(page2)-1].ID,
		Limit:    2,
	})
	if err != nil || len(page3) != 0 {
		t.Fatalf("page3: want empty, got %+v, err=%v", page3, err)
	}

	// Malformed dates rejected
	if _, err := ParseFrom("not-a-date"); err == nil {
		t.Error("expected error for malformed from date")
	}
	if _, _, err := ParseTo("2026-99-99"); err == nil {
		t.Error("expected error for malformed to date")
	}
}
