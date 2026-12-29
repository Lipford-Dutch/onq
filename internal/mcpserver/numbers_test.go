package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

// A whole number past 2^53 in a payload reaches the workflow, every answer
// and the run history digit for digit. The raw answers are read, so nothing
// in the test can round.
func TestMCPKeepsWholeNumbersExact(t *testing.T) {
	const big = "9007199254740993"
	env := newHTTPEnv(t, secrets.Map{})
	writeWF(t, env.data, "id", strings.Replace(hook("id"), "hi ${trigger.body.name}", "ID ${trigger.body.id}", 1))
	tok := env.token("admin", nil, tokens.ScopeAdmin)
	payload := json.RawMessage(`{"body":{"id":` + big + `}}`)
	for _, call := range []struct {
		tool string
		args map[string]any
		text string
	}{
		{"run_workflow", map[string]any{"slug": "id", "payload": payload, "wait": true}, "ID " + big},
		{"rerun", map[string]any{"id": 1, "all": true, "payload": payload, "wait": true}, "ID " + big},
		{"dry_run_workflow", map[string]any{"slug": "id", "payload": payload}, "ID " + big},
		{"test_trigger", map[string]any{"slug": "id", "payload": payload}, ""},
		{"read_run", map[string]any{"id": 1}, "ID " + big},
		{"read_run", map[string]any{"id": 2}, "ID " + big},
	} {
		raw := env.rpc(tok, "tools/call", map[string]any{"name": call.tool, "arguments": call.args})
		// Once in structuredContent, and once in the text that repeats it.
		if !strings.Contains(raw, `"id":`+big) || !strings.Contains(raw, `\"id\":`+big) || !strings.Contains(raw, call.text) {
			t.Errorf("%s does not answer with the exact number: %s", call.tool, raw)
		}
	}
}

// 3.0 and 1e2 are whole numbers, and such a form is exact past 2^53 too.
func TestMCPPayloadWholeFloats(t *testing.T) {
	env := newHTTPEnv(t, secrets.Map{})
	writeWF(t, env.data, "id", strings.Replace(hook("id"), "hi ${trigger.body.name}", "ID ${trigger.body.id + 1}", 1))
	tok := env.token("admin", nil, tokens.ScopeAdmin)
	for id, want := range map[string]string{"3.0": "ID 4", "1e2": "ID 101",
		"9007199254740993.0": "ID 9007199254740994", "9.007199254740993e15": "ID 9007199254740994"} {
		raw := env.rpc(tok, "tools/call", map[string]any{"name": "run_workflow", "arguments": map[string]any{
			"slug": "id", "payload": json.RawMessage(`{"body":{"id":` + id + `}}`), "wait": true}})
		if !strings.Contains(raw, want) {
			t.Errorf("id %s: no %q in %s", id, want, raw)
		}
	}
}
