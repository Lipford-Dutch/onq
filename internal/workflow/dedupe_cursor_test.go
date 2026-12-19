package workflow

import (
	"strings"
	"testing"
)

func TestWebhookDedupeParse(t *testing.T) {
	valid := `
name: Deduped webhook
on:
  webhook:
    path: /hooks/events
    dedupe: ${trigger.headers['webhook-id']}
steps:
  - name: ok
    command:
      argv: [echo, hi]
`
	wf, errs := Parse("dedupe.yaml", []byte(valid), nil)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if wf.Trigger.Dedupe == nil {
		t.Fatal("expected Trigger.Dedupe to be set")
	}

	// Literal string without expression is rejected.
	badLiteral := `
name: Bad dedupe
on:
  webhook:
    path: /hooks/events
    dedupe: static-key
steps:
  - name: ok
    command:
      argv: [echo, hi]
`
	_, errs = Parse("bad.yaml", []byte(badLiteral), nil)
	if len(errs) == 0 || !strings.Contains(errs[0].Message, "must be an expression") {
		t.Fatalf("expected expression error, got: %v", errs)
	}

	// Unknown root in dedupe is rejected.
	badRoot := `
name: Bad dedupe root
on:
  webhook:
    path: /hooks/events
    dedupe: ${steps.foo.body}
steps:
  - name: ok
    command:
      argv: [echo, hi]
`
	_, errs = Parse("bad.yaml", []byte(badRoot), nil)
	if len(errs) == 0 || !strings.Contains(errs[0].Message, `unknown name "steps"`) {
		t.Fatalf("expected unknown name error, got: %v", errs)
	}
}

func TestPollCursorParse(t *testing.T) {
	itemCursor := `
name: Paginated feed
on:
  poll:
    url: https://api.example.com/events?after=${cursor}
    every: 1m
    items: ${response.body.events}
    cursor:
      start: "0"
      next: ${item.id}
      more: ${response.body.has_more}
steps:
  - name: ok
    command:
      argv: [echo, hi]
`
	wf, errs := Parse("cursor.yaml", []byte(itemCursor), nil)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if wf.Trigger.Cursor == nil {
		t.Fatal("expected Trigger.Cursor to be set")
	}
	if !wf.Trigger.Cursor.NextUsesItem {
		t.Error("expected NextUsesItem=true for ${item.id}")
	}

	respCursor := `
name: Page cursor feed
on:
  poll:
    url: https://api.example.com/events?cursor=${cursor}
    every: 1m
    items: ${response.body.events}
    cursor:
      next: ${response.body.next_cursor}
      more: ${response.body.has_more}
steps:
  - name: ok
    command:
      argv: [echo, hi]
`
	wf, errs = Parse("cursor-resp.yaml", []byte(respCursor), nil)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if wf.Trigger.Cursor.NextUsesItem {
		t.Error("expected NextUsesItem=false for ${response.body.next_cursor}")
	}

	// Using ${cursor} in url without cursor block is rejected.
	noCursor := `
name: Missing cursor block
on:
  poll:
    url: https://api.example.com/events?after=${cursor}
    every: 1m
    items: ${response.body.events}
steps:
  - name: ok
    command:
      argv: [echo, hi]
`
	_, errs = Parse("nocursor.yaml", []byte(noCursor), nil)
	if len(errs) == 0 || !strings.Contains(errs[0].Message, `unknown name "cursor"`) {
		t.Fatalf("expected unknown name cursor error, got: %v", errs)
	}

	// Non-boolean more expression is rejected.
	badMore := `
name: Bad more
on:
  poll:
    url: https://api.example.com/events?after=${cursor}
    every: 1m
    items: ${response.body.events}
    cursor:
      next: ${item.id}
      more: ${"yes"}
steps:
  - name: ok
    command:
      argv: [echo, hi]
`
	_, errs = Parse("badmore.yaml", []byte(badMore), nil)
	if len(errs) == 0 || !strings.Contains(errs[0].Message, "must give true or false") {
		t.Fatalf("expected boolean error for more, got: %v", errs)
	}
}
