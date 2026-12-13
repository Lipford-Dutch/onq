package engine_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func TestForEachSequentialAndDownstream(t *testing.T) {
	wf, errs := workflow.Parse("fanout.yaml", []byte(`
name: Sequential fan-out
on:
  webhook: {path: /hooks/fanout}
steps:
  - name: greet
    for_each: ${trigger.body.names}
    command:
      argv: [echo, "${index}:${item}"]
  - name: summarize
    command:
      argv: [echo, "count=${steps.greet.count} first=${steps.greet.results[0].stdout}"]
`), nil)
	if len(errs) != 0 {
		t.Fatalf("parse errs: %v", errs)
	}
	res := engine.Run(context.Background(), wf, map[string]any{
		"body": map[string]any{"names": []any{"alice", "bob", "carol"}},
	}, engine.Options{})
	if res.Status != out.OK {
		t.Fatalf("status = %s, err = %s", res.Status, res.Error)
	}
	if len(res.Steps) != 2 {
		t.Fatalf("steps = %d, want 2", len(res.Steps))
	}
	greetOut := res.Steps[0].Output.(map[string]any)
	if greetOut["count"] != int64(3) {
		t.Fatalf("count = %v, want 3", greetOut["count"])
	}
	results := greetOut["results"].([]any)
	if len(results) != 3 {
		t.Fatalf("len(results) = %d, want 3", len(results))
	}
	for i, want := range []string{"0:alice\n", "1:bob\n", "2:carol\n"} {
		got := results[i].(map[string]any)["stdout"].(string)
		if got != want {
			t.Fatalf("results[%d].stdout = %q, want %q", i, got, want)
		}
	}
	sumOut := res.Steps[1].Output.(map[string]any)["stdout"].(string)
	if !strings.Contains(sumOut, "count=3") || !strings.Contains(sumOut, "first=0:alice") {
		t.Fatalf("unexpected summary stdout: %q", sumOut)
	}
}

func TestForEachEmptyListAndIfSkip(t *testing.T) {
	wf, errs := workflow.Parse("empty.yaml", []byte(`
name: Empty and skipped
on:
  webhook: {path: /hooks/empty}
steps:
  - name: empty_loop
    for_each: ${trigger.body.items}
    command:
      argv: [echo, "${item}"]
  - name: skipped_loop
    if: ${steps.empty_loop.count > 0}
    for_each: ${trigger.body.items}
    command:
      argv: [echo, "${item}"]
`), nil)
	if len(errs) != 0 {
		t.Fatalf("parse errs: %v", errs)
	}
	res := engine.Run(context.Background(), wf, map[string]any{
		"body": map[string]any{"items": []any{}},
	}, engine.Options{})
	if res.Status != out.OK {
		t.Fatalf("status = %s, err = %s", res.Status, res.Error)
	}
	if res.Steps[0].Status != out.OK {
		t.Fatalf("step 0 status = %s, want ok", res.Steps[0].Status)
	}
	outMap := res.Steps[0].Output.(map[string]any)
	if outMap["count"] != int64(0) || len(outMap["results"].([]any)) != 0 {
		t.Fatalf("unexpected empty output: %+v", outMap)
	}
	if res.Steps[1].Status != out.Skipped {
		t.Fatalf("step 1 status = %s, want skipped", res.Steps[1].Status)
	}
}

func TestForEachRuntimeErrors(t *testing.T) {
	t.Run("non-list runtime value fails", func(t *testing.T) {
		wf, errs := workflow.Parse("nonlist.yaml", []byte(`
name: Non-list
on:
  webhook: {path: /hooks/nonlist}
steps:
  - name: loop
    for_each: ${trigger.body.items}
    command:
      argv: [echo, "${item}"]
`), nil)
		if len(errs) != 0 {
			t.Fatalf("parse errs: %v", errs)
		}
		res := engine.Run(context.Background(), wf, map[string]any{
			"body": map[string]any{"items": "not-a-list"},
		}, engine.Options{})
		if res.Status != out.Failed || !strings.Contains(res.Error, "for_each: must give a list, got text") {
			t.Fatalf("got status=%s err=%q", res.Status, res.Error)
		}
	})

	t.Run("exceeding MaxForEachItems fails", func(t *testing.T) {
		wf, errs := workflow.Parse("toomany.yaml", []byte(`
name: Too many
on:
  webhook: {path: /hooks/toomany}
steps:
  - name: loop
    for_each: ${trigger.body.items}
    command:
      argv: [echo, "${item}"]
`), nil)
		if len(errs) != 0 {
			t.Fatalf("parse errs: %v", errs)
		}
		items := make([]any, workflow.MaxForEachItems+1)
		for i := range items {
			items[i] = i
		}
		res := engine.Run(context.Background(), wf, map[string]any{
			"body": map[string]any{"items": items},
		}, engine.Options{})
		if res.Status != out.Failed || !strings.Contains(res.Error, "at most 100 are allowed") {
			t.Fatalf("got status=%s err=%q", res.Status, res.Error)
		}
	})
}

