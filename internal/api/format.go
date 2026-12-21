package api

import (
	"fmt"
	"strings"
)

// The workflow format as OnQ tells agents about it: /api/v1/skill.md and the
// MCP resource onq://format both render FormatGuide. Every key, kind and
// status here is checked against the validator's own lists by
// TestFormatGuideMatchesValidator, so a key the validator gains or renames
// fails that test until this text follows.

// keyGroup is one thing in the format and its keys, in the validator's order.
type keyGroup struct {
	Name     string   // as written in a file: schedule, webhook.signature, http
	Keys     []string // every key it takes
	Required []string // the keys it cannot do without
	Note     string   // one line on what it does
}

// helper is an expression helper and an expression that uses it.
type helper struct {
	Name    string
	Example string
}

var guide = struct {
	Top          keyGroup
	Overlap      []string
	Triggers     []keyGroup
	TriggerParts []keyGroup // the maps inside a trigger's keys
	RunStatuses  []string   // what on.run.status matches
	StepKeys     []string   // every step, whatever its kind
	Retry        keyGroup
	Kinds        []keyGroup
	Roots        []string // the names an expression starts from, with an example
	Helpers      []helper
	Statuses     []string // run statuses
}{
	Top: keyGroup{
		Keys:     []string{"name", "on", "steps", "enabled", "on_failure", "overlap", "catch_up"},
		Required: []string{"name", "on", "steps"},
	},
	Overlap: []string{"skip", "queue", "allow"},
	Triggers: []keyGroup{
		{Name: "schedule", Keys: []string{"cron", "timezone"}, Required: []string{"cron"},
			Note: "five-field cron line; timezone is a name like Europe/Paris (default: the server's)"},
		{Name: "webhook", Keys: []string{"path", "secret", "signature", "respond", "dedupe"}, Required: []string{"path"},
			Note: "POST /hooks/... starts a run; secret names a secret; dedupe is an expression over trigger that identifies a delivery"},
		{Name: "poll", Keys: []string{"url", "headers", "every", "items", "key", "cursor"}, Required: []string{"url", "every", "items"},
			Note: "fetches url every `every` (at least 10s); items picks a list from `response`; each new item (by key, an expression over item) starts a run"},
		{Name: "run", Keys: []string{"status", "workflows"}, Required: []string{"status"},
			Note: "fires when another workflow's run ends with status; workflows lists the slugs to watch (default: all)"},
	},
	TriggerParts: []keyGroup{
		{Name: "webhook.signature", Keys: []string{"scheme", "header", "prefix", "encoding", "tolerance"}, Required: []string{"scheme"},
			Note: "scheme hmac-sha256 (header, prefix, encoding hex or base64) or standard-webhooks (tolerance); needs secret"},
		{Name: "webhook.respond", Keys: []string{"mode", "timeout"}, Required: []string{"mode"},
			Note: "mode async (default) or sync; sync waits up to timeout (default 10s, at most 60s) for a respond step"},
		{Name: "poll.cursor", Keys: []string{"start", "next", "more"}, Required: []string{"next"},
			Note: "for paged feeds: start is the first cursor, next an expression giving the next one, more a condition to fetch another page"},
	},
	RunStatuses: []string{"failed", "ok", "skipped", "cancelled"},
	StepKeys:    []string{"name", "if", "for_each", "max_parallel", "retry", "timeout"},
	Retry: keyGroup{Name: "retry", Keys: []string{"attempts", "delay", "backoff", "max_delay"}, Required: []string{"attempts"},
		Note: "attempts in all, with a delay between them"},
	Kinds: []keyGroup{
		{Name: "http", Keys: []string{"url", "method", "headers", "query", "json", "form", "raw_body", "multipart", "allow_failure"}, Required: []string{"url"},
			Note: "one request, with at most one of json, form, raw_body and multipart; outputs status, headers, body, ok"},
		{Name: "command", Keys: []string{"argv", "shell", "env", "dir", "allow_failure"},
			Note: "argv (a list) or shell (a line, no ${...} in it: pass values in env); outputs stdout, stderr, exit_code"},
		{Name: "mcp", Keys: []string{"server", "tool", "arguments", "allow_failure"}, Required: []string{"server", "tool"},
			Note: "calls a tool of a server in config.yaml mcp_servers"},
		{Name: "agent", Keys: []string{"use", "prompt", "system", "input", "json", "schema", "model", "temperature", "max_tokens"}, Required: []string{"use", "prompt"},
			Note: "asks an agent in config.yaml agents; json: true (or a schema) asks for a JSON answer"},
		{Name: "respond", Keys: []string{"status", "headers", "json", "body"},
			Note: "answers a webhook with respond: {mode: sync}; later steps go on"},
		{Name: "stop",
			Note: "takes the reason as text and ends the run early, as a success"},
	},
	Roots: []string{"trigger.body", "steps.first.ran", "secrets.token", "run.id"},
	Helpers: []helper{
		{"parse_json", `parse_json("{\"a\": 1}")`},
		{"to_json", `to_json({"a": 1})`},
		{"now", `now()`},
	},
	Statuses: []string{"queued", "running", "ok", "failed", "skipped", "cancelled"},
}

