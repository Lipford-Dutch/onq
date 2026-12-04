package steps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func init() {
	Register("agent", &Agent{MaxAnswer: 1 << 20, MaxBody: 10 << 20})
}

// AgentTimeout is how long an agent step may take when it sets no timeout.
const AgentTimeout = 5 * time.Minute

// Agent is the agent step kind: hand a prompt, and data, to an agent or a
// model named under agents in config.yaml and take its answer. The agents
// come from the run's context (WithAgents); secrets their settings name
// come from the store the engine puts there.
type Agent struct {
	Client    *http.Client // nil: http.DefaultClient
	MaxAnswer int          // a longer answer fails the step
	MaxBody   int64        // a larger API response fails the step
}

var agentFields = map[string]Field{
	"use":    {Type: Text, Required: true},
	"prompt": {Type: Text, Required: true},
	"system": {Type: Text},
	"input":  {Type: Any},
	"json":   {Type: Bool},
}

type agentsKey struct{}

// WithAgents returns ctx carrying the agents in config.yaml, for the agent
// step kind to find. An empty map means none is configured.
func WithAgents(ctx context.Context, agents map[string]config.Agent) context.Context {
	if agents == nil {
		agents = map[string]config.Agent{}
	}
	return context.WithValue(ctx, agentsKey{}, agents)
}

// agentsFrom returns the agents in ctx; false when ctx carries none.
func agentsFrom(ctx context.Context) (map[string]config.Agent, bool) {
	a, ok := ctx.Value(agentsKey{}).(map[string]config.Agent)
	return a, ok
}

// Check validates an agent step's config: use and json are written out,
// and the prompt is not empty.
func (a *Agent) Check(cfg *Node) []FieldError {
	errs := CheckMap(cfg, agentFields)
	if cfg.Kind != MapNode {
		return errs
	}
	if n, ok := cfg.Map["use"]; ok && n.Expr != nil {
		errs = append(errs, errorf("use", n.Line, "cannot hold an expression; write the agent's name"))
	}
	if n, ok := cfg.Map["json"]; ok && n.Expr != nil {
		errs = append(errs, errorf("json", n.Line, "cannot hold an expression; write true or false"))
	}
	if n, ok := cfg.Map["prompt"]; ok {
		if s, lit := n.Literal(); lit && strings.TrimSpace(s) == "" {
			errs = append(errs, errorf("prompt", n.Line, "must not be empty"))
		}
	}
	return errs
}

// Outputs declares what an agent step gives. json is null unless the step
// sets json: true.
func (a *Agent) Outputs() map[string]Type {
	return map[string]Type{"text": Text, "json": Any}
}

// DefaultTimeout is the time an agent step gets when it sets none.
func (a *Agent) DefaultTimeout() time.Duration { return AgentTimeout }

// Link checks that use names an agent in config.yaml. Only the name is
// checked; nothing is started or contacted.
func (a *Agent) Link(ctx context.Context, cfg *Node, online bool) []FieldError {
	agents, ok := agentsFrom(ctx)
	if !ok || cfg.Kind != MapNode {
		return nil
	}
	n, ok := cfg.Map["use"]
	if !ok {
		return nil
	}
	name, lit := n.Literal()
	if !lit {
		return nil
	}
	if _, ok := agents[name]; ok {
		return nil
	}
	names := agentNames(agents)
	if len(names) == 0 {
		return []FieldError{errorf("use", n.Line, "agent %q is not in %s, which names no agents; add one under agents (see docs/INSTALL.md)", name, config.FileName)}
	}
	return []FieldError{errorf("use", n.Line, "agent %q is not in %s%s; the agents are %s", name, config.FileName, Suggest(name, names), JoinWords(names, "and"))}
}

