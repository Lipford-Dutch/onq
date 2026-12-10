package steps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func TestAgentProtocolsSchemaOverridesAndUsage(t *testing.T) {
	var lastPath string
	var lastAuth string
	var lastAPIKey string
	var lastBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastAuth = r.Header.Get("Authorization")
		lastAPIKey = r.Header.Get("x-api-key")
		lastBody = nil
		_ = json.NewDecoder(r.Body).Decode(&lastBody)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"ok\":true,\"score\":95}"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"ok\":true,\"score\":88}"}],"usage":{"input_tokens":12,"output_tokens":7}}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"output_text":"{\"ok\":true,\"score\":77}","usage":{"input_tokens":8,"output_tokens":4,"total_tokens":12}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sec := secrets.Map{"llm_key": "sk-test-secret"}
	agents := map[string]config.Agent{
		"oa": {URL: srv.URL + "/v1", Protocol: "openai", Model: "gpt-base", APIKey: "llm_key"},
		"an": {URL: srv.URL + "/v1", Protocol: "anthropic", Model: "claude-base", APIKey: "llm_key"},
		"re": {URL: srv.URL + "/v1", Protocol: "responses", Model: "o-base", APIKey: "llm_key"},
	}
	ctx := secrets.WithStore(WithAgents(context.Background(), agents), sec)
	ag := &Agent{Client: srv.Client(), MaxAnswer: 1 << 20, MaxBody: 1 << 20}

	schema := map[string]any{
		"type":     "object",
		"required": []any{"ok", "score"},
		"properties": map[string]any{
			"ok":    map[string]any{"type": "boolean"},
			"score": map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
		},
	}

	// 1. OpenAI with overrides + schema + usage
	raw, err := ag.Run(ctx, map[string]any{
		"use":         "oa",
		"prompt":      "grade",
		"model":       "gpt-override",
		"temperature": 0.2,
		"max_tokens":  int64(256),
		"schema":      schema,
	})
	if err != nil {
		t.Fatalf("openai run: %v", err)
	}
	if lastPath != "/v1/chat/completions" || lastAuth != "Bearer sk-test-secret" {
		t.Fatalf("openai req: path=%s auth=%s", lastPath, lastAuth)
	}
	if lastBody["model"] != "gpt-override" || lastBody["temperature"] != 0.2 || lastBody["max_tokens"] != float64(256) {
		t.Fatalf("openai overrides not sent: %#v", lastBody)
	}
	out := raw.(map[string]any)
	usage := out["usage"].(map[string]any)
	if usage["total_tokens"] != int64(15) {
		t.Fatalf("openai usage = %#v", usage)
	}

	// 2. Anthropic protocol
	raw, err = ag.Run(ctx, map[string]any{
		"use":    "an",
		"prompt": "grade",
		"system": "be concise",
		"schema": schema,
	})
	if err != nil {
		t.Fatalf("anthropic run: %v", err)
	}
	if lastPath != "/v1/messages" || lastAPIKey != "sk-test-secret" {
		t.Fatalf("anthropic req: path=%s x-api-key=%s", lastPath, lastAPIKey)
	}
	usage = raw.(map[string]any)["usage"].(map[string]any)
	if usage["input_tokens"] != int64(12) || usage["output_tokens"] != int64(7) || usage["total_tokens"] != int64(19) {
		t.Fatalf("anthropic usage = %#v", usage)
	}

	// 3. Responses protocol
	raw, err = ag.Run(ctx, map[string]any{
		"use":        "re",
		"prompt":     "grade",
		"max_tokens": int64(128),
		"schema":     schema,
	})
	if err != nil {
		t.Fatalf("responses run: %v", err)
	}
	if lastPath != "/v1/responses" || lastBody["max_output_tokens"] != float64(128) {
		t.Fatalf("responses req: path=%s body=%#v", lastPath, lastBody)
	}
	usage = raw.(map[string]any)["usage"].(map[string]any)
	if usage["total_tokens"] != int64(12) {
		t.Fatalf("responses usage = %#v", usage)
	}

	// 4. Schema violation fails the step
	strictSchema := map[string]any{
		"type":     "object",
		"required": []any{"missing_field"},
	}
	_, err = ag.Run(ctx, map[string]any{
		"use":    "oa",
		"prompt": "grade",
		"schema": strictSchema,
	})
	if err == nil || !strings.Contains(err.Error(), "answer did not match schema") {
		t.Fatalf("expected schema validation error, got: %v", err)
	}
}
