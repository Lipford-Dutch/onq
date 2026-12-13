package steps

import (
	"context"
	"strings"
	"testing"
)

type fakeResponder struct {
	got  []WebhookResponse
	next bool
}

func (f *fakeResponder) Send(resp WebhookResponse) bool {
	f.got = append(f.got, resp)
	if !f.next {
		return false
	}
	f.next = false
	return true
}

func TestRespondCheck(t *testing.T) {
	r := &Respond{}

	t.Run("valid minimal", func(t *testing.T) {
		cfg := &Node{Kind: MapNode, Keys: []string{"status"}, Map: map[string]*Node{
			"status": {Kind: ScalarNode, Value: int64(204), Line: 2},
		}}
		if errs := r.Check(cfg); len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
	})

	t.Run("status out of range", func(t *testing.T) {
		for _, code := range []int64{99, 600} {
			cfg := &Node{Kind: MapNode, Keys: []string{"status"}, Map: map[string]*Node{
				"status": {Kind: ScalarNode, Value: code, Line: 3},
			}}
			errs := r.Check(cfg)
			if len(errs) != 1 || !strings.Contains(errs[0].Message, "100 to 599") {
				t.Fatalf("status %d: got errs %v", code, errs)
			}
		}
	})

	t.Run("json and body mutually exclusive", func(t *testing.T) {
		cfg := &Node{Kind: MapNode, Keys: []string{"json", "body"}, Map: map[string]*Node{
			"json": {Kind: ScalarNode, Value: "a", Line: 2},
			"body": {Kind: ScalarNode, Value: "b", Line: 3},
		}}
		errs := r.Check(cfg)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "json or body, not both") {
			t.Fatalf("got errs %v", errs)
		}
	})
}

func TestRespondRun(t *testing.T) {
	r := &Respond{MaxBody: 1024}

	t.Run("no responder returns sent false", func(t *testing.T) {
		out, err := r.Run(context.Background(), map[string]any{
			"json": map[string]any{"challenge": "abc"},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		m := out.(map[string]any)
		if m["status"] != int64(200) {
			t.Fatalf("status = %v, want 200", m["status"])
		}
		if m["sent"] != false {
			t.Fatalf("sent = %v, want false", m["sent"])
		}
		hdrs := m["headers"].(map[string]any)
		if hdrs["content-type"] != "application/json" {
			t.Fatalf("content-type = %v", hdrs["content-type"])
		}
	})

	t.Run("delivers to responder once", func(t *testing.T) {
		fr := &fakeResponder{next: true}
		ctx := WithResponder(context.Background(), fr)

		out, err := r.Run(ctx, map[string]any{
			"status":  int64(201),
			"headers": map[string]any{"X-Custom": "yes"},
			"json":    map[string]any{"ok": true},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		m := out.(map[string]any)
		if m["sent"] != true || m["status"] != int64(201) {
			t.Fatalf("got %#v", m)
		}
		if len(fr.got) != 1 {
			t.Fatalf("got %d responses, want 1", len(fr.got))
		}
		got := fr.got[0]
		if got.Status != 201 || got.ContentType != "application/json" || string(got.Body) != `{"ok":true}` || got.Headers["X-Custom"] != "yes" {
			t.Fatalf("unexpected delivered response: %#v", got)
		}

		// Second respond call in same run gets sent: false.
		out2, err := r.Run(ctx, map[string]any{"body": "second"})
		if err != nil {
			t.Fatalf("second run error: %v", err)
		}
		if out2.(map[string]any)["sent"] != false {
			t.Fatalf("second sent = %v, want false", out2.(map[string]any)["sent"])
		}
	})

	t.Run("custom content-type preserved", func(t *testing.T) {
		fr := &fakeResponder{next: true}
		ctx := WithResponder(context.Background(), fr)
		out, err := r.Run(ctx, map[string]any{
			"headers": map[string]any{"Content-Type": "text/html"},
			"body":    "<h1>hi</h1>",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if fr.got[0].ContentType != "" {
			t.Fatalf("expected empty fallback ContentType when explicit header set, got %q", fr.got[0].ContentType)
		}
		hdrs := out.(map[string]any)["headers"].(map[string]any)
		if hdrs["content-type"] != "text/html" {
			t.Fatalf("headers = %#v", hdrs)
		}
	})

	t.Run("body too large fails", func(t *testing.T) {
		_, err := r.Run(context.Background(), map[string]any{
			"body": strings.Repeat("x", 2048),
		})
		if err == nil || !strings.Contains(err.Error(), "over 1024 bytes") {
			t.Fatalf("got err = %v", err)
		}
	})

	t.Run("invalid status fails at runtime", func(t *testing.T) {
		_, err := r.Run(context.Background(), map[string]any{
			"status": int64(999),
		})
		if err == nil || !strings.Contains(err.Error(), "100 to 599") {
			t.Fatalf("got err = %v", err)
		}
	})
}
