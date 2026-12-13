package steps

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

func init() { Register("respond", &Respond{MaxBody: 10 << 20}) }

// WebhookResponse is the HTTP response produced by a respond step.
type WebhookResponse struct {
	Status      int
	Headers     map[string]string
	Body        []byte
	ContentType string
}

// Responder receives the first response from a respond step during a
// synchronous webhook run. Send returns true if this call delivered the
// response to a waiting caller, or false if a response was already
// delivered or the caller is no longer waiting.
type Responder interface {
	Send(resp WebhookResponse) bool
}

type responderKey struct{}

// WithResponder attaches a Responder to ctx for a synchronous webhook run.
func WithResponder(ctx context.Context, r Responder) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, responderKey{}, r)
}

func responderFrom(ctx context.Context) Responder {
	r, _ := ctx.Value(responderKey{}).(Responder)
	return r
}

// Respond is the respond step kind: it flushes an HTTP response to a waiting
// synchronous webhook caller while allowing later steps to keep running.
type Respond struct {
	MaxBody int64 // a larger response body fails the step
}

// NoForEach reports that a respond step cannot be repeated with for_each.
func (*Respond) NoForEach() bool { return true }

var respondFields = map[string]Field{
	"status":  {Type: Int},
	"headers": {Type: TextMap},
	"json":    {Type: Any},
	"body":    {Type: Text},
}

// disallowedResponseHeaders cannot be set by a respond step: framing/hop-by-hop
// headers belong to the HTTP transport, and X-OnQ-Run-Id is owned by OnQ.
var disallowedResponseHeaders = map[string]bool{
	"content-length":    true,
	"transfer-encoding": true,
	"connection":        true,
	"keep-alive":        true,
	"upgrade":           true,
	"te":                true,
	"trailer":           true,
	"x-onq-run-id":      true,
}

// Check validates a respond step's config.
func (r *Respond) Check(cfg *Node) []FieldError {
	errs := CheckMap(cfg, respondFields)
	if cfg.Kind != MapNode {
		return errs
	}
	if s, ok := cfg.Map["status"]; ok && s.Kind == ScalarNode && s.Expr == nil {
		if n, ok := s.Value.(int64); ok && (n < 200 || n > 599) {
			errs = append(errs, errorf("status", s.Line, "must be an HTTP status code from 200 to 599"))
		}
	}
	if h, ok := cfg.Map["headers"]; ok && h.Kind == MapNode {
		for _, k := range h.Keys {
			if disallowedResponseHeaders[strings.ToLower(k)] {
				errs = append(errs, errorf("headers."+k, h.Map[k].Line, "header %q cannot be set by a respond step", k))
			}
		}
	}
	if _, j := cfg.Map["json"]; j {
		if b, ok := cfg.Map["body"]; ok {
			errs = append(errs, errorf("body", b.Line, "a response has one body: json or body, not both"))
		}
	}
	return errs
}

// Outputs declares what a respond step gives.
func (r *Respond) Outputs() map[string]Type {
	return map[string]Type{"status": Int, "headers": Map, "body": Any, "sent": Bool}
}

// Run builds the response and delivers it to the waiting webhook caller, if any.
func (r *Respond) Run(ctx context.Context, raw any) (any, error) {
	in, err := asInput(raw)
	if err != nil {
		return nil, err
	}
	status := int64(http.StatusOK)
	if n, has, err := in.integer("status"); err != nil {
		return nil, err
	} else if has {
		if n < 200 || n > 599 {
			return nil, fmt.Errorf("status: must be an HTTP status code from 200 to 599, got %d", n)
		}
		status = n
	}
	headers, headerKeys, err := in.textMap("headers")
	if err != nil {
		return nil, err
	}
	hasCT := false
	outHeaders := make(map[string]any, len(headers))
	for _, k := range headerKeys {
		lower := strings.ToLower(k)
		if disallowedResponseHeaders[lower] {
			return nil, fmt.Errorf("headers.%s: header %q cannot be set by a respond step", k, k)
		}
		if lower == "content-type" {
			hasCT = true
		}
		outHeaders[lower] = headers[k]
	}

	var bodyBytes []byte
	var outBody any = ""
	contentType := ""
	switch {
	case in.has("json") && in.has("body"):
		return nil, fmt.Errorf("a response has one body: json or body, not both")
	case in.has("json"):
		b, err := MarshalJSON(in.m["json"])
		if err != nil {
			return nil, fmt.Errorf("json: %v", err)
		}
		bodyBytes = b
		outBody = in.m["json"]
		if !hasCT {
			contentType = "application/json"
			outHeaders["content-type"] = contentType
		}
	case in.has("body"):
		s, err := in.text("body")
		if err != nil {
			return nil, err
		}
		bodyBytes = []byte(s)
		outBody = s
		if !hasCT {
			contentType = "text/plain; charset=utf-8"
			outHeaders["content-type"] = contentType
		}
	}

	maxBody := r.MaxBody
	if maxBody <= 0 {
		maxBody = 10 << 20
	}
	if int64(len(bodyBytes)) > maxBody {
		return nil, fmt.Errorf("the response body is over %d bytes", maxBody)
	}

	sent := false
	if resp := responderFrom(ctx); resp != nil {
		sent = resp.Send(WebhookResponse{
			Status:      int(status),
			Headers:     headers,
			Body:        bodyBytes,
			ContentType: contentType,
		})
	}
	return map[string]any{
		"status":  status,
		"headers": outHeaders,
		"body":    outBody,
		"sent":    sent,
	}, nil
}
