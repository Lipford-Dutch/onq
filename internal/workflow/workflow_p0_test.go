package workflow_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	_ "github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func TestEnabledField(t *testing.T) {
	sec := secrets.FromEnv(nil)

	wf, errs := workflow.Parse("a.yaml", []byte(`
name: Paused flow
enabled: false
on:
  webhook: {path: /hooks/a}
steps:
  - name: s
    stop: ok
`), sec)
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if wf.Enabled() {
		t.Fatalf("expected Disabled workflow, got Enabled()=true")
	}

	wf2, errs := workflow.Parse("b.yaml", []byte(`
name: Default flow
on:
  webhook: {path: /hooks/b}
steps:
  - name: s
    stop: ok
`), sec)
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if !wf2.Enabled() {
		t.Fatalf("expected default Enabled()=true")
	}

	_, errs = workflow.Parse("c.yaml", []byte(`
name: Bad enabled
enabled: "no"
on:
  webhook: {path: /hooks/c}
steps:
  - name: s
    stop: ok
`), sec)
	if len(errs) == 0 || errs[0].Field != "enabled" {
		t.Fatalf("expected enabled error, got %v", errs)
	}
}

func TestOnFailureParsing(t *testing.T) {
	sec := secrets.FromEnv([]string{"ONQ_SECRET_HOOK=12345678"})

	wf, errs := workflow.Parse("fail.yaml", []byte(`
name: With failure handler
on:
  webhook: {path: /hooks/f}
steps:
  - name: main_step
    command: {argv: [echo, hi]}
on_failure:
  - name: notify
    http:
      method: POST
      url: ${secrets.hook}
      json:
        run_id: ${run.id}
        error: ${run.error}
        step: ${run.failed_step}
        out: ${steps.main_step.stdout}
  - name: after_notify
    command: {argv: [echo, "${string(steps.notify.status)}"]}
`), sec)
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if len(wf.OnFailure) != 2 {
		t.Fatalf("expected 2 on_failure steps, got %d", len(wf.OnFailure))
	}

	// Duplicate step name between steps and on_failure
	_, errs = workflow.Parse("dup.yaml", []byte(`
name: Dup
on:
  webhook: {path: /hooks/d}
steps:
  - name: s1
    stop: ok
on_failure:
  - name: s1
    stop: fail
`), sec)
	if len(errs) == 0 || !strings.Contains(errs[0].Message, "used twice") {
		t.Fatalf("expected duplicate step name error, got %v", errs)
	}
}

func TestOnRunTriggerParsing(t *testing.T) {
	sec := secrets.FromEnv(nil)

	wf, errs := workflow.Parse("watch.yaml", []byte(`
name: Alert on failure
on:
  run:
    status: failed
    workflows: [deploy, sync]
steps:
  - name: log
    command: {argv: [echo, "${trigger.workflow} ${trigger.run_id}"]}
`), sec)
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if wf.Trigger.Kind != workflow.Run || wf.Trigger.RunStatus != "failed" {
		t.Fatalf("unexpected trigger: %+v", wf.Trigger)
	}
	if len(wf.Trigger.RunWorkflows) != 2 || wf.Trigger.RunWorkflows[0] != "deploy" {
		t.Fatalf("unexpected workflows: %+v", wf.Trigger.RunWorkflows)
	}
	if wf.Overlap != workflow.OverlapQueue {
		t.Fatalf("expected default overlap queue for run trigger, got %s", wf.Overlap)
	}

	_, errs = workflow.Parse("bad.yaml", []byte(`
name: Bad run status
on:
  run:
    status: exploded
steps:
  - name: log
    stop: ok
`), sec)
	if len(errs) == 0 || errs[0].Field != "on.run.status" {
		t.Fatalf("expected on.run.status error, got %v", errs)
	}
}

