package workflow

import (
	"strings"
	"testing"
	"time"
)

func TestWebhookRespondParse(t *testing.T) {
	t.Run("valid sync default timeout", func(t *testing.T) {
		src := `name: Slack verify
on:
  webhook:
    path: /hooks/slack
    respond:
      mode: sync
steps:
  - name: reply
    respond:
      status: 200
      json:
        challenge: ${trigger.body.challenge}
  - name: log
    command:
      argv: [echo, "${steps.reply.status} ${steps.reply.sent}"]
`
		wf, errs := Parse("slack.yaml", []byte(src), nil)
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if !wf.Trigger.Respond.IsSync() {
			t.Fatalf("expected IsSync() == true")
		}
		if wf.Trigger.Respond.Timeout != DefaultRespondTimeout {
			t.Fatalf("timeout = %v, want %v", wf.Trigger.Respond.Timeout, DefaultRespondTimeout)
		}
		if got := wf.Trigger.Detail(); got != "/hooks/slack (sync)" {
			t.Fatalf("Detail() = %q", got)
		}
	})

	t.Run("valid sync custom timeout", func(t *testing.T) {
		src := `name: Fast sync
on:
  webhook:
    path: /hooks/fast
    respond:
      mode: sync
      timeout: 3s
steps:
  - name: reply
    respond:
      body: ok
`
		wf, errs := Parse("fast.yaml", []byte(src), nil)
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if wf.Trigger.Respond.Timeout != 3*time.Second {
			t.Fatalf("timeout = %v, want 3s", wf.Trigger.Respond.Timeout)
		}
	})

	t.Run("valid async explicit", func(t *testing.T) {
		src := `name: Async
on:
  webhook:
    path: /hooks/async
    respond:
      mode: async
steps:
  - name: say
    command:
      argv: [echo, hi]
`
		wf, errs := Parse("async.yaml", []byte(src), nil)
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if wf.Trigger.Respond.IsSync() {
			t.Fatalf("expected IsSync() == false")
		}
		if got := wf.Trigger.Detail(); got != "/hooks/async" {
			t.Fatalf("Detail() = %q", got)
		}
	})

	t.Run("invalid mode", func(t *testing.T) {
		src := `name: Bad mode
on:
  webhook:
    path: /hooks/bad
    respond:
      mode: streaming
steps:
  - name: say
    command:
      argv: [echo, hi]
`
		_, errs := Parse("bad.yaml", []byte(src), nil)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "use async or sync") {
			t.Fatalf("got errs %v", errs)
		}
	})

	t.Run("timeout on async rejected", func(t *testing.T) {
		src := `name: Bad async timeout
on:
  webhook:
    path: /hooks/bad
    respond:
      mode: async
      timeout: 5s
steps:
  - name: say
    command:
      argv: [echo, hi]
`
		_, errs := Parse("bad.yaml", []byte(src), nil)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "only applies with mode: sync") {
			t.Fatalf("got errs %v", errs)
		}
	})

	t.Run("timeout over max rejected", func(t *testing.T) {
		src := `name: Too long
on:
  webhook:
    path: /hooks/bad
    respond:
      mode: sync
      timeout: 2m
steps:
  - name: say
    command:
      argv: [echo, hi]
`
		_, errs := Parse("bad.yaml", []byte(src), nil)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "must be at most") {
			t.Fatalf("got errs %v", errs)
		}
	})

	t.Run("unknown output field on respond caught", func(t *testing.T) {
		src := `name: Bad ref
on:
  webhook:
    path: /hooks/ref
    respond:
      mode: sync
steps:
  - name: reply
    respond:
      body: hi
  - name: use
    command:
      argv: [echo, "${steps.reply.nope}"]
`
		_, errs := Parse("bad.yaml", []byte(src), nil)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "nope") {
			t.Fatalf("got errs %v", errs)
		}
	})
}
