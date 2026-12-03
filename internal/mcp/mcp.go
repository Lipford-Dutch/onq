// Package mcp is OnQ's client for the MCP servers in config.yaml. A Manager
// starts or connects to a server the first time a step needs it, reuses the
// session for later steps and closes everything on Close.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

// Default limits; a Manager's fields override them.
const (
	DefaultStartTimeout = 30 * time.Second
	stopGrace           = 2 * time.Second // a stdio server gets this long to exit after its input closes
)

// secretEnvPrefix marks the variables secrets come from; a server started
// over stdio does not inherit them, it gets a secret only through env.
const secretEnvPrefix = "ONQ_SECRET_"

// Tool is one tool a server offers.
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any // a JSON Schema object; nil when the server gave none
}

// Result is a tool's answer, as JSON where the protocol carries JSON.
type Result struct {
	Content    json.RawMessage // the content list as returned
	Text       string          // every text item, joined with newlines
	Structured json.RawMessage // nil when the tool gave no structured content
	IsError    bool
}

// Manager holds one session per server. It is safe for concurrent use.
// `onq run` makes one per run; `serve` holds one for its lifetime.
type Manager struct {
	StartTimeout time.Duration // a server must finish starting within this; 0 means DefaultStartTimeout

	servers map[string]config.MCPServer

	mu      sync.Mutex
	secrets secrets.Store
	conns   map[string]*conn
	closed  bool
}

// NewManager returns a Manager for the given servers. Nothing starts until
// a step or a listing needs it.
func NewManager(servers map[string]config.MCPServer, store secrets.Store) *Manager {
	if store == nil {
		store = secrets.FromEnv(nil)
	}
	return &Manager{servers: servers, secrets: store, conns: map[string]*conn{}}
}

type ctxKey struct{}

// WithManager returns ctx carrying m, for the mcp step kind to find.
func WithManager(ctx context.Context, m *Manager) context.Context {
	return context.WithValue(ctx, ctxKey{}, m)
}

// FromContext returns the Manager in ctx, or nil.
func FromContext(ctx context.Context) *Manager {
	m, _ := ctx.Value(ctxKey{}).(*Manager)
	return m
}

// store returns the secrets in use.
func (m *Manager) store() secrets.Store {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.secrets
}

