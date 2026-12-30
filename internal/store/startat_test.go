package store

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

// A rerun killed at any point of its start keeps its plan: before it started,
// after some of the reused steps were stored again, after all of them, and
// once its first step runs. The run shows steps from that step on.
func TestStartAtKilled(t *testing.T) {
	const kept = "a reused, b reused, send failed"
	for reached, want := range []struct{ live, dead, err string }{
		{"", kept, "onq stopped before this step started (earlier instance)"},
		{"", kept, "onq stopped before this step started (earlier instance)"},
		{"", kept, "onq stopped before this step started (earlier instance)"},
		{"", kept, "onq stopped before this step started (earlier instance)"},
		{"a reused, b reused, send running", kept, "onq stopped before the run finished (earlier instance)"},
	} {
		t.Run(fmt.Sprint(reached), func(t *testing.T) {
			db, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			red := secrets.NewRedactor(secrets.Map{"key": "hunter2hunter2"})
			fired := time.Now().Add(-time.Minute)
			reused := func(name string, at time.Time) engine.StepResult {
				return engine.StepResult{Name: name, Kind: "command", Status: out.Reused, Output: map[string]any{"text": "hunter2hunter2"}, Started: at}
			}
			rec := db.Recorder(red, Meta{Trigger: "manual"})
			rec.StartAt([]engine.StepResult{reused("a", fired), reused("b", fired), {Name: "send", Kind: "command", Status: out.Running, Started: fired}}, red)
			id, err := rec.ReserveQueued("w", nil, fired)
			if err != nil {
				t.Fatal(err)
			}
			res := &engine.Result{Workflow: "w", Started: time.Now()}
			send := engine.StepResult{Name: "send", Kind: "command", Attempt: 1, Attempts: 2, Started: res.Started}
			for i, do := range []func(){
				func() { rec.RunStarted(res) },
				func() { rec.StepFinished(res, reused("a", res.Started)) },
				func() { rec.StepFinished(res, reused("b", res.Started)) },
				func() { rec.StepStarted(res, send) },
			} {
				if i < reached {
					do()
				}
			}
			if err := rec.Err(); err != nil {
				t.Fatal(err)
			}
			line := func() (*Run, string) {
				run, err := db.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				chain, err := db.Chain(id)
				if err != nil {
					t.Fatal(err)
				}
				var steps, chained []string
				for _, s := range run.Steps {
					steps = append(steps, s.Name+" "+s.Status)
				}
				for _, s := range chain {
					chained = append(chained, s.Name+" "+s.Status)
				}
				a, b := strings.Join(steps, ", "), strings.Join(chained, ", ")
				if a != b {
					t.Errorf("Get has steps %q, Chain %q", a, b)
				}
				return run, a
			}
			if _, got := line(); got != want.live {
				t.Errorf("before the kill it shows %q, want %q", got, want.live)
			}
			if err := db.ReapOwn(); err != nil {
				t.Fatal(err)
			}
			run, got := line()
			if got != want.dead || run.Steps[2].Error != want.err {
				t.Errorf("after the kill it shows %q, want %q; the last error is %q", got, want.dead, run.Steps[2].Error)
			}
			for _, s := range run.Steps {
				if s.Started.Before(run.Started) || s.Started.After(run.Finished) {
					t.Errorf("step %s started %v, outside its run, %v to %v", s.Name, s.Started, run.Started, run.Finished)
				}
				if strings.Contains(fmt.Sprint(s.Output), "hunter2") {
					t.Errorf("step %s holds a secret: %v", s.Name, s.Output)
				}
			}
			if m := run.Rerun("", false); m.FromStep != "send" || len(m.Prior) != 3 {
				t.Errorf("its rerun starts at %q with %d steps before", m.FromStep, len(m.Prior))
			}
		})
	}
}

// Only the rows stored with the run are ever replaced, each once, by the
// run's own; a second try of the first step is a row of its own.
func TestStartAtReplaced(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	red := secrets.NewRedactor(secrets.Map{})
	now := time.Now()
	rec := db.Recorder(red, Meta{Trigger: "manual"})
	rec.StartAt([]engine.StepResult{{Name: "send", Kind: "command", Status: out.Running, Started: now}}, red)
	id, err := rec.Reserve("w", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	res := &engine.Result{Workflow: "w", Status: out.OK, Started: now, Finished: now}
	rec.RunStarted(res)
	for n := 1; n <= 2; n++ {
		s := engine.StepResult{Name: "send", Kind: "command", Status: out.Running, Attempt: n, Attempts: 2, Started: now}
		rec.StepStarted(res, s)
		s.Status = []string{out.Failed, out.OK}[n-1]
		rec.StepFinished(res, s)
	}
	// Given after the run is stored, it changes nothing.
	rec.StartAt([]engine.StepResult{{Name: "late", Kind: "command", Status: out.Running, Started: now}}, red)
	rec.StepFinished(res, engine.StepResult{Name: "next", Kind: "command", Status: out.OK, Attempt: 1, Attempts: 1, Started: now})
	rec.RunFinished(res)
	if err := rec.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err := db.db.Query(`SELECT seq || ' ' || step || ' ' || status || ' ' || attempt FROM step_results WHERE run_id = ? ORDER BY seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	if s := strings.Join(got, ", "); s != "1 send failed 1, 2 send ok 2, 3 next ok 1" {
		t.Errorf("the rows are %s", s)
	}
}