func TestWebhookSignatureParsing(t *testing.T) {
	sec := secrets.FromEnv([]string{"ONQ_SECRET_WHSEC=whsec_12345678"})

	wf, errs := workflow.Parse("gh.yaml", []byte(`
name: GitHub hook
on:
  webhook:
    path: /hooks/gh
    secret: whsec
    signature:
      scheme: hmac-sha256
      header: X-Hub-Signature-256
      prefix: "sha256="
      encoding: hex
steps:
  - name: ok
    stop: ok
`), sec)
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if wf.Trigger.Signature == nil || wf.Trigger.Signature.Scheme != workflow.SigHMACSHA256 || wf.Trigger.Signature.Header != "X-Hub-Signature-256" || wf.Trigger.Signature.Prefix != "sha256=" || wf.Trigger.Signature.Encoding != "hex" {
		t.Fatalf("unexpected signature: %+v", wf.Trigger.Signature)
	}

	wf2, errs := workflow.Parse("std.yaml", []byte(`
name: Standard hook
on:
  webhook:
    path: /hooks/std
    secret: whsec
    signature:
      scheme: standard-webhooks
      tolerance: 2m
steps:
  - name: ok
    stop: ok
`), sec)
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if wf2.Trigger.Signature == nil || wf2.Trigger.Signature.Scheme != workflow.SigStandardWebhook || wf2.Trigger.Signature.Tolerance != 2*time.Minute {
		t.Fatalf("unexpected signature: %+v", wf2.Trigger.Signature)
	}

	// Missing secret with signature
	_, errs = workflow.Parse("nosec.yaml", []byte(`
name: Missing secret
on:
  webhook:
    path: /hooks/nosec
    signature:
      scheme: standard-webhooks
steps:
  - name: ok
    stop: ok
`), sec)
	if len(errs) == 0 || !strings.Contains(errs[0].Message, "requires secret") {
		t.Fatalf("expected requires secret error, got %v", errs)
	}
}

func TestCELHelpersAndRunScope(t *testing.T) {
	sec := secrets.FromEnv(nil)
	wf, errs := workflow.Parse("cel.yaml", []byte(`
name: CEL helpers
on:
  webhook: {path: /hooks/cel}
steps:
  - name: s
    http:
      method: POST
      url: https://example.com/${run.id}
      json:
        trimmed: ${trigger.body.name.trim().lowerAscii()}
        upper: ${trigger.body.name.trim().upperAscii()}
        parts: ${trigger.body.csv.split(",")}
        b64: ${base64.encode(bytes("hello"))}
        decoded: ${string(base64.decode("aGVsbG8="))}
        maxed: ${math.greatest(3, 7)}
        parsed: ${parse_json(trigger.body.raw).k}
        encoded: '${to_json({"a": 1})}'
        ts: ${now()}
        run_id: ${run.id}
        wf: ${run.workflow}
`), sec)
	if len(errs) != 0 {
		t.Fatalf("unexpected parse errs: %v", errs)
	}

	val, err := workflow.Resolve(context.Background(), wf.Steps[0].Config, workflow.Vars{
		Trigger: map[string]any{
			"body": map[string]any{
				"name": "  Ada  ",
				"csv":  "a,b,c",
				"raw":  `{"k":"v"}`,
			},
		},
		RunID:       42,
		RunWorkflow: "cel",
	})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	m := val.(map[string]any)
	if m["url"] != "https://example.com/42" {
		t.Fatalf("url = %v", m["url"])
	}
	j := m["json"].(map[string]any)
	if j["trimmed"] != "ada" {
		t.Fatalf("trimmed = %v", j["trimmed"])
	}
	if j["upper"] != "ADA" {
		t.Fatalf("upper = %v", j["upper"])
	}
	if parts := j["parts"].([]any); len(parts) != 3 || parts[1] != "b" {
		t.Fatalf("parts = %v", parts)
	}
	if j["b64"] != "aGVsbG8=" {
		t.Fatalf("b64 = %v", j["b64"])
	}
	if j["decoded"] != "hello" {
		t.Fatalf("decoded = %v", j["decoded"])
	}
	if j["maxed"] != int64(7) {
		t.Fatalf("maxed = %v (%T)", j["maxed"], j["maxed"])
	}
	if j["parsed"] != "v" {
		t.Fatalf("parsed = %v", j["parsed"])
	}
	if j["encoded"] != `{"a":1}` {
		t.Fatalf("encoded = %v", j["encoded"])
	}
	if _, err := time.Parse(time.RFC3339, j["ts"].(string)); err != nil {
		t.Fatalf("now() not RFC3339: %v", j["ts"])
	}
	if j["run_id"] != int64(42) || j["wf"] != "cel" {
		t.Fatalf("run fields = %v %v", j["run_id"], j["wf"])
	}
}