// SetSecrets replaces the secrets, for serve when the secrets file changes.
// A server whose settings read a secret that changed is started again with
// the new value the next time a step needs it.
func (m *Manager) SetSecrets(store secrets.Store) {
	if store == nil {
		store = secrets.FromEnv(nil)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.secrets
	m.secrets = store
	for _, c := range m.conns {
		if expanded(c.cfg, old.Get) != expanded(c.cfg, store.Get) {
			c.stale.Store(true)
		}
	}
}

// expanded is every setting of a server that may hold a secret, with the
// secrets filled in, as one text to compare.
func expanded(s config.MCPServer, get func(string) (string, bool)) string {
	var b strings.Builder
	add := func(v string) {
		x, err := config.Expand(v, get)
		if err != nil {
			x = "\x00" + err.Error()
		}
		b.WriteString(x)
		b.WriteByte(0)
	}
	add(s.Dir)
	add(s.URL)
	for _, v := range s.Command {
		add(v)
	}
	for _, k := range sortedKeys(s.Env) {
		add(k)
		add(s.Env[k])
	}
	for _, k := range sortedKeys(s.Headers) {
		add(k)
		add(s.Headers[k])
	}
	return b.String()
}

// Names returns the configured server names, sorted.
func (m *Manager) Names() []string {
	names := make([]string, 0, len(m.servers))
	for n := range m.servers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Server returns a server's config as written, secrets unexpanded.
func (m *Manager) Server(name string) (config.MCPServer, bool) {
	s, ok := m.servers[name]
	return s, ok
}

// MissingSecrets returns the secrets a server refers to that are not defined.
func (m *Manager) MissingSecrets(name string) []string {
	var missing []string
	store := m.store()
	for _, v := range serverValues(m.servers[name]) {
		names, _ := config.SecretNames(v)
		for _, n := range names {
			if _, ok := store.Get(n); !ok && !contains(missing, n) {
				missing = append(missing, n)
			}
		}
	}
	return missing
}

// Tools lists a server's tools, sorted by name.
func (m *Manager) Tools(ctx context.Context, server string) ([]Tool, error) {
	var tools []Tool
	err := m.do(ctx, server, "listing its tools", func(cs *sdk.ClientSession) error {
		tools = nil
		for t, err := range cs.Tools(ctx, nil) {
			if err != nil {
				return err
			}
			schema, _ := asMap(t.InputSchema)
			tools = append(tools, Tool{Name: t.Name, Description: t.Description, InputSchema: schema})
		}
		return nil
	})
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools, err
}

// Call calls a tool. A tool that reports an error is not a Go error here;
// Result.IsError says so.
func (m *Manager) Call(ctx context.Context, server, tool string, args map[string]any) (*Result, error) {
	var res *sdk.CallToolResult
	err := m.do(ctx, server, "the call", func(cs *sdk.ClientSession) error {
		var err error
		res, err = cs.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
		return err
	})
	if err != nil {
		return nil, err
	}
	out := &Result{IsError: res.IsError}
	content := res.Content
	if content == nil {
		content = []sdk.Content{}
	}
	if out.Content, err = json.Marshal(content); err != nil {
		return nil, fmt.Errorf("MCP server %q: reading the result: %v", server, err)
	}
	var texts []string
	for _, c := range res.Content {
		if t, ok := c.(*sdk.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	out.Text = strings.Join(texts, "\n")
	if res.StructuredContent != nil {
		if out.Structured, err = json.Marshal(res.StructuredContent); err != nil {
			return nil, fmt.Errorf("MCP server %q: reading the structured content: %v", server, err)
		}
	}
	return out, nil
}

// Close ends every session and stops every server process it started.
func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	conns := m.conns
	m.conns = map[string]*conn{}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.mu.Lock()
			defer c.mu.Unlock()
			c.shutdown(true)
		}()
	}
	wg.Wait()
	return nil
}

// do runs f on a live session for server, starting it when needed. When f
// fails because the server went away, the session is dropped so the next
// call starts it again. what names the operation in errors. An error never
// carries a secret: a failed request names its URL, and a server that
// exits may have printed anything.
func (m *Manager) do(ctx context.Context, server, what string, f func(*sdk.ClientSession) error) (err error) {
	defer func() {
		if err != nil {
			err = errors.New(secrets.NewRedactor(m.store()).String(err.Error()))
		}
	}()
	c, err := m.conn(server)
	if err != nil {
		return err
	}
	c.calls.Add(1)
	defer c.calls.Add(-1)
	cs, proc, err := c.live(ctx, m)
	if err != nil {
		return err
	}
	err = f(cs)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		// A stdio server may still be working on the call; stop it so nothing
		// is left behind. It starts again on the next call. Not while another
		// run's call is in progress on it: serve shares one server between runs.
		if proc != nil && c.calls.Load() == 1 {
			c.drop(cs, false)
		}
		return fmt.Errorf("stopped: %v", context.Cause(ctx))
	}
	closed := errors.Is(err, sdk.ErrConnectionClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	if proc != nil && (proc.exited() || closed && proc.waitExit(time.Second)) {
		c.drop(cs, false)
		return fmt.Errorf("MCP server %q exited during %s%s", server, what, proc.why())
	}
	if closed {
		c.drop(cs, false)
		return fmt.Errorf("MCP server %q closed the connection during %s", server, what)
	}
	return fmt.Errorf("MCP server %q: %v", server, err)
}

// conn returns the connection slot for a configured server.
func (m *Manager) conn(server string) (*conn, error) {
	cfg, ok := m.servers[server]
	if !ok {
		return nil, fmt.Errorf("MCP server %q is not in %s", server, config.FileName)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("the MCP servers have been closed")
	}
	c := m.conns[server]
	if c == nil {
		c = &conn{name: server, cfg: cfg}
		m.conns[server] = c
	}
	return c, nil
}

// conn is one server's session, and its process when it runs over stdio.
type conn struct {
	name string
	cfg  config.MCPServer

	calls atomic.Int32 // calls in progress
	stale atomic.Bool  // a secret it reads changed: start again before the next call

	mu      sync.Mutex // held while starting or stopping
	session *sdk.ClientSession
	proc    *process
}

// live returns the live session, starting the server when there is none
// or its process has exited.
func (c *conn) live(ctx context.Context, m *Manager) (*sdk.ClientSession, *process, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stale := c.stale.Swap(false)
	if c.session != nil && !stale && (c.proc == nil || !c.proc.exited()) {
		return c.session, c.proc, nil
	}
	c.shutdown(stale)
	timeout := m.StartTimeout
	if timeout <= 0 {
		timeout = DefaultStartTimeout
	}
	cs, proc, err := c.connect(ctx, m.store(), timeout)
	if err != nil {
		return nil, nil, err
	}
	c.session, c.proc = cs, proc
	return cs, proc, nil
}

// drop ends cs if it is still the current session.
func (c *conn) drop(cs *sdk.ClientSession, polite bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == cs {
		c.shutdown(polite)
	}
}

// shutdown ends the session and stops the process. Polite closes the
// server's input first and gives it stopGrace to exit. Callers hold c.mu.
func (c *conn) shutdown(polite bool) {
	cs, proc := c.session, c.proc
	c.session, c.proc = nil, nil
	if proc != nil && !polite {
		proc.kill()
	}
	if cs != nil {
		closed := make(chan struct{})
		go func() { cs.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(stopGrace):
		}
	}
	if proc != nil {
		proc.waitExit(stopGrace)
		proc.kill()
		proc.waitExit(stopGrace)
	}
}

// connect starts or reaches the server and runs the MCP handshake within timeout.
func (c *conn) connect(ctx context.Context, store secrets.Store, timeout time.Duration) (*sdk.ClientSession, *process, error) {
	get := store.Get
	var transport sdk.Transport
	var proc *process
	switch c.cfg.Transport() {
	case "stdio":
		p, t, err := c.start(get)
		if err != nil {
			return nil, nil, err
		}
		proc, transport = p, t
	default:
		t, err := c.httpTransport(get)
		if err != nil {
			return nil, nil, err
		}
		transport = t
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "onq", Version: "1"}, nil)
	cs, err := client.Connect(cctx, transport, nil)
	if err == nil {
		return cs, proc, nil
	}
	if proc != nil {
		proc.kill()
		proc.waitExit(stopGrace)
	}
	switch {
	case ctx.Err() != nil:
		return nil, nil, fmt.Errorf("stopped: %v", context.Cause(ctx))
	case cctx.Err() != nil:
		return nil, nil, fmt.Errorf("MCP server %q did not finish starting within %s", c.name, timeout)
	case proc != nil && proc.exited():
		return nil, nil, fmt.Errorf("MCP server %q did not start: it exited%s", c.name, proc.why())
	}
	return nil, nil, fmt.Errorf("MCP server %q did not start: %v", c.name, err)
}