type probeKind struct {
	mu       sync.Mutex
	inFlight int
	maxSeen  int
	attempts map[string]int
	failOnce map[string]bool
	failPerm map[string]bool
	delay    time.Duration
	delays   map[string]time.Duration
}

func (p *probeKind) Check(cfg *steps.Node) []steps.FieldError { return nil }
func (p *probeKind) Outputs() map[string]steps.Type           { return map[string]steps.Type{"val": steps.Text} }
func (p *probeKind) Run(ctx context.Context, input any) (any, error) {
	m := input.(map[string]any)
	key := fmt.Sprint(m["key"])

	p.mu.Lock()
	p.inFlight++
	if p.inFlight > p.maxSeen {
		p.maxSeen = p.inFlight
	}
	if p.attempts == nil {
		p.attempts = map[string]int{}
	}
	p.attempts[key]++
	attempt := p.attempts[key]
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		p.inFlight--
		p.mu.Unlock()
	}()

	d := p.delay
	if custom, ok := p.delays[key]; ok {
		d = custom
	}
	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p.failPerm[key] {
		return nil, fmt.Errorf("permanent failure on %s", key)
	}
	if p.failOnce[key] && attempt == 1 {
		return nil, fmt.Errorf("transient failure on %s", key)
	}
	return map[string]any{"val": "done:" + key}, nil
}

var (
	probeOnce sync.Once
	probeInst *probeKind
)

func registerProbe() *probeKind {
	probeOnce.Do(func() {
		probeInst = &probeKind{}
		steps.Register("foreach_probe", probeInst)
	})
	probeInst.mu.Lock()
	probeInst.inFlight = 0
	probeInst.maxSeen = 0
	probeInst.attempts = map[string]int{}
	probeInst.failOnce = map[string]bool{}
	probeInst.failPerm = map[string]bool{}
	probeInst.delay = 0
	probeInst.delays = map[string]time.Duration{}
	probeInst.mu.Unlock()
	return probeInst
}

