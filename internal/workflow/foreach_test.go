package workflow

import (
	"fmt"
	"strings"
	"testing"
)

func TestForEachParse(t *testing.T) {
	t.Run("valid expression and max_parallel with item and index", func(t *testing.T) {
		src := `name: Fan out
on:
  webhook:
    path: /hooks/fanout
steps:
  - name: notify
    for_each: ${trigger.body.users}
    max_parallel: 4
    command:
      argv: [echo, "${index}:${item.name}"]
  - name: summary
    command:
      argv: [echo, "${steps.notify.count} ${steps.notify.results[0].stdout}"]
`
		wf, errs := Parse("fanout.yaml", []byte(src), nil)
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if wf.Steps[0].ForEach == nil {
			t.Fatalf("expected ForEach to be set")
		}
		if wf.Steps[0].MaxParallel != 4 {
			t.Fatalf("MaxParallel = %d, want 4", wf.Steps[0].MaxParallel)
		}
	})

	t.Run("valid literal YAML list", func(t *testing.T) {
		src := `name: Literal list
on:
  webhook:
    path: /hooks/literal
steps:
  - name: ping
    for_each: [us-east, us-west, "${trigger.body.extra}"]
    command:
      argv: [echo, "${index}=${item}"]
`
		wf, errs := Parse("literal.yaml", []byte(src), nil)
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if wf.Steps[0].ForEach == nil {
			t.Fatalf("expected ForEach to be set")
		}
	})

	t.Run("valid in on_failure", func(t *testing.T) {
		src := `name: Notify on failure
on:
  webhook:
    path: /hooks/fail
steps:
  - name: work
    command:
      argv: [echo, ok]
on_failure:
  - name: alert
    for_each: [ops, dev]
    command:
      argv: [echo, "${item}: ${run.error}"]
`
		_, errs := Parse("fail.yaml", []byte(src), nil)
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
	})

	t.Run("max_parallel without for_each rejected", func(t *testing.T) {
		src := `name: Bad parallel
on:
  webhook:
    path: /hooks/bad
steps:
  - name: say
    max_parallel: 2
    command:
      argv: [echo, hi]
`
		_, errs := Parse("bad.yaml", []byte(src), nil)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "only applies with for_each") {
			t.Fatalf("got errs %v", errs)
		}
	})

	t.Run("max_parallel bounds rejected", func(t *testing.T) {
		for _, val := range []string{"0", "-1", "21", "fast"} {
			src := fmt.Sprintf(`name: Bad parallel
on:
  webhook:
    path: /hooks/bad
steps:
  - name: say
    for_each: [a, b]
    max_parallel: %s
    command:
      argv: [echo, "${item}"]
`, val)
			_, errs := Parse("bad.yaml", []byte(src), nil)
			if len(errs) != 1 {
				t.Fatalf("val=%s: got errs %v", val, errs)
			}
		}
	})

	t.Run("for_each on stop and respond rejected", func(t *testing.T) {
		for _, body := range []string{
			"stop: done",
			"respond:\n      body: ok",
		} {
			src := fmt.Sprintf(`name: Bad kind
on:
  webhook:
    path: /hooks/bad
steps:
  - name: bad
    for_each: [a, b]
    %s
`, body)
			_, errs := Parse("bad.yaml", []byte(src), nil)
			if len(errs) == 0 || !strings.Contains(errs[0].Message, "cannot be used on a") {
				t.Fatalf("body=%q: got errs %v", body, errs)
			}
		}
	})

	t.Run("for_each non-list expression rejected", func(t *testing.T) {
		src := `name: Non-list expr
on:
  webhook:
    path: /hooks/bad
steps:
  - name: first
    command:
      argv: [echo, hi]
  - name: second
    for_each: ${steps.first.exit_code}
    command:
      argv: [echo, "${item}"]
`
		_, errs := Parse("bad.yaml", []byte(src), nil)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "must give a list") {
			t.Fatalf("got errs %v", errs)
		}
	})

	t.Run("for_each literal text or map rejected", func(t *testing.T) {
		for _, val := range []string{`"hello"`, `{a: 1}`, `42`} {
			src := fmt.Sprintf(`name: Bad value
on:
  webhook:
    path: /hooks/bad
steps:
  - name: say
    for_each: %s
    command:
      argv: [echo, "${item}"]
`, val)
			_, errs := Parse("bad.yaml", []byte(src), nil)
			if len(errs) != 1 || !strings.Contains(errs[0].Message, "must be a list or one expression") {
				t.Fatalf("val=%s: got errs %v", val, errs)
			}
		}
	})

	t.Run("for_each literal list exceeding limit rejected", func(t *testing.T) {
		var items []string
		for i := 0; i <= MaxForEachItems; i++ {
			items = append(items, fmt.Sprintf("item_%d", i))
		}
		src := fmt.Sprintf(`name: Too many
on:
  webhook:
    path: /hooks/bad
steps:
  - name: say
    for_each: [%s]
    command:
      argv: [echo, "${item}"]
`, strings.Join(items, ", "))
		_, errs := Parse("bad.yaml", []byte(src), nil)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "at most") {
			t.Fatalf("got errs %v", errs)
		}
	})

	t.Run("item and index not allowed outside for_each step config", func(t *testing.T) {
		src := `name: Scope check
on:
  webhook:
    path: /hooks/bad
steps:
  - name: plain
    command:
      argv: [echo, "${item}"]
  - name: in_if
    if: ${item == "a"}
    for_each: [a, b]
    command:
      argv: [echo, "${item}"]
`
		_, errs := Parse("bad.yaml", []byte(src), nil)
		if len(errs) != 2 {
			t.Fatalf("expected 2 scope errors, got %v", errs)
		}
		for _, e := range errs {
			if !strings.Contains(e.Message, `unknown name "item"`) {
				t.Fatalf("unexpected error: %v", e)
			}
		}
	})

	t.Run("downstream step validates for_each outputs", func(t *testing.T) {
		src := `name: Output check
on:
  webhook:
    path: /hooks/out
steps:
  - name: loop
    for_each: [a, b]
    command:
      argv: [echo, "${item}"]
  - name: bad_ref
    command:
      argv: [echo, "${steps.loop.stdout}"]
`
		_, errs := Parse("bad.yaml", []byte(src), nil)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, `for_each steps give count and results`) {
			t.Fatalf("got errs %v", errs)
		}
	})
}
