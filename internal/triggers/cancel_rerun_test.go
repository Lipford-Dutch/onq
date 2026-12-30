package triggers_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// A rerun cancelled before its first step keeps where it was going to start
// and what it was going to reuse: re-running it does no finished work again.
func TestCancelledRerunKeepsItsStart(t *testing.T) {
	const two = `
name: Job
overlap: queue
on:
  webhook: {path: /hooks/job}
steps:
  - name: charge
    command: {argv: [sh, -c, "echo charged >> %[1]s/log"]}
  - name: send
    command: {argv: [sh, -c, "test -e %[1]s/ready && echo sent >> %[1]s/log"]}
`
	const items = `
name: Job
overlap: queue
on:
  webhook: {path: /hooks/job}
steps:
  - name: send
    for_each: ${["charged", "sent"]}
    command: {argv: [sh, -c, "test $0 = charged -o -e %[1]s/ready && echo $0 >> %[1]s/log", "${item}"]}
`
	const retried = `
name: Job
overlap: queue
on:
  webhook: {path: /hooks/job}
steps:
  - name: send
    for_each: ${["charged", "again", "sent", "last"]}
    retry: {attempts: 2, delay: 1ms}
    command: {argv: [sh, -c, "test $0 = charged -o $0 = again -o -e %[1]s/ready && echo $0 >> %[1]s/log", "${item}"]}
`
	// Each way cancels a rerun fired with meta before a step of it runs, and
	// returns its id.
	type way struct {
		name string
		do   func(t *testing.T, r *triggers.Runner, clock *gateClock, wf *workflow.Workflow, meta store.Meta) int64
	}
	at := func(now int) func(*testing.T, *triggers.Runner, *gateClock, *workflow.Workflow, store.Meta) int64 {
		return func(t *testing.T, r *triggers.Runner, clock *gateClock, wf *workflow.Workflow, meta store.Meta) int64 {
			reached, release := clock.block(now)
			f, err := r.FireMeta(wf, meta, nil)
			if err != nil {
				t.Fatal(err)
			}
			<-reached
			if !r.Cancel(f.ID, "keith") {
				t.Error("Cancel returned false")
			}
			release()
			return f.ID
		}
	}
	behind := func(cancel func(r *triggers.Runner, clock *gateClock, id int64, finish func())) func(*testing.T, *triggers.Runner, *gateClock, *workflow.Workflow, store.Meta) int64 {
		return func(t *testing.T, r *triggers.Runner, clock *gateClock, wf *workflow.Workflow, meta store.Meta) int64 {
			finishing, goOn := make(chan struct{}), make(chan struct{})
			first := true
			r.SetOnFinish(func(*workflow.Workflow, string, *engine.Result) {
				if first {
					first = false
					close(finishing)
					<-goOn
				}
			})
			quick := parseWF(t, quickWF)
			if _, err := r.Fire(quick, workflow.Webhook, nil); err != nil {
				t.Fatal(err)
			}
			<-finishing
			f, err := r.FireMeta(wf, meta, nil)
			if err != nil || f.Status != triggers.Queued {
				t.Fatalf("the rerun: %+v, %v", f, err)
			}
			cancel(r, clock, f.ID, func() { close(goOn) })
			return f.ID
		}
	}
	ways := []way{
		{"fresh", at(2)},
		{"after a queue", behind(func(r *triggers.Runner, clock *gateClock, id int64, finish func()) {
			reached, release := clock.block(1)
			finish()
			<-reached
			r.Cancel(id, "keith")
			release()
		})},
		{"in the queue", behind(func(r *triggers.Runner, _ *gateClock, id int64, finish func()) {
			r.Cancel(id, "keith")
			finish()
		})},
	}
	for _, c := range []struct {
		name, src string
		ways      []way
		steps     string // of the cancelled rerun
		log       string // what the steps did, each once
	}{
		{"steps", two, ways, "charge reused, send cancelled", "charged sent"},
		// The step's own first Now, or the one that notes what is reused.
		{"for_each", items, append([]way{{"as the step starts", at(3)}}, ways...), "send cancelled", "charged sent"},
		{"for_each with retry", retried, append([]way{{"as the step starts", at(3)}}, ways...), "send cancelled", "charged again sent last"},
	} {
		for _, w := range c.ways {
			t.Run(c.name+"/"+w.name, func(t *testing.T) {
				dir := t.TempDir()
				clock := &gateClock{}
				db, r := newCancelRunner(t, clock)
				wf := parseWF(t, fmt.Sprintf(c.src, dir))
				ctx := secrets.WithStore(context.Background(), secrets.Map{})
				plan := func(id int64) store.Meta {
					t.Helper()
					old, err := db.Get(id)
					if err != nil {
						t.Fatal(err)
					}
					meta, err := api.PlanRerun(ctx, old, wf, "", false, old.Payload)
					if err != nil {
						t.Fatal(err)
					}
					if meta.FromStep != "send" {
						t.Errorf("the rerun of run %d starts at %q, want send", id, meta.FromStep)
					}
					meta.Trigger = "manual"
					return meta
				}
				f, err := r.Fire(wf, workflow.Webhook, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Wait()
				if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0o600); err != nil {
					t.Fatal(err)
				}

				// Twice, each time with the run before it gone from the history.
				id := f.ID
				for range 2 {
					id = w.do(t, r, clock, wf, plan(id))
					r.Wait()
					if _, err := db.Prune(ctx, store.Limits{Keep: 1}); err != nil {
						t.Fatal(err)
					}
					got, err := db.Get(id)
					if err != nil {
						t.Fatal(err)
					}
					var steps []string
					for _, s := range got.Steps {
						steps = append(steps, s.Name+" "+s.Status)
						if s.Started.Before(got.Started) || s.Started.Add(s.Duration).After(got.Finished) {
							t.Errorf("step %s started %v and took %v, outside its run, %v to %v", s.Name, s.Started, s.Duration, got.Started, got.Finished)
						}
					}
					if s := strings.Join(steps, ", "); got.Status != out.Cancelled || got.CancelledBy != "keith" || s != c.steps {
						t.Errorf("the cancelled rerun is %s by %q with steps %q, want %q", got.Status, got.CancelledBy, s, c.steps)
					}
					if c.src == retried {
						// What ran in this run: nothing. What is finished: two items.
						o, _ := got.Steps[0].Output.(map[string]any)
						if a, s := fmt.Sprint(o["attempts"]), fmt.Sprint(o["statuses"]); a != "[0 0 0 0]" || s != "[ok ok not reached not reached]" {
							t.Errorf("attempts %s, statuses %s", a, s)
						}
					}
				}

				last, err := r.FireMeta(wf, plan(id), nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Wait()
				if got, err := db.Get(last.ID); err != nil || got.Status != out.OK {
					t.Errorf("the last rerun: %+v, %v", got, err)
				}
				log, err := os.ReadFile(filepath.Join(dir, "log"))
				if err != nil || strings.Join(strings.Fields(string(log)), " ") != c.log {
					t.Errorf("the steps did %q, %v; want each once", log, err)
				}
			})
		}
	}
}

// The same holds for a rerun that OnQ stops before its first step, also when
// the workflow has on_failure steps, which run then.
func TestStoppedRerunKeepsItsStart(t *testing.T) {
	const src = `
name: Job
overlap: queue
on:
  webhook: {path: /hooks/job}
steps:
  - name: charge
    command: {argv: [sh, -c, "echo charged >> %[1]s/log"]}
  - name: send
    for_each: ${["a", "b"]}
    retry: {attempts: 2, delay: 1ms}
    command: {argv: [sh, -c, "test $0 = a -o -e %[1]s/ready && echo $0 >> %[1]s/log", "${item}"]}
`
	const cleanup = `
on_failure:
  - name: cleanup
    command: {argv: [echo, cleaned]}
`
	for name, c := range map[string]struct {
		src, steps string
		queued     bool
	}{
		"queued":                 {src, "charge reused, send failed", true},
		"queued with on_failure": {src + cleanup, "charge reused, send failed, cleanup ok", true},
		"just started":           {src + cleanup, "charge reused, send failed, cleanup ok", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			db, r := newCancelRunner(t, nil)
			wf := parseWF(t, fmt.Sprintf(c.src, dir))
			ctx := secrets.WithStore(context.Background(), secrets.Map{})
			plan := func(id int64) store.Meta {
				t.Helper()
				old, err := db.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				meta, err := api.PlanRerun(ctx, old, wf, "", false, old.Payload)
				if err != nil {
					t.Fatal(err)
				}
				if meta.FromStep != "send" {
					t.Errorf("the rerun of run %d starts at %q, want send", id, meta.FromStep)
				}
				meta.Trigger = "manual"
				return meta
			}
			f, err := r.Fire(wf, workflow.Webhook, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Wait()
			meta := plan(f.ID)

			if c.queued {
				if _, err := r.Fire(parseWF(t, strings.Replace(quickWF, "[echo, first]", `[sleep, "30"]`, 1)), workflow.Webhook, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				// With one processor the rerun's goroutine has not begun yet.
				defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
			}
			f, err = r.FireMeta(wf, meta, nil)
			if err != nil || (f.Status == triggers.Queued) != c.queued {
				t.Fatalf("the rerun: %+v, %v", f, err)
			}
			r.Kill()
			r.Stop(0)
			got, err := db.Get(f.ID)
			if err != nil {
				t.Fatal(err)
			}
			var steps []string
			for _, s := range got.Steps {
				steps = append(steps, s.Name+" "+s.Status)
				if s.Started.Before(got.Started) || s.Started.Add(s.Duration).After(got.Finished) {
					t.Errorf("step %s started %v and took %v, outside its run, %v to %v", s.Name, s.Started, s.Duration, got.Started, got.Finished)
				}
				if s.Name == "send" {
					o, _ := s.Output.(map[string]any)
					if a, st := fmt.Sprint(o["attempts"]), fmt.Sprint(o["statuses"]); a != "[0 0]" || st != "[ok not reached]" {
						t.Errorf("attempts %s, statuses %s", a, st)
					}
				}
			}
			if s := strings.Join(steps, ", "); got.Status != out.Failed || got.Error != "onq stopped before the run started" || s != c.steps {
				t.Errorf("the stopped rerun is %s (%s) with steps %q, want %q", got.Status, got.Error, s, c.steps)
			}

			if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			next := triggers.NewRunner(context.Background(), db, nil, secrets.Map{}, triggers.NewLogger(os.Stderr, nil), nil, 2, 10)
			last, err := next.FireMeta(wf, plan(f.ID), nil)
			if err != nil {
				t.Fatal(err)
			}
			next.Wait()
			if got, err := db.Get(last.ID); err != nil || got.Status != out.OK {
				t.Errorf("the last rerun: %+v, %v", got, err)
			}
			log, err := os.ReadFile(filepath.Join(dir, "log"))
			if err != nil || strings.Join(strings.Fields(string(log)), " ") != "charged a b" {
				t.Errorf("the steps did %q, %v; want each once", log, err)
			}
		})
	}
}