func code(words []string) string {
	q := make([]string, len(words))
	for i, w := range words {
		q[i] = "`" + w + "`"
	}
	return strings.Join(q, ", ")
}

// keysText lists g's keys, the required ones marked.
func keysText(g keyGroup) string {
	q := make([]string, len(g.Keys))
	for i, k := range g.Keys {
		q[i] = "`" + k + "`"
		for _, r := range g.Required {
			if r == k {
				q[i] += " (required)"
			}
		}
	}
	return strings.Join(q, ", ")
}

// FormatGuide is the short workflow format for agents, in Markdown, ending
// with a link to the full format under docsURL.
func FormatGuide(docsURL string) string {
	var b strings.Builder
	g := guide
	b.WriteString("A workflow is one YAML file, `<data>/workflows/<slug>.yaml`.\n\n")
	fmt.Fprintf(&b, "- Top-level keys: %s. `enabled: false` pauses it; `on_failure` is a list of steps run once when the run fails; `overlap` is %s; `catch_up: true` asks a schedule for one run of the times it missed.\n",
		keysText(g.Top), code(g.Overlap))
	b.WriteString("- Exactly one trigger under `on:`:\n")
	for _, t := range g.Triggers {
		fmt.Fprintf(&b, "  - `%s`: %s. %s.\n", t.Name, keysText(t), t.Note)
		if t.Name == "run" {
			fmt.Fprintf(&b, "    `status` is %s.\n", code(g.RunStatuses))
		}
		for _, p := range g.TriggerParts {
			if parent, part, _ := strings.Cut(p.Name, "."); parent == t.Name {
				fmt.Fprintf(&b, "    `%s`: %s. %s.\n", part, keysText(p), p.Note)
			}
		}
	}
	fmt.Fprintf(&b, "- Every step has %s and exactly one kind. `if` is a condition; `for_each` runs the step once per item (`item`, `index`), up to `max_parallel` at once; `retry`: %s (%s); `timeout` is a duration like 30s (default 10m, 5m for agent).\n",
		code(g.StepKeys), keysText(g.Retry), g.Retry.Note)
	for _, k := range g.Kinds {
		if len(k.Keys) == 0 {
			fmt.Fprintf(&b, "  - `%s`: %s.\n", k.Name, k.Note)
			continue
		}
		fmt.Fprintf(&b, "  - `%s`: %s. %s.\n", k.Name, keysText(k), k.Note)
	}
	roots := make([]string, len(g.Roots))
	for i, r := range g.Roots {
		roots[i], _, _ = strings.Cut(r, ".")
	}
	helpers := make([]string, len(g.Helpers))
	for i, h := range g.Helpers {
		helpers[i] = "`" + h.Example + "`"
	}
	fmt.Fprintf(&b, "- Expressions are CEL in `${...}`. Names: %s (`steps.<name>.<output>`, and `steps.<name>.ran`; `run.id`, `run.workflow`, and `run.error`, `run.failed_step` in `on_failure`). Helpers: %s, and CEL's string, list and math functions. A literal `${` is written `$${`. Secrets are named, never written: `${secrets.<name>}`.\n",
		code(roots), strings.Join(helpers, ", "))
	fmt.Fprintf(&b, "- Run statuses: %s. On a resume, a step whose stored output is passed on is `reused`.\n", code(g.Statuses))
	b.WriteString("- Check a file before saving it (`POST /api/v1/workflows/validate`, MCP `validate_workflow`), and preview a run without running it (`POST /api/v1/workflows/{slug}/dry-run`, MCP `dry_run_workflow`).\n")
	fmt.Fprintf(&b, "\nThe full format, with every output and worked examples: %s\n", strings.TrimRight(docsURL, "/")+"/FORMAT/")
	return b.String()
}