// start runs a stdio server in its own process group.
func (c *conn) start(get func(string) (string, bool)) (*process, sdk.Transport, error) {
	fail := func(err error) (*process, sdk.Transport, error) {
		return nil, nil, fmt.Errorf("MCP server %q did not start: %v", c.name, err)
	}
	argv := make([]string, len(c.cfg.Command))
	for i, a := range c.cfg.Command {
		v, err := config.Expand(a, get)
		if err != nil {
			return fail(err)
		}
		argv[i] = v
	}
	dir, err := config.Expand(c.cfg.Dir, get)
	if err != nil {
		return fail(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, secretEnvPrefix) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	for _, k := range sortedKeys(c.cfg.Env) {
		v, err := config.Expand(c.cfg.Env[k], get)
		if err != nil {
			return fail(err)
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return fail(err)
	}
	p := &process{cmd: cmd, done: make(chan struct{})}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, &p.stderr
	cmd.WaitDelay = stopGrace // then stop copying stderr even if a grandchild holds it
	inGroup(cmd)
	err = cmd.Start()
	inR.Close()
	outW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		return fail(err)
	}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, &sdk.IOTransport{Reader: outR, Writer: inW}, nil
}

// httpTransport builds the streamable HTTP transport with the configured headers.
func (c *conn) httpTransport(get func(string) (string, bool)) (sdk.Transport, error) {
	fail := func(err error) (sdk.Transport, error) {
		return nil, fmt.Errorf("MCP server %q: %v", c.name, err)
	}
	u, err := config.Expand(c.cfg.URL, get)
	if err != nil {
		return fail(err)
	}
	headers := http.Header{}
	for _, k := range sortedKeys(c.cfg.Headers) {
		v, err := config.Expand(c.cfg.Headers[k], get)
		if err != nil {
			return fail(err)
		}
		headers.Set(k, v)
	}
	return &sdk.StreamableClientTransport{
		Endpoint:             u,
		HTTPClient:           &http.Client{Transport: headerTransport{headers, hostOf(u)}},
		DisableStandaloneSSE: true,
	}, nil
}

// headerTransport adds fixed headers to every request to the server's own
// host. A redirect to another host does not get them: they hold secrets.
type headerTransport struct {
	headers http.Header
	host    string
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == t.host {
		r = r.Clone(r.Context())
		for k, v := range t.headers {
			r.Header[k] = v
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

// hostOf is the host and port of a URL, or "" when it does not parse.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// process is a running stdio server.
type process struct {
	cmd    *exec.Cmd
	stderr tail
	done   chan struct{} // closed when the process has exited
	err    error         // from Wait, once done
}

func (p *process) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// waitExit waits up to d for the process to exit and reports whether it has.
func (p *process) waitExit(d time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(d):
		return false
	}
}

// kill kills the server and everything it started.
func (p *process) kill() {
	killGroup(p.cmd)
	if p.cmd.Process != nil {
		p.cmd.Process.Kill()
	}
}

// why describes how the process ended: ": exit status 1: <last stderr line>".
func (p *process) why() string {
	var s string
	if p.exited() && p.err != nil {
		s = ": " + p.err.Error()
	}
	if line := p.stderr.lastLine(); line != "" {
		s += ": " + line
	}
	return s
}

// tail keeps the last few KiB a server wrote to stderr, for error messages.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

const tailMax = 4 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailMax {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-tailMax:]...)
	}
	return len(p), nil
}

func (t *tail) lastLine() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := strings.Split(strings.TrimRight(string(t.buf), "\n"), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// serverValues lists every config value of a server that may hold a secret.
func serverValues(s config.MCPServer) []string {
	vals := append([]string{s.Dir, s.URL}, s.Command...)
	for _, v := range s.Env {
		vals = append(vals, v)
	}
	for _, v := range s.Headers {
		vals = append(vals, v)
	}
	return vals
}

// asMap turns a decoded JSON value into a map, through JSON when needed.
func asMap(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	if v == nil {
		return nil, false
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil, false
	}
	return m, true
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func contains(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}