func agentNames(agents map[string]config.Agent) []string {
	names := make([]string, 0, len(agents))
	for n := range agents {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Run asks the agent and returns its answer as text, and parsed as JSON
// when the step sets json: true.
func (a *Agent) Run(ctx context.Context, raw any) (any, error) {
	in, err := asInput(raw)
	if err != nil {
		return nil, err
	}
	name, err := in.text("use")
	if err != nil {
		return nil, err
	}
	prompt, err := in.text("prompt")
	if err != nil {
		return nil, err
	}
	system, err := in.text("system")
	if err != nil {
		return nil, err
	}
	wantJSON, err := in.boolean("json")
	if err != nil {
		return nil, err
	}
	if in.has("input") {
		data, err := indentJSON(in.m["input"])
		if err != nil {
			return nil, fmt.Errorf("input: %v", err)
		}
		prompt += "\n\n" + data
	}
	agents, ok := agentsFrom(ctx)
	if !ok {
		return nil, errors.New("no agents are set up for this run")
	}
	cfg, ok := agents[name]
	if !ok {
		return nil, fmt.Errorf("agent %q is not in %s", name, config.FileName)
	}
	store := secrets.FromContext(ctx)
	if store == nil {
		store = secrets.Map{}
	}
	var answer string
	if cfg.URL != "" {
		answer, err = a.ask(ctx, name, cfg, system, prompt, wantJSON, store)
	} else {
		answer, err = a.start(ctx, name, cfg, system, prompt, store)
	}
	if err != nil {
		return nil, err
	}
	text := strings.TrimRight(answer, " \t\r\n")
	out := map[string]any{"text": text, "json": nil}
	if wantJSON {
		v, err := parseAnswer(text)
		if err != nil {
			return out, fmt.Errorf("agent %q: %v", name, err)
		}
		out["json"] = v
	}
	return out, nil
}

// start runs a command agent: the prompt on its standard input, the answer
// on its standard output. It runs in its own process group, as a command
// step does, so a cancelled or timed-out step leaves nothing behind.
func (a *Agent) start(ctx context.Context, name string, cfg config.Agent, system, prompt string, store secrets.Store) (string, error) {
	argv := make([]string, len(cfg.Command))
	for i, v := range cfg.Command {
		x, err := config.Expand(v, store.Get)
		if err != nil {
			return "", fmt.Errorf("agent %q: %v", name, err)
		}
		argv[i] = x
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.WaitDelay = 2 * time.Second // then close its output even if a grandchild holds it
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, secretEnvPrefix) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	for _, k := range sortedText(cfg.Env) {
		v, err := config.Expand(cfg.Env[k], store.Get)
		if err != nil {
			return "", fmt.Errorf("agent %q: env.%s: %v", name, k, err)
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdin := prompt
	if system != "" {
		stdin = system + "\n\n" + prompt
	}
	cmd.Stdin = strings.NewReader(stdin)
	stdout, stderr := &capped{max: a.MaxAnswer}, &tail{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr

	inGroup(cmd)
	err := cmd.Run()
	killGroup(cmd)
	if ctx.Err() != nil {
		return "", fmt.Errorf("stopped: %v", context.Cause(ctx))
	}
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		msg := clip(secrets.NewRedactor(store).String(strings.TrimSpace(string(stderr.buf))), 500, true)
		if msg != "" {
			msg = ": " + msg
		}
		return "", fmt.Errorf("agent %q exited with code %d%s", name, exitErr.ExitCode(), msg)
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		return "", fmt.Errorf("agent %q: %v", name, err)
	case stdout.over:
		return "", fmt.Errorf("agent %q: the answer is over the %s limit", name, byteSize(int64(a.MaxAnswer)))
	}
	return stdout.buf.String(), nil
}

// chatMessage is one message of a chat completions request.
type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ask sends one chat completions request to a url agent and returns
// choices[0].message.content.
func (a *Agent) ask(ctx context.Context, name string, cfg config.Agent, system, prompt string, wantJSON bool, store secrets.Store) (string, error) {
	red := secrets.NewRedactor(store)
	base, err := config.Expand(cfg.URL, store.Get)
	if err != nil {
		return "", fmt.Errorf("agent %q: url: %v", name, err)
	}
	if msg := checkURL(base); msg != "" {
		return "", fmt.Errorf("agent %q: url: %s", name, red.String(msg))
	}
	headers := map[string]string{}
	for k, v := range cfg.Headers {
		if headers[k], err = config.Expand(v, store.Get); err != nil {
			return "", fmt.Errorf("agent %q: headers.%s: %v", name, k, err)
		}
	}
	if cfg.APIKey != "" {
		key, ok := store.Get(cfg.APIKey)
		if !ok {
			return "", fmt.Errorf("agent %q: api_key: secret %q is not defined", name, cfg.APIKey)
		}
		headers["Authorization"] = "Bearer " + key
	}

	var messages []chatMessage
	if system != "" {
		messages = append(messages, chatMessage{"system", system})
	}
	messages = append(messages, chatMessage{"user", prompt})
	body := map[string]any{"model": cfg.Model, "messages": messages}
	if wantJSON {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	b, err := MarshalJSON(body)
	if err != nil {
		return "", fmt.Errorf("agent %q: %v", name, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", fmt.Errorf("agent %q: %v", name, red.String(err.Error()))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for _, k := range sortedText(headers) {
		req.Header.Set(k, headers[k])
	}
	client := a.Client
	if client == nil {
		client = http.DefaultClient
	}
	// A redirect to another host or scheme gets none of the agent's
	// headers, the key above all.
	c := *client
	c.CheckRedirect = redirectPolicy(sortedText(headers))
	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("stopped: %v", context.Cause(ctx))
		}
		return "", fmt.Errorf("agent %q: %v", name, red.String(err.Error()))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, a.MaxBody+1))
	if err != nil {
		return "", fmt.Errorf("agent %q: reading the response: %v", name, err)
	}
	if int64(len(data)) > a.MaxBody {
		return "", fmt.Errorf("agent %q: the response is over the %s limit", name, byteSize(a.MaxBody))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := clip(red.String(strings.TrimSpace(string(data))), 500, false)
		if msg != "" {
			msg = ": " + msg
		}
		return "", fmt.Errorf("agent %q: status %s%s", name, resp.Status, msg)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", fmt.Errorf("agent %q: the response is not chat completions JSON: %s", name, clip(red.String(string(data)), 200, false))
	}
	// A null content (a refusal, a tool call) leaves content nil.
	var content *string
	if len(parsed.Choices) == 0 || json.Unmarshal(parsed.Choices[0].Message.Content, &content) != nil || content == nil {
		return "", fmt.Errorf("agent %q: the response has no text in choices[0].message.content", name)
	}
	if len(*content) > a.MaxAnswer {
		return "", fmt.Errorf("agent %q: the answer is over the %s limit", name, byteSize(int64(a.MaxAnswer)))
	}
	return *content, nil
}

// indentJSON writes v as JSON indented by two spaces.
func indentJSON(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// parseAnswer parses an answer as JSON, also when it is wrapped in one
// ``` fence (```json or bare), as models often write it.
func parseAnswer(text string) (any, error) {
	s := strings.TrimSpace(text)
	if inner, ok := unfence(s); ok {
		s = inner
	}
	v, err := DecodeJSON(strings.NewReader(s))
	if err != nil {
		return nil, fmt.Errorf("the answer is not JSON (%v); it begins: %q", err, clip(text, 200, false))
	}
	return v, nil
}

// unfence returns what lies between the first and the last line of s when
// the first is a fence (bare or json) and the last a bare fence. Only those
// two lines count, so backticks inside the JSON do not matter.
func unfence(s string) (string, bool) {
	first, rest, ok := strings.Cut(s, "\n")
	if !ok {
		return "", false
	}
	i := strings.LastIndexByte(rest, '\n')
	if i < 0 || strings.TrimSpace(rest[i+1:]) != "```" {
		return "", false
	}
	lang, ok := strings.CutPrefix(strings.TrimSpace(first), "```")
	if !ok || (lang != "" && !strings.EqualFold(lang, "json")) {
		return "", false
	}
	return rest[:i+1], true
}

// tail is a writer that keeps the last max bytes written to it.
type tail struct {
	buf []byte
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

// clip shortens s to n characters: the first n, or the last n when tail.
func clip(s string, n int, tail bool) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	if tail {
		return "…" + string(r[len(r)-n:])
	}
	return string(r[:n]) + "…"
}

func sortedText(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
