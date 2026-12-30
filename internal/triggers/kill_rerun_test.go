package triggers_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

const chargeStep = `
name: Job
overlap: queue
on:
  webhook: {path: /hooks/job}
steps:
  - name: charge
    command: {argv: [sh, -c, "echo charged >> %[1]s/log"]}
  - name: never
    if: ${false}
    command: {argv: [echo, never]}
`

// killWorkflows are workflows whose step send fails until dir/ready exists,
// and what they do when each thing is done once.
var killWorkflows = []struct{ name, src, log string }{
	{"plain", chargeStep + `
  - name: send
    command: {argv: [sh, -c, "test -e %[1]s/ready && echo sent >> %[1]s/log"]}
`, "charged sent"},
	{"retry", chargeStep + `
  - name: send
    retry: {attempts: 2, delay: 1ms}
    command: {argv: [sh, -c, "test -e %[1]s/ready && echo sent >> %[1]s/log"]}
`, "charged sent"},
	{"for_each", chargeStep + `
  - name: send
    for_each: ${["a", "b"]}
    command: {argv: [sh, -c, "test $0 = a -o -e %[1]s/ready && echo $0 >> %[1]s/log", "${item}"]}
`, "charged a b"},
	{"for_each with retry", chargeStep + `
  - name: send
    for_each: ${["a", "b"]}
    retry: {attempts: 2, delay: 1ms}
    command: {argv: [sh, -c, "test $0 = a -o -e %[1]s/ready && echo $0 >> %[1]s/log", "${item}"]}
`, "charged a b"},
}