func TestForEachParallelOrderBoundsRetryAndFailFast(t *testing.T) {
	t.Run("bounded concurrency and order preservation", func(t *testing.T) {
		p := registerProbe()
		p.delay = 25 * time.Millisecond
		p.failOnce = map[string]bool{"b": true}

		wf, errs := workflow.Parse("par.yaml", []byte(`
name: Parallel fan-out
on:
  webhook: {path: /hooks/par}
steps:
  - name: work
    for_each: [a, b, c, d, e, f]
    max_parallel: 3
    retry: {attempts: 2, delay: 1ms}
    foreach_probe:
      key: ${item}
`), nil)
		if len(errs) != 0 {
			t.Fatalf("parse errs: %v", errs)
		}
		res := engine.Run(context.Background(), wf, map[string]any{}, engine.Options{})
		if res.Status != out.OK {
			t.Fatalf("status = %s, err = %s", res.Status, res.Error)
		}
		if p.maxSeen > 3 {
			t.Fatalf("max concurrent = %d, exceeded max_parallel 3", p.maxSeen)
		}
		if p.maxSeen < 2 {
			t.Fatalf("max concurrent = %d, expected parallel execution", p.maxSeen)
		}
		if p.attempts["b"] != 2 || p.attempts["a"] != 1 {
			t.Fatalf("expected only item b to retry: attempts=%v", p.attempts)
		}
		results := res.Steps[0].Output.(map[string]any)["results"].([]any)
		for i, want := range []string{"done:a", "done:b", "done:c", "done:d", "done:e", "done:f"} {
			got := results[i].(map[string]any)["val"].(string)
			if got != want {
				t.Fatalf("results[%d] = %q, want %q", i, got, want)
			}
		}
	})

	t.Run("parallel fail-fast reports failing item index", func(t *testing.T) {
		p := registerProbe()
		p.delay = 30 * time.Millisecond
		p.delays = map[string]time.Duration{"a": 1 * time.Millisecond, "b": 15 * time.Millisecond}
		p.failPerm = map[string]bool{"b": true}

		wf, errs := workflow.Parse("parfail.yaml", []byte(`
name: Parallel fail-fast
on:
  webhook: {path: /hooks/parfail}
steps:
  - name: work
    for_each: [a, b, c, d, e, f, g, h]
    max_parallel: 2
    foreach_probe:
      key: ${item}
`), nil)
		if len(errs) != 0 {
			t.Fatalf("parse errs: %v", errs)
		}
		res := engine.Run(context.Background(), wf, map[string]any{}, engine.Options{})
		if res.Status != out.Failed {
			t.Fatalf("status = %s, want failed", res.Status)
		}
		if !strings.Contains(res.Error, "item 1: permanent failure on b") {
			t.Fatalf("unexpected error: %q", res.Error)
		}
		// Remaining queued items should not all have run due to fail-fast cancellation.
		if p.attempts["h"] != 0 {
			t.Fatalf("expected fail-fast to skip late item h, attempts=%v", p.attempts)
		}
	})

	t.Run("higher-index failure is not masked by lower-index cancellation", func(t *testing.T) {
		p := registerProbe()
		p.delays = map[string]time.Duration{
			"a": 200 * time.Millisecond,
			"b": 5 * time.Millisecond,
		}
		p.failPerm = map[string]bool{"b": true}

		wf, errs := workflow.Parse("parmask.yaml", []byte(`
name: Parallel error precedence
on:
  webhook: {path: /hooks/parmask}
steps:
  - name: work
    for_each: [a, b, c, d]
    max_parallel: 2
    foreach_probe:
      key: ${item}
`), nil)
		if len(errs) != 0 {
			t.Fatalf("parse errs: %v", errs)
		}
		res := engine.Run(context.Background(), wf, map[string]any{}, engine.Options{})
		if res.Status != out.Failed {
			t.Fatalf("status = %s, want failed", res.Status)
		}
		if !strings.Contains(res.Error, "item 1: permanent failure on b") {
			t.Fatalf("real error masked: got %q", res.Error)
		}
		if strings.Contains(res.Error, "context canceled") {
			t.Fatalf("unexpected context canceled in error: %q", res.Error)
		}
	})
}

func TestForEachRedactsSecretsInStore(t *testing.T) {
	sec := secrets.Map{"api_key": "super-secret-value-1234"}
	wf, errs := workflow.Parse("sec.yaml", []byte(`
name: Secret fan-out
on:
  webhook: {path: /hooks/sec}
steps:
  - name: echo
    for_each: [one, two]
    max_parallel: 2
    command:
      argv: [echo, "${item}:${secrets.api_key}"]
`), sec)
	if len(errs) != 0 {
		t.Fatalf("parse errs: %v", errs)
	}
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rec := db.Recorder(secrets.NewRedactor(sec), store.Meta{Trigger: "manual"})
	res := engine.Run(context.Background(), wf, map[string]any{}, engine.Options{Secrets: sec, Recorder: rec})
	if res.Status != out.OK {
		t.Fatalf("status = %s, err = %s", res.Status, res.Error)
	}
	got, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	outMap := got.Steps[0].Output.(map[string]any)
	results := outMap["results"].([]any)
	for i, r := range results {
		stdout := r.(map[string]any)["stdout"].(string)
		if strings.Contains(stdout, "super-secret-value-1234") {
			t.Fatalf("secret leaked in stored result %d: %q", i, stdout)
		}
		if !strings.Contains(stdout, `•••• ${secrets.api_key}`) {
			t.Fatalf("expected redacted marker in result %d: %q", i, stdout)
		}
	}
}
