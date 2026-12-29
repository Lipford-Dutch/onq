package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
)

// twoStep appends a line to a file in its first step and fails in its second.
func twoStep(countFile string) string {
	return `name: Two step
overlap: allow
on:
  webhook:
    path: /hooks/twostep
steps:
  - name: first
    command:
      shell: echo x >> '` + countFile + `'
  - name: second
    command:
      shell: exit 3
`
}

// backends gives a stdio and a serve backend over one data folder holding
// twostep.yaml.
func rerunBackends(t *testing.T, sec secrets.Map, text string) map[string]func() (Backend, string) {
	return map[string]func() (Backend, string){
		"stdio": func() (Backend, string) {
			data := t.TempDir()
			writeWF(t, data, "twostep", text)
			return testFolderBackend(FolderOptions{DataDir: data, LoadSecrets: func() (secrets.Store, error) { return sec, nil }}), data
		},
		"serve": func() (Backend, string) {
			data := t.TempDir()
			writeWF(t, data, "twostep", text)
			db, err := store.Open(data)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			svc := triggers.New(triggers.Options{Dir: filepath.Join(data, "workflows"), DB: db, Secrets: sec})
			svc.Start()
			t.Cleanup(func() { svc.Stop(2 * time.Second) })
			return NewServedBackend(db, svc, nil, nil), data
		},
	}
}

func writeWF(t *testing.T, data, slug, text string) {
	t.Helper()
	dir := filepath.Join(data, "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, slug+".yaml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stepStatuses(r RunResult) map[string]string {
	got := map[string]string{}
	if r.Run != nil {
		for _, s := range r.Run.Steps {
			got[s.Name] = s.Status
		}
	}
	return got
}

// TestMCPRerunResumes is D3: MCP rerun resumes from the failed step, as REST
// and the CLI do, so a step that already ran is reused, not run again.
func TestMCPRerunResumes(t *testing.T) {
	for name, mk := range rerunBackends(t, secrets.Map{}, "") {
		t.Run(name, func(t *testing.T) {
			count := filepath.Join(t.TempDir(), "count")
			b, data := mk()
			writeWF(t, data, "twostep", twoStep(count))
			if s, ok := b.(*ServedBackend); ok {
				s.AfterChange()
			}
			cs := connectInMemory(t, b)
			var first RunResult
			decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{"slug": "twostep", "wait": true}), &first)
			if first.Status != "failed" {
				t.Fatalf("first run: %+v", first)
			}
			lines := func() int {
				raw, _ := os.ReadFile(count)
				return strings.Count(string(raw), "\n")
			}

			var again RunResult
			decodeResult(t, callTool(t, cs, "rerun", map[string]any{"id": first.RunID, "wait": true}), &again)
			if got := stepStatuses(again); got["first"] != "reused" || got["second"] != "failed" || lines() != 1 {
				t.Fatalf("rerun: steps %v, first ran %d times", got, lines())
			}
			if again.RerunOf == nil || *again.RerunOf != first.RunID {
				t.Fatalf("rerun_of = %v", again.RerunOf)
			}

			var from RunResult
			decodeResult(t, callTool(t, cs, "rerun", map[string]any{"id": first.RunID, "from_step": "first", "wait": true}), &from)
			if got := stepStatuses(from); got["first"] != "ok" || lines() != 2 {
				t.Fatalf("rerun from first: steps %v, first ran %d times", got, lines())
			}
			var all RunResult
			decodeResult(t, callTool(t, cs, "rerun", map[string]any{"id": first.RunID, "all": true, "wait": true}), &all)
			if got := stepStatuses(all); got["first"] != "ok" || lines() != 3 {
				t.Fatalf("rerun all: steps %v, first ran %d times", got, lines())
			}

			res := callTool(t, cs, "rerun", map[string]any{"id": first.RunID, "all": true, "from_step": "first"})
			if !res.IsError || !strings.Contains(toolText(res), "choose all or from_step") {
				t.Fatalf("all and from_step: %s", toolText(res))
			}
			res = callTool(t, cs, "rerun", map[string]any{"id": first.RunID, "from_step": "nope"})
			if !res.IsError || !strings.Contains(toolText(res), "VALIDATION_FAILED") {
				t.Fatalf("unknown from_step: %s", toolText(res))
			}
		})
	}
}