// killed returns the history as it is when onq is killed now and started
// again: a copy of the database, with its runs failed.
func killed(t *testing.T, dir string) (string, *store.DB) {
	t.Helper()
	to := t.TempDir()
	for _, name := range []string{store.FileName, store.FileName + "-wal"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(to)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.ReapOwn(); err != nil {
		t.Fatal(err)
	}
	return to, db
}

func killRunner(t *testing.T, db *store.DB, slots int) *triggers.Runner {
	t.Helper()
	r := triggers.NewRunner(context.Background(), db, nil, secrets.Map{}, triggers.NewLogger(os.Stderr, nil), nil, slots, 10)
	t.Cleanup(func() { r.Kill(); r.Wait() })
	return r
}

// block keeps wf from starting: with a run of the same workflow, or with one
// of another that holds the only slot.
func block(t *testing.T, db *store.DB, r *triggers.Runner, sameWorkflow bool) {
	t.Helper()
	wf := parseWF(t, strings.Replace(quickWF, "[echo, first]", `[sleep, "60"]`, 1))
	if !sameWorkflow {
		wf.Slug = "other"
	}
	f, err := r.Fire(wf, workflow.Webhook, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 500 {
		if run, err := db.Get(f.ID); err != nil {
			t.Fatal(err)
		} else if len(run.Steps) == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the run in the way did not start")
}

func planRerun(t *testing.T, db *store.DB, wf *workflow.Workflow, id int64, all bool) store.Meta {
	t.Helper()
	old, err := db.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := api.PlanRerun(secrets.WithStore(context.Background(), secrets.Map{}), old, wf, "", all, old.Payload)
	if err != nil {
		t.Fatal(err)
	}
	meta.Trigger = "manual"
	return meta
}

func stepLine(run *store.Run) string {
	var s []string
	for _, a := range run.Steps {
		s = append(s, a.Name+" "+a.Status)
	}
	return strings.Join(s, ", ")
}

// A rerun killed while it waits, for its workflow or for a slot, keeps where
// it was going to start, also when the run it re-runs is gone.
func TestKilledRerunKeepsItsStart(t *testing.T) {
	for _, c := range killWorkflows {
		for _, same := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/same workflow %v", c.name, same), func(t *testing.T) {
				work, dir := t.TempDir(), t.TempDir()
				db, err := store.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				wf := parseWF(t, fmt.Sprintf(c.src, work))
				r := killRunner(t, db, 1)
				f, err := r.Fire(wf, workflow.Webhook, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Wait()

				// Twice: the second one re-runs the first one killed.
				id := f.ID
				for range 2 {
					meta := planRerun(t, db, wf, id, false)
					if meta.FromStep != "send" {
						t.Fatalf("the rerun of run %d starts at %q, want send", id, meta.FromStep)
					}
					block(t, db, r, same)
					f, err := r.FireMeta(wf, meta, nil)
					if err != nil || (f.Status == triggers.Queued) != same {
						t.Fatalf("the rerun: %+v, %v", f, err)
					}
					id = f.ID
					if _, err := db.Prune(context.Background(), store.Limits{Keep: 1}); err != nil {
						t.Fatal(err)
					}
					// While it waits it shows no step, in any reading of it.
					run, err := db.Get(id)
					if err != nil || len(run.Steps) != 0 || run.RerunOf != 0 {
						t.Errorf("the waiting rerun: %+v, %v", run, err)
					}
					if chain, err := db.Chain(id); err != nil || len(chain) != 0 {
						t.Errorf("its chain: %v, %v", chain, err)
					}
					if found, err := db.List(store.Filter{Query: "send"}); err != nil || len(found) != 0 {
						t.Errorf("a search for its step: %v, %v", found, err)
					}

					// Nor is it resumed: that would repeat charge, or do send twice.
					ctx := secrets.WithStore(context.Background(), secrets.Map{})
					for _, from := range []string{"", "send"} {
						plan := api.PlanFor(ctx, run, wf, from, false, nil)
						const why = `this run is a re-run that has not started yet, and it will start at step "send"; wait for it or cancel it first, or `
						if msg := plan.Refused(); !strings.HasSuffix(msg, why+fmt.Sprintf("onq rerun %d --all re-runs every step", id)) {
							t.Errorf("a rerun from %q is refused with %q", from, msg)
						}
						if msg := plan.Refusal(true); !strings.HasSuffix(msg, why+"all: true re-runs every step") {
							t.Errorf("over REST a rerun from %q is refused with %q", from, msg)
						}
					}
					if msg := api.PlanFor(ctx, run, wf, "", true, nil).Refused(); msg != "" {
						t.Errorf("a rerun of every step is refused: %s", msg)
					}

					dir, db = killed(t, dir)
					r = killRunner(t, db, 1)
					run, err = db.Get(id)
					if err != nil {
						t.Fatal(err)
					}
					if got, want := stepLine(run), "charge reused, never skipped, send failed"; run.Status != out.Failed || got != want {
						t.Fatalf("the killed rerun is %s with steps %q, want %q", run.Status, got, want)
					}
					for _, s := range run.Steps {
						if s.Started.Before(run.Started) || s.Started.After(run.Finished) || s.Duration != 0 || s.Attempt != 0 {
							t.Errorf("step %s: attempt %d at %v for %v; the run is %v to %v", s.Name, s.Attempt, s.Started, s.Duration, run.Started, run.Finished)
						}
					}
					send := run.Steps[2]
					if !strings.HasPrefix(send.Error, "onq stopped before this step started (") {
						t.Errorf("the error of the step it was going to start at: %q", send.Error)
					}
					if strings.HasPrefix(c.name, "for_each") {
						o, _ := send.Output.(map[string]any)
						if s := fmt.Sprint(o["statuses"]); s != "[ok not reached]" {
							t.Errorf("its items: %s", s)
						}
					}
				}

				if err := os.WriteFile(filepath.Join(work, "ready"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				last, err := r.FireMeta(wf, planRerun(t, db, wf, id, false), nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Wait()
				if got, err := db.Get(last.ID); err != nil || got.Status != out.OK {
					t.Errorf("the last rerun: %+v, %v", got, err)
				}
				log, err := os.ReadFile(filepath.Join(work, "log"))
				if err != nil || strings.Join(strings.Fields(string(log)), " ") != c.log {
					t.Errorf("the steps did %q, %v; want each once", log, err)
				}
			})
		}
	}
}

// A run that was going to start at the beginning, killed while it waits, is
// re-run from the beginning: a new one, and a rerun of every step.
func TestKilledRunStartsAtTheBeginning(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(fmt.Sprintf("--all %v", all), func(t *testing.T) {
			dir := t.TempDir()
			db, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			wf := parseWF(t, fmt.Sprintf(killWorkflows[0].src, t.TempDir()))
			r := killRunner(t, db, 1)
			meta := store.Meta{Trigger: workflow.Webhook}
			if all {
				f, err := r.FireMeta(wf, meta, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Wait()
				meta = planRerun(t, db, wf, f.ID, true)
			}
			block(t, db, r, true)
			f, err := r.FireMeta(wf, meta, nil)
			if err != nil || f.Status != triggers.Queued {
				t.Fatalf("the run: %+v, %v", f, err)
			}
			_, db = killed(t, dir)
			run, err := db.Get(f.ID)
			if err != nil || run.Status != out.Failed || len(run.Steps) != 0 {
				t.Fatalf("the killed run: %+v, %v", run, err)
			}
			if meta := planRerun(t, db, wf, f.ID, false); meta.FromStep != "" {
				t.Errorf("its rerun starts at %q, want the beginning", meta.FromStep)
			}
		})
	}
}

// Reruns of one run that waited and then ran hold what they did, as a rerun
// that did not wait does, and nothing of what was stored while they waited.
func TestWaitingRerunsRun(t *testing.T) {
	for _, c := range killWorkflows {
		t.Run(c.name, func(t *testing.T) {
			work := t.TempDir()
			db, r := newCancelRunner(t, nil)
			wf := parseWF(t, fmt.Sprintf(c.src, work))
			f, err := r.Fire(wf, workflow.Webhook, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Wait()
			meta := planRerun(t, db, wf, f.ID, false)
			if _, err := r.Fire(parseWF(t, strings.Replace(quickWF, "[echo, first]", `[sleep, "1"]`, 1)), workflow.Webhook, nil); err != nil {
				t.Fatal(err)
			}
			var ids []int64
			for range 2 {
				f, err := r.FireMeta(wf, meta, nil)
				if err != nil || f.Status != triggers.Queued {
					t.Fatalf("the rerun: %+v, %v", f, err)
				}
				ids = append(ids, f.ID)
			}
			r.Wait()
			// Not waiting, for comparison.
			f, err = r.FireMeta(wf, meta, nil)
			if err != nil || f.Status != out.Running {
				t.Fatalf("the rerun: %+v, %v", f, err)
			}
			r.Wait()
			describe := func(id int64) string {
				run, err := db.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				var b strings.Builder
				fmt.Fprintln(&b, run.Status, run.Error)
				for _, s := range run.Steps {
					fmt.Fprintln(&b, s.Name, s.Kind, s.Status, s.Attempt, s.Attempts, s.Input, s.Output, s.Error)
					if s.Started.Before(run.Started) || s.Started.Add(s.Duration).After(run.Finished) {
						t.Errorf("run %d: step %s started %v and took %v, outside its run, %v to %v", id, s.Name, s.Started, s.Duration, run.Started, run.Finished)
					}
					if s.Status == out.Failed && s.Attempt == 0 {
						t.Errorf("run %d: step %s has no attempt", id, s.Name)
					}
				}
				return b.String()
			}
			want := describe(f.ID)
			if !strings.Contains(want, "send command failed 1") {
				t.Fatalf("the rerun that did not wait:\n%s", want)
			}
			for _, id := range ids {
				if got := describe(id); got != want {
					t.Errorf("run %d waited and holds\n%swant\n%s", id, got, want)
				}
			}
		})
	}
}

// killPoints copies the history, as a kill would leave it, each time the run
// has stored something.
type killPoints struct {
	*store.Recorder
	copy func(point string)
}

func (k *killPoints) RunStarted(res *engine.Result) {
	k.Recorder.RunStarted(res)
	k.copy("the run started")
}

func (k *killPoints) StepStarted(res *engine.Result, s engine.StepResult) {
	k.Recorder.StepStarted(res, s)
	k.copy(s.Name + " started")
}

func (k *killPoints) StepFinished(res *engine.Result, s engine.StepResult) {
	k.Recorder.StepFinished(res, s)
	k.copy(s.Name + " " + s.Status)
}

// Killed after any row of its start, or as its first step starts, a rerun
// keeps what was finished: re-running it does the rest, once. So it is for a
// rerun that waited and for one that starts at once, as onq rerun and onq mcp
// serve do.
func TestKilledAtEachPoint(t *testing.T) {
	for _, c := range killWorkflows {
		for _, waited := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/waited %v", c.name, waited), func(t *testing.T) {
				work, dir := t.TempDir(), t.TempDir()
				db, err := store.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				wf := parseWF(t, fmt.Sprintf(c.src, work))
				ctx := secrets.WithStore(context.Background(), secrets.Map{})
				run := func(db *store.DB, meta store.Meta, rec engine.Recorder) *engine.Result {
					return engine.Run(ctx, wf, nil, engine.Options{FromStep: meta.FromStep, Prior: meta.Prior, Rerun: meta.RerunOf != 0, Recorder: rec})
				}
				red := secrets.NewRedactor(secrets.Map{})
				first := run(db, store.Meta{Trigger: "manual"}, db.Recorder(red, store.Meta{Trigger: "manual"}))
				meta := planRerun(t, db, wf, first.ID, false)

				type point struct {
					name string
					db   *store.DB
				}
				var points []point
				rec := &killPoints{Recorder: db.Recorder(red, meta)}
				rec.copy = func(name string) {
					if _, err := db.Prune(ctx, store.Limits{Keep: 1}); err != nil {
						t.Fatal(err)
					}
					_, at := killed(t, dir)
					points = append(points, point{name, at})
				}
				if waited {
					rec.StartAt(engine.ResumeSteps(wf, meta.FromStep, meta.Prior, time.Now(), out.Running, ""))
					if _, err := rec.ReserveQueued(wf.Slug, nil, time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				id := run(db, meta, rec).ID // send still fails: it does nothing new
				if len(points) < 5 {
					t.Fatalf("%d points", len(points))
				}
				if err := os.WriteFile(filepath.Join(work, "ready"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				log := filepath.Join(work, "log")
				before, err := os.ReadFile(log)
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range points {
					if err := os.WriteFile(log, before, 0o600); err != nil {
						t.Fatal(err)
					}
					meta := planRerun(t, p.db, wf, id, false)
					if res := run(p.db, meta, p.db.Recorder(red, meta)); res.Status != out.OK {
						t.Errorf("killed when %s: the rerun is %s: %s", p.name, res.Status, res.Error)
					}
					if b, err := os.ReadFile(log); err != nil || strings.Join(strings.Fields(string(b)), " ") != c.log {
						t.Errorf("killed when %s: the steps did %q, %v; want each once", p.name, b, err)
					}
				}
			})
		}
	}
}
