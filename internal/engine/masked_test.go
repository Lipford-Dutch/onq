package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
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
	ctx := secrets.WithStore(context.Background(), secrets.Map{"api": "api-value-long", "b": "b-value-long"})
	got := strings.Join(engine.MaskedFields(ctx, p), " ")
	if got != `trigger.body.list[1] trigger.headers["x-api-key"] trigger.query.token` {
		t.Errorf("MaskedFields = %s", got)
	}
	if engine.MaskedFields(ctx, map[string]any{"body": map[string]any{}}) != nil {
		t.Error("masked fields in a clean payload")
	}
}

// The mark of a redacted secret counts only when there is such a secret:
// else it is text a caller sent, which history kept, and a re-run reads it.
func TestRerunSecretMarkNeedsTheSecret(t *testing.T) {
	wf := parse(t, `
name: Note
on: {webhook: {path: /hooks/note}}
steps:
  - name: say
    command: {argv: [echo, '${trigger.body.note}']}
`, nil)
	payload := map[string]any{"body": map[string]any{"note": "•••• ${secrets.foo}"}}
	res := engine.Run(context.Background(), wf, payload, engine.Options{Rerun: true, Secrets: secrets.Map{"foo": "foo-value-long"}})
	if res.Status != out.Failed || !strings.Contains(res.Error, `its input uses a value the history did not keep (trigger.body.note)`) {
		t.Errorf("with secret foo: %s %s", res.Status, res.Error)
	}
	res = engine.Run(context.Background(), wf, payload, engine.Options{Rerun: true, Secrets: secrets.Map{"bar": "bar-value-long"}})
	if res.Status != out.OK {
		t.Errorf("without secret foo: %s %s", res.Status, res.Error)
	}
}

// The masked-value rule goes by what an expression reads, not by the text
// it gives: a transformed value is still refused (N1), an if that reads it
// is refused (N7), a for_each list that reads it is refused with the field
// named (W-b), each item's input is checked (W-a), an on_failure step that
// reads it fails (N8), and text that merely looks like the mask is not
// refused (N6).
func TestRerunMaskedByDependence(t *testing.T) {
	stored := func() map[string]any {
		return map[string]any{
			"headers": map[string]any{"x-api-key": "•••• (not stored)", "x-list": "•••• (not stored)"},
			"body":    map[string]any{"note": "n", "sent": "•••• (not stored)", "items": []any{"a", "b"}},
		}
	}
	cases := []struct {
		name, steps string
		fail        string // "" when the rerun runs ok
	}{
		{"base64", `
  - name: send
    command: {argv: [echo, '${"Basic " + base64.encode(bytes("user:" + trigger.headers["x-api-key"]))}']}`,
			`step "send": its input uses a value the history did not keep (trigger.headers["x-api-key"])`},
		{"upper", `
  - name: send
    command: {argv: [echo, '${trigger.headers["x-api-key"].upperAscii()}']}`, `step "send": its input uses`},
		{"size", `
  - name: send
    command: {argv: [echo, '${string(size(trigger.headers["x-api-key"]))}']}`, `step "send": its input uses`},
		{"replace", `
  - name: send
    command: {argv: [echo, '${trigger.headers["x-api-key"].replace(" (not stored)", "")}']}`, `step "send": its input uses`},
		{"if", `
  - name: authorized
    if: ${trigger.headers["x-api-key"] == "realkey-ABCDEF-123"}
    command: {argv: [echo, ok]}
  - name: denied
    if: ${trigger.headers["x-api-key"] != "realkey-ABCDEF-123"}
    command: {argv: [echo, denied]}`, `step "authorized": its if uses a value the history did not keep (trigger.headers["x-api-key"])`},
		{"for_each list", `
  - name: each
    for_each: ${trigger.headers["x-list"].split(",")}
    command: {argv: [echo, '${item}']}`, `step "each": its for_each list uses a value the history did not keep (trigger.headers["x-list"])`},
		{"for_each item", `
  - name: each
    for_each: ${trigger.body.items}
    command: {argv: [echo, '${item}', '${trigger.headers["x-api-key"]}']}`, `step "each": item 0: its input uses a value the history did not keep (trigger.headers["x-api-key"])`},
		{"mask text in the workflow", `
  - name: say
    command: {argv: [echo, "history shows •••• (not stored) for a masked header", '${trigger.body.note}']}`, ""},
		{"mask text a caller sent", `
  - name: say
    command: {argv: [echo, '${trigger.body.sent}']}`, ""},
		{"a mention that does not change the value", `
  - name: say
    command: {argv: [echo, '${string(trigger.headers["x-api-key"] == "x" || true)}']}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wf := parse(t, "name: M\non: {webhook: {path: /hooks/m}}\nsteps:"+c.steps+"\n", nil)
			res := engine.Run(context.Background(), wf, stored(), engine.Options{Rerun: true})
			if c.fail == "" {
				if res.Status != out.OK {
					t.Fatalf("refused: %s", res.Error)
				}
				return
			}
			if res.Status != out.Failed || !strings.Contains(res.Error, c.fail) {
				t.Fatalf("status %s error %q, want %q", res.Status, res.Error, c.fail)
			}
			first, _ := engine.MaskedSteps(context.Background(), wf, "", nil, stored())
			if first == nil || !strings.Contains(`step "`+first.Step+`": `+first.Error(), strings.Replace(c.fail, "item 0: ", "", 1)) {
				t.Errorf("plan: %v", first)
			}
		})
	}
}

// An on_failure step that reads a masked value fails rather than sending
// it, and the plan lists it.
func TestRerunMaskedOnFailure(t *testing.T) {
	wf := parse(t, `
name: Onf
on: {webhook: {path: /hooks/onf}}
steps:
  - name: b
    command: {argv: ["false"]}
on_failure:
  - name: alert
    command: {argv: [echo, '${trigger.headers["x-api-key"]}']}
`, nil)
	stored := map[string]any{"headers": map[string]any{"x-api-key": "•••• (not stored)"}}
	res := engine.Run(context.Background(), wf, stored, engine.Options{Rerun: true})
	last := res.Steps[len(res.Steps)-1]
	if last.Name != "alert" || last.Status != out.Failed || !strings.Contains(last.Error, `its input uses a value the history did not keep (trigger.headers["x-api-key"])`) {
		t.Fatalf("alert: %+v", last)
	}
	first, onFailure := engine.MaskedSteps(context.Background(), wf, "", nil, stored)
	if first != nil || len(onFailure) != 1 || onFailure[0].Step != "alert" {
		t.Fatalf("plan: %v %v", first, onFailure)
	}
}