// TestMCPRerunRefusesLikeREST checks that a resume that would pass on a
// redacted output is refused over MCP in the sentence REST and the CLI give.
func TestMCPRerunRefusesLikeREST(t *testing.T) {
	const secret = "s3cr3t-value-77"
	text := `name: Leaky
overlap: allow
on:
  webhook:
    path: /hooks/leaky
steps:
  - name: first
    command:
      shell: echo "$TOKEN"
      env: {TOKEN: "${secrets.token}"}
  - name: second
    command:
      shell: exit 3
`
	for name, mk := range rerunBackends(t, secrets.Map{"token": secret}, text) {
		t.Run(name, func(t *testing.T) {
			b, _ := mk()
			cs := connectInMemory(t, b)
			var first RunResult
			decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{"slug": "twostep", "wait": true}), &first)
			if first.Status != "failed" {
				t.Fatalf("first run: %+v", first)
			}
			res := callTool(t, cs, "rerun", map[string]any{"id": first.RunID})
			msg := toolText(res)
			if !res.IsError || !strings.Contains(msg, "VALIDATION_FAILED") || !strings.Contains(msg, "redacted") ||
				!strings.Contains(msg, "all: true re-runs every step") || strings.Contains(msg, "--all") || strings.Contains(msg, secret) {
				t.Fatalf("resume over a redacted output: %s", msg)
			}
			var all RunResult
			decodeResult(t, callTool(t, cs, "rerun", map[string]any{"id": first.RunID, "all": true, "wait": true}), &all)
			if all.Status != "failed" || stepStatuses(all)["first"] != "ok" {
				t.Fatalf("rerun all: %+v", all)
			}
		})
	}
}

// TestMCPRerunRefusesMaskedPayload checks that a rerun over MCP with a
// stored payload whose credential header history did not keep is refused
// before anything runs, in MCP's words, and runs with a payload that has it.
func TestMCPRerunRefusesMaskedPayload(t *testing.T) {
	out := filepath.Join(t.TempDir(), "sent")
	text := `name: Hdr
overlap: allow
on:
  webhook:
    path: /hooks/twostep
steps:
  - name: first
    command:
      shell: exit 3
  - name: send
    command:
      argv: [sh, -c, 'echo "K=$0" >> ` + out + `', '${trigger.headers["x-api-key"]}']
`
	for name, mk := range rerunBackends(t, secrets.Map{}, text) {
		t.Run(name, func(t *testing.T) {
			b, _ := mk()
			cs := connectInMemory(t, b)
			var first RunResult
			decodeResult(t, callTool(t, cs, "run_workflow", map[string]any{"slug": "twostep", "wait": true,
				"payload": map[string]any{"headers": map[string]any{"x-api-key": "•••• (not stored)"}}}), &first)
			for _, args := range []map[string]any{{"id": first.RunID}, {"id": first.RunID, "all": true}} {
				res := callTool(t, cs, "rerun", args)
				msg := toolText(res)
				if !res.IsError || !strings.Contains(msg, "VALIDATION_FAILED") || !strings.Contains(msg, `step "send": its input uses a value the history did not keep (trigger.headers["x-api-key"])`) ||
					!strings.Contains(msg, "(`payload`)") || strings.Contains(msg, "--payload") {
					t.Fatalf("rerun %v: %s", args, msg)
				}
			}
			var again RunResult
			decodeResult(t, callTool(t, cs, "rerun", map[string]any{"id": first.RunID, "all": true, "wait": true,
				"payload": map[string]any{"headers": map[string]any{"x-api-key": "realkey-ABCDEF-123"}}}), &again)
			if b, _ := os.ReadFile(out); strings.Contains(string(b), "not stored") {
				t.Fatalf("the masked value reached a step: %q", b)
			}
		})
	}
}
