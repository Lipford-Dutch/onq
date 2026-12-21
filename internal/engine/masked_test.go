package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
)

// A re-run whose stored payload holds a value history did not keep never
// hands it to a step: the step that reads it fails, naming the field; a
// step that does not read it runs; a run that is not a re-run, or a new
// payload, is not affected.
func TestRerunNeverPassesAMaskedValue(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "sent")
	wf := parse(t, `
name: Hdr
on: {webhook: {path: /hooks/hdr}}
steps:
  - name: first
    command: {argv: [sh, -c, 'echo first >> `+log+`']}
  - name: send
    command: {argv: [sh, -c, 'echo "K=$0" >> `+log+`', '${trigger.headers["x-api-key"]}']}
`, nil)
	stored := map[string]any{"headers": map[string]any{"x-api-key": "•••• (not stored)", "x-sig": "•••• (not stored)"}, "body": map[string]any{}}

	res := engine.Run(context.Background(), wf, stored, engine.Options{Rerun: true})
	if res.Status != out.Failed || len(res.Steps) != 2 || res.Steps[0].Status != out.OK {
		t.Fatalf("rerun: %s %+v", res.Status, res.Steps)
	}
	want := `step "send": its input uses a value the history did not keep (trigger.headers["x-api-key"]): re-run with a payload that has it (` + "`--payload <file>`)"
	if res.Error != want {
		t.Errorf("error %q\nwant  %q", res.Error, want)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "K=") {
		t.Fatalf("the masked value reached the step: %q", b)
	}

	// With a payload that has the value, the step runs.
	fresh := map[string]any{"headers": map[string]any{"x-api-key": "realkey-ABCDEF-123"}}
	if res := engine.Run(context.Background(), wf, fresh, engine.Options{Rerun: true}); res.Status != out.OK {
		t.Fatalf("rerun with a new payload: %s %s", res.Status, res.Error)
	}

	// A masked header no step reads does not stop a re-run.
	quiet := parse(t, `
name: Quiet
on: {webhook: {path: /hooks/q}}
steps:
  - name: echo
    command: {argv: [echo, '${trigger.body.word}']}
`, nil)
	stored["body"] = map[string]any{"word": "hi"}
	if res := engine.Run(context.Background(), quiet, stored, engine.Options{Rerun: true}); res.Status != out.OK {
		t.Fatalf("rerun not reading the masked header: %s %s", res.Status, res.Error)
	}
}

func TestMaskedFields(t *testing.T) {
	p := map[string]any{
		"headers": map[string]any{"x-api-key": "•••• (not stored)", "ok": "fine"},
		"query":   map[string]any{"token": "•••• ${secrets.api}"},
		"body":    map[string]any{"list": []any{"a", "x •••• ${secrets.b} y"}},
	}
	got := strings.Join(engine.MaskedFields(p), " ")
	if got != `trigger.body.list[1] trigger.headers["x-api-key"] trigger.query.token` {
		t.Errorf("MaskedFields = %s", got)
	}
	if engine.MaskedFields(map[string]any{"body": map[string]any{}}) != nil {
		t.Error("masked fields in a clean payload")
	}
}
