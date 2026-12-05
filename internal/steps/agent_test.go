package steps

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

// agentCtx carries the agents and the secrets a run would.
func agentCtx(agents map[string]config.Agent, sec secrets.Map) context.Context {
	return secrets.WithStore(WithAgents(context.Background(), agents), sec)
}

// shAgent is a command agent running a shell line.
func shAgent(line string, env map[string]string) config.Agent {
	return config.Agent{Command: []string{"sh", "-c", line}, Env: env}
}

func TestAgentCommandStdin(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("ONQ_SECRET_HIDDEN", "must-not-leak-1")
	got := filepath.Join(t.TempDir(), "stdin")
	a := &Agent{MaxAnswer: 1024, MaxBody: 1024}
	agents := map[string]config.Agent{
		"echo": shAgent(`cat > "$F"; printf 'the answer\n\n'; printf '%s' "$${ONQ_SECRET_HIDDEN:-unset}" > "$F.env"`, map[string]string{"F": got}),
	}
	ctx := agentCtx(agents, nil)
	raw, err := a.Run(ctx, map[string]any{
		"use": "echo", "prompt": "Sum these up.", "system": "Be brief.",
		"input": map[string]any{"b": []any{int64(1), "<x>"}, "a": "é"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "Be brief.\n\nSum these up.\n\n{\n  \"a\": \"é\",\n  \"b\": [\n    1,\n    \"<x>\"\n  ]\n}"
	if b, _ := os.ReadFile(got); string(b) != want {
		t.Errorf("stdin\n%q\nwant\n%q", b, want)
	}
	if b, _ := os.ReadFile(got + ".env"); string(b) != "unset" {
		t.Errorf("the agent inherited a secret variable: %q", b)
	}
	out := raw.(map[string]any)
	if out["text"] != "the answer" || out["json"] != nil {
		t.Errorf("out = %#v", out)
	}

	// No input, no system: the prompt alone.
	if _, err := a.Run(ctx, map[string]any{"use": "echo", "prompt": "Just this."}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(got); string(b) != "Just this." {
		t.Errorf("stdin %q", b)
	}
}

func TestAgentCommandJSONAndErrors(t *testing.T) {
	skipOnWindows(t)
	a := &Agent{MaxAnswer: 1024, MaxBody: 1024}
	agents := map[string]config.Agent{
		"json":   shAgent(`cat >/dev/null; printf '{"n": 2, "tags": ["a"]}\n'`, nil),
		"fenced": shAgent("cat >/dev/null; printf '```json\\n{\"ok\": true}\\n```\\n'", nil),
		"prose":  shAgent(`cat >/dev/null; printf 'Sure! Here it is: {"ok": true}'`, nil),
		"fails":  shAgent(`cat >/dev/null; echo "partial"; echo "model $KEY refused" >&2; exit 7`, map[string]string{"KEY": "${secrets.agent_key}"}),
		"big":    shAgent(`cat >/dev/null; head -c 2000 /dev/zero | tr '\0' x`, nil),
		"silent": shAgent(`exit 0`, nil),
		"argv":   {Command: []string{"onq-no-such-agent-program"}},
	}
	ctx := agentCtx(agents, secrets.Map{"agent_key": "agent-key-value-1234"})
	cases := []struct {
		name, use string
		json      bool
		wantErr   string
		wantJSON  any
	}{
		{"json", "json", true, "", map[string]any{"n": int64(2), "tags": []any{"a"}}},
		{"fenced", "fenced", true, "", map[string]any{"ok": true}},
		{"not json", "prose", true, `agent "prose": the answer is not JSON`, nil},
		{"text only", "prose", false, "", nil},
		{"exit code", "fails", false, `agent "fails" exited with code 7: model •••• ${secrets.agent_key} refused`, nil},
		{"over the cap", "big", false, `agent "big": the answer is over the 1 KiB limit`, nil},
		{"reads nothing", "silent", false, "", nil},
		{"no program", "argv", false, "onq-no-such-agent-program", nil},
		{"unknown", "nope", false, `agent "nope" is not in config.yaml`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := a.Run(ctx, map[string]any{"use": tc.use, "prompt": "go", "json": tc.json})
			if tc.wantErr == "" && err != nil {
				t.Fatalf("error: %v", err)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %v, want %q", err, tc.wantErr)
				}
				if strings.Contains(err.Error(), "agent-key-value-1234") {
					t.Fatalf("a secret is in the error: %v", err)
				}
				return
			}
			if out := raw.(map[string]any); !reflect.DeepEqual(out["json"], tc.wantJSON) {
				t.Errorf("json = %#v, want %#v", out["json"], tc.wantJSON)
			}
		})
	}
	// The error for an answer that is not JSON quotes its first 200 characters.
	agents["long"] = shAgent(`cat >/dev/null; head -c 600 /dev/zero | tr '\0' y`, nil)
	_, err := a.Run(ctx, map[string]any{"use": "long", "prompt": "go", "json": true})
	if err == nil || !strings.Contains(err.Error(), `"`+strings.Repeat("y", 200)+`…"`) || strings.Contains(err.Error(), strings.Repeat("y", 201)) {
		t.Errorf("error %v", err)
	}
	// Without agents in the context nothing can run.
	if _, err := a.Run(context.Background(), map[string]any{"use": "json", "prompt": "go"}); err == nil || !strings.Contains(err.Error(), "no agents") {
		t.Errorf("error %v", err)
	}
}

// A cancelled or timed-out step kills the agent and everything it started.
func TestAgentCancelKillsProcessGroup(t *testing.T) {
	skipOnWindows(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	agents := map[string]config.Agent{"slow": shAgent("sleep 31 & echo $! > "+pidFile+"; wait", nil)}
	ctx, cancel := context.WithCancel(agentCtx(agents, nil))
	go func() {
		for i := 0; i < 100; i++ {
			if b, _ := os.ReadFile(pidFile); len(b) > 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
	}()
	start := time.Now()
	_, err := (&Agent{MaxAnswer: 1024}).Run(ctx, map[string]any{"use": "slow", "prompt": "go"})
	if err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("error %v, want stopped", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	b, _ := os.ReadFile(pidFile)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("no pid written: %q", b)
	}
	if alive(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("background process %d outlived the cancelled step", pid)
	}
}

// chatServer is a fake chat completions API. It records each request and
// answers with content, or as the path asks.
type chatServer struct {
	*httptest.Server
	got     []*http.Request
	bodies  []map[string]any
	content string
}

func newChatServer(t *testing.T) *chatServer {
	t.Helper()
	cs := &chatServer{content: "  hello there \n"}
	cs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(b, &body)
		cs.got, cs.bodies = append(cs.got, r), append(cs.bodies, body)
		switch r.URL.Path {
		case "/denied/chat/completions":
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":"bad key `+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+`"}`+strings.Repeat(" pad", 300))
		case "/empty/chat/completions":
			io.WriteString(w, `{"choices":[]}`)
		case "/v1/chat/completions":
			resp, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": cs.content}}}})
			w.Write(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(cs.Close)
	return cs
}

func TestAgentURL(t *testing.T) {
	cs := newChatServer(t)
	a := &Agent{MaxAnswer: 1024, MaxBody: 4096}
	agents := map[string]config.Agent{
		"local":  {URL: cs.URL + "/v1/", Model: "small", APIKey: "llm_key", Headers: map[string]string{"X-Team": "${secrets.team}"}},
		"open":   {URL: cs.URL + "/v1", Model: "small"},
		"denied": {URL: cs.URL + "/denied", Model: "small", APIKey: "llm_key"},
		"empty":  {URL: cs.URL + "/empty", Model: "small"},
		"nokey":  {URL: cs.URL + "/v1", Model: "small", APIKey: "missing"},
	}
	ctx := agentCtx(agents, secrets.Map{"llm_key": "sk-test-key-123456", "team": "team-ops-7788"})

	raw, err := a.Run(ctx, map[string]any{"use": "local", "prompt": "Hi.", "system": "Be kind.", "input": []any{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if out := raw.(map[string]any); out["text"] != "  hello there" || out["json"] != nil {
		t.Errorf("out = %#v", out)
	}
	r, body := cs.got[0], cs.bodies[0]
	if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
		t.Errorf("%s %s", r.Method, r.URL.Path)
	}
	if r.Header.Get("Authorization") != "Bearer sk-test-key-123456" || r.Header.Get("X-Team") != "team-ops-7788" || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", r.Header)
	}
	want := map[string]any{"model": "small", "messages": []any{
		map[string]any{"role": "system", "content": "Be kind."},
		map[string]any{"role": "user", "content": "Hi.\n\n[\n  \"x\"\n]"},
	}}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body %#v\nwant %#v", body, want)
	}

	// json mode asks for a JSON object and parses the answer.
	cs.content = `{"score": 0.5}`
	raw, err = a.Run(ctx, map[string]any{"use": "open", "prompt": "Rate it.", "json": true})
	if err != nil {
		t.Fatal(err)
	}
	if out := raw.(map[string]any); !reflect.DeepEqual(out["json"], map[string]any{"score": 0.5}) {
		t.Errorf("out = %#v", out)
	}
	last := cs.bodies[len(cs.bodies)-1]
	if !reflect.DeepEqual(last["response_format"], map[string]any{"type": "json_object"}) || len(last["messages"].([]any)) != 1 {
		t.Errorf("body %#v", last)
	}
	if h := cs.got[len(cs.got)-1].Header.Get("Authorization"); h != "" {
		t.Errorf("an agent with no api_key sent %q", h)
	}

	// Non-2xx: the status and a bounded body with the key redacted.
	_, err = a.Run(ctx, map[string]any{"use": "denied", "prompt": "x"})
	if err == nil || !strings.Contains(err.Error(), `agent "denied": status 401 Unauthorized: {"error":"bad key •••• ${secrets.llm_key}"}`) ||
		strings.Contains(err.Error(), "sk-test-key-123456") || len(err.Error()) > 600 {
		t.Errorf("error %v", err)
	}
	if _, err := a.Run(ctx, map[string]any{"use": "empty", "prompt": "x"}); err == nil || !strings.Contains(err.Error(), "no text in choices[0].message.content") {
		t.Errorf("error %v", err)
	}
	if _, err := a.Run(ctx, map[string]any{"use": "nokey", "prompt": "x"}); err == nil || !strings.Contains(err.Error(), `api_key: secret "missing" is not defined`) {
		t.Errorf("error %v", err)
	}
	cs.content = strings.Repeat("z", 2000)
	if _, err := a.Run(ctx, map[string]any{"use": "open", "prompt": "x"}); err == nil || !strings.Contains(err.Error(), "the answer is over the 1 KiB limit") {
		t.Errorf("error %v", err)
	}
}

// A redirect to another host carries neither the key nor the agent's headers.
func TestAgentURLRedirectDropsKey(t *testing.T) {
	cs := newChatServer(t)
	other := cs.URL // another port: another host
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other+"/v1/chat/completions", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	agents := map[string]config.Agent{"hop": {URL: redirect.URL, Model: "m", APIKey: "llm_key", Headers: map[string]string{"X-Api-Key": "${secrets.llm_key}"}}}
	ctx := agentCtx(agents, secrets.Map{"llm_key": "sk-test-key-123456"})
	if _, err := (&Agent{MaxAnswer: 1024, MaxBody: 4096}).Run(ctx, map[string]any{"use": "hop", "prompt": "x"}); err != nil {
		t.Fatal(err)
	}
	if len(cs.got) != 1 {
		t.Fatalf("%d requests reached the other host", len(cs.got))
	}
	if h := cs.got[0].Header; h.Get("Authorization") != "" || h.Get("X-Api-Key") != "" || h.Get("Referer") != "" {
		t.Errorf("the other host got %v", h)
	}
}

func TestAgentCheckAndLink(t *testing.T) {
	a := &Agent{}
	cfg := &Node{Kind: MapNode, Line: 1, Keys: []string{"use", "prompt", "json"}, Map: map[string]*Node{
		"use":    {Value: "x", Line: 2, Expr: "e", ExprType: Text},
		"prompt": {Value: " ", Line: 3},
		"json":   {Value: "x", Line: 4, Expr: "e", ExprType: Bool},
	}}
	var got []string
	for _, e := range a.Check(cfg) {
		got = append(got, e.Field+": "+e.Message)
	}
	want := []string{
		"use: cannot hold an expression; write the agent's name",
		"json: cannot hold an expression; write true or false",
		"prompt: must not be empty",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}

	step := &Node{Kind: MapNode, Line: 1, Keys: []string{"use", "prompt"}, Map: map[string]*Node{
		"use": {Value: "sumary", Line: 2}, "prompt": {Value: "p", Line: 3},
	}}
	agents := map[string]config.Agent{"summary": {URL: "http://x", Model: "m"}, "claude": {Command: []string{"claude", "-p"}}}
	errs := a.Link(WithAgents(context.Background(), agents), step, false)
	if len(errs) != 1 || errs[0].Field != "use" || errs[0].Message != `agent "sumary" is not in config.yaml (did you mean "summary"?); the agents are claude and summary` {
		t.Errorf("%+v", errs)
	}
	errs = a.Link(WithAgents(context.Background(), nil), step, false)
	if len(errs) != 1 || !strings.Contains(errs[0].Message, "which names no agents; add one under agents (see docs/INSTALL.md)") {
		t.Errorf("%+v", errs)
	}
	if errs := a.Link(context.Background(), step, false); len(errs) != 0 {
		t.Errorf("with no agents in the context: %+v", errs)
	}
	step.Map["use"].Value = "claude"
	if errs := a.Link(WithAgents(context.Background(), agents), step, false); len(errs) != 0 {
		t.Errorf("%+v", errs)
	}
	if a.DefaultTimeout() != 5*time.Minute {
		t.Errorf("default timeout %s", a.DefaultTimeout())
	}
}

func TestUnfence(t *testing.T) {
	cases := []struct {
		in   string
		ok   bool
		want string
	}{
		{"```json\n{\"a\":1}\n```", true, "{\"a\":1}\n"},
		{"```\n[1]\n```", true, "[1]\n"},
		{"```JSON\n{}\n```", true, "{}\n"},
		{"```yaml\na: 1\n```", false, ""},
		{"```json\n{}\n```\n```json\n{}\n```", true, "{}\n```\n```json\n{}\n"},
		{"```json\n{\"code\": \"```go\\nx\\n```\"}\n```", true, "{\"code\": \"```go\\nx\\n```\"}\n"},
		{"```json\n{}", false, ""},
		{"```json {}```", false, ""},
		{"{}", false, ""},
	}
	for _, c := range cases {
		got, ok := unfence(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("unfence(%q) = %q, %v", c.in, got, ok)
		}
	}
}

// A redirect from https to http on the same host carries neither the key
// nor the agent's headers.
func TestAgentURLRedirectToHTTPDropsKey(t *testing.T) {
	d := &downgrade{}
	agents := map[string]config.Agent{"hop": {URL: "https://api.test/v1", Model: "m", APIKey: "llm_key", Headers: map[string]string{"X-Api-Key": "k"}}}
	ctx := agentCtx(agents, secrets.Map{"llm_key": "sk-test-key-123456"})
	a := &Agent{Client: &http.Client{Transport: d}, MaxAnswer: 1024, MaxBody: 4096}
	if _, err := a.Run(ctx, map[string]any{"use": "hop", "prompt": "x"}); err != nil {
		t.Fatal(err)
	}
	if len(d.got) != 2 || d.got[0].Header.Get("Authorization") == "" {
		t.Fatalf("%d requests", len(d.got))
	}
	if h := d.got[1].Header; h.Get("Authorization") != "" || h.Get("X-Api-Key") != "" {
		t.Errorf("the http request got %v", h)
	}
}

// A null content, as an API gives for a refusal or a tool call, is no answer.
func TestAgentURLNullContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":null}}]}`)
	}))
	defer srv.Close()
	ctx := agentCtx(map[string]config.Agent{"a": {URL: srv.URL, Model: "m"}}, nil)
	_, err := (&Agent{MaxAnswer: 1024, MaxBody: 4096}).Run(ctx, map[string]any{"use": "a", "prompt": "x"})
	if err == nil || !strings.Contains(err.Error(), "no text in choices[0].message.content") {
		t.Errorf("error %v", err)
	}
}

// The error of a command agent ends with the real end of its standard
// error, however much it wrote before.
func TestAgentStderrTail(t *testing.T) {
	skipOnWindows(t)
	agents := map[string]config.Agent{"loud": shAgent(`cat >/dev/null; head -c 100000 /dev/zero | tr '\0' a >&2; echo THE-REAL-END >&2; exit 1`, nil)}
	_, err := (&Agent{MaxAnswer: 1024}).Run(agentCtx(agents, nil), map[string]any{"use": "loud", "prompt": "x"})
	if err == nil || !strings.HasSuffix(err.Error(), "THE-REAL-END") {
		t.Errorf("error ends %q", err.Error()[max(0, len(err.Error())-40):])
	}
}
