package engine_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	_ "github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func TestStepRanBranchRejoinAndFallback(t *testing.T) {
	src := `
name: Branch rejoin
on:
  webhook:
    path: /hooks/branch
steps:
  - name: notify_a
    if: ${trigger.branch == "a"}
    command:
      argv: [sh, -c, "printf 'from-a'"]
  - name: notify_b
    if: ${trigger.branch == "b"}
    command:
      argv: [sh, -c, "printf 'from-b'"]
  - name: guarded_and
    if: ${steps.notify_a.ran && steps.notify_a.stdout == "from-a"}
    command:
      argv: [sh, -c, "printf 'and-ok'"]
  - name: rejoin
    if: ${steps.notify_a.ran || steps.notify_b.ran}
    command:
      argv: [sh, -c, "printf '%s' \"$MSG\""]
      env:
        MSG: "${steps.notify_a.ran ? steps.notify_a.stdout : steps.notify_b.stdout}"
  - name: summary
    command:
      argv: [sh, -c, "printf 'a=%s b=%s r=%s' \"$A\" \"$B\" \"$R\""]
      env:
        A: ${string(steps.notify_a.ran)}
        B: ${string(steps.notify_b.ran)}
        R: "${steps.rejoin.ran ? steps.rejoin.stdout : 'none'}"
`
	wf, errs := workflow.Parse("branch.yaml", []byte(src), secrets.Map{})
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}

	t.Run("branch a", func(t *testing.T) {
		res := engine.Run(context.Background(), wf, map[string]any{"branch": "a"}, engine.Options{})
		if res.Status != out.OK {
			t.Fatalf("status = %s, error = %s", res.Status, res.Error)
		}
		got := stepOutputs(res)
		if got["notify_a"] != "from-a" {
			t.Errorf("notify_a = %q, want from-a", got["notify_a"])
		}
		if got["guarded_and"] != "and-ok" {
			t.Errorf("guarded_and = %q, want and-ok", got["guarded_and"])
		}
		if got["rejoin"] != "from-a" {
			t.Errorf("rejoin = %q, want from-a", got["rejoin"])
		}
		if got["summary"] != "a=true b=false r=from-a" {
			t.Errorf("summary = %q, want a=true b=false r=from-a", got["summary"])
		}
	})

	t.Run("branch b", func(t *testing.T) {
		res := engine.Run(context.Background(), wf, map[string]any{"branch": "b"}, engine.Options{})
		if res.Status != out.OK {
			t.Fatalf("status = %s, error = %s", res.Status, res.Error)
		}
		got := stepOutputs(res)
		if _, ran := got["guarded_and"]; ran {
			t.Errorf("guarded_and ran unexpectedly: %q", got["guarded_and"])
		}
		if got["rejoin"] != "from-b" {
			t.Errorf("rejoin = %q, want from-b", got["rejoin"])
		}
		if got["summary"] != "a=false b=true r=from-b" {
			t.Errorf("summary = %q, want a=false b=true r=from-b", got["summary"])
		}
	})

	t.Run("neither branch", func(t *testing.T) {
		res := engine.Run(context.Background(), wf, map[string]any{"branch": "none"}, engine.Options{})
		if res.Status != out.OK {
			t.Fatalf("status = %s, error = %s", res.Status, res.Error)
		}
		got := stepOutputs(res)
		if _, ran := got["rejoin"]; ran {
			t.Errorf("rejoin ran unexpectedly: %q", got["rejoin"])
		}
		if got["summary"] != "a=false b=false r=none" {
			t.Errorf("summary = %q, want a=false b=false r=none", got["summary"])
		}
	})
}

func TestStepRanOnFailureAndUnreached(t *testing.T) {
	src := `
name: On failure ran
on:
  webhook:
    path: /hooks/fail
steps:
  - name: first
    command:
      argv: [sh, -c, "printf 'ok'"]
  - name: boom
    command:
      argv: [sh, -c, "exit 1"]
  - name: never
    command:
      argv: [sh, -c, "printf 'never'"]
on_failure:
  - name: report
    command:
      argv: [sh, -c, "printf 'first=%s boom=%s never=%s' \"$F\" \"$B\" \"$N\""]
      env:
        F: ${string(steps.first.ran)}
        B: ${string(steps.boom.ran)}
        N: ${string(steps.never.ran)}
`
	wf, errs := workflow.Parse("fail.yaml", []byte(src), secrets.Map{})
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	res := engine.Run(context.Background(), wf, map[string]any{}, engine.Options{})
	if res.Status != out.Failed {
		t.Fatalf("status = %s, want failed", res.Status)
	}
	got := stepOutputs(res)
	if got["report"] != "first=true boom=false never=false" {
		t.Errorf("report = %q, want first=true boom=false never=false", got["report"])
	}
}

func TestStepRanValidation(t *testing.T) {
	// Type mismatch: comparing bool ran with string must fail validation.
	src := `
name: Bad ran type
on:
  webhook:
    path: /hooks/bad
steps:
  - name: a
    command:
      argv: [echo, hi]
  - name: b
    if: ${steps.a.ran == "true"}
    command:
      argv: [echo, bye]
`
	_, errs := workflow.Parse("bad.yaml", []byte(src), secrets.Map{})
	if len(errs) == 0 || !strings.Contains(errs[0].Message, "cannot compare true or false with text") {
		t.Fatalf("want type error comparing ran with text, got: %v", errs)
	}

	// for_each step also exposes .ran
	feSrc := `
name: ForEach ran
on:
  webhook:
    path: /hooks/fe
steps:
  - name: loop
    if: false
    for_each: ["x"]
    command:
      argv: [echo, "${item}"]
  - name: after
    command:
      argv: [sh, -c, "printf '%s' \"$R\""]
      env:
        R: "${steps.loop.ran ? string(steps.loop.count) : 'skipped'}"
`
	wf, errs := workflow.Parse("fe.yaml", []byte(feSrc), secrets.Map{})
	if len(errs) > 0 {
		t.Fatalf("unexpected parse errors for for_each .ran: %v", errs)
	}
	res := engine.Run(context.Background(), wf, map[string]any{}, engine.Options{})
	if res.Status != out.OK {
		t.Fatalf("status = %s, error = %s", res.Status, res.Error)
	}
	if got := stepOutputs(res)["after"]; got != "skipped" {
		t.Errorf("after = %q, want skipped", got)
	}
}

func stepOutputs(res *engine.Result) map[string]string {
	m := map[string]string{}
	for _, s := range res.Steps {
		if s.Status == out.OK {
			if outMap, ok := s.Output.(map[string]any); ok {
				if stdout, ok := outMap["stdout"].(string); ok {
					m[s.Name] = stdout
				}
			}
		}
	}
	return m
}
