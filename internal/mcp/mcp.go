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
	"maps"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/exec"
	"slices"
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
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		add(k)
		add(s.Env[k])
	}
	for _, k := range slices.Sorted(maps.Keys(s.Headers)) {
		add(k)
		add(s.Headers[k])
	}
	return b.String()
}

// Names returns the configured server names, sorted.
func (m *Manager) Names() []string {
	return slices.Sorted(maps.Keys(m.servers))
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
			if _, ok := store.Get(n); !ok && !slices.Contains(missing, n) {
				missing = append(missing, n)
			}
		}
	}
	return missing
}

// Tools lists a server's tools, sorted by name.
func (m *Manager) Tools(ctx context.Context, server string) ([]Tool, error) {
	var tools []Tool
	err := m.do(ctx, server, "listing its tools", func(ctx context.Context, cs *sdk.ClientSession) error {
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
	err := m.do(ctx, server, "the call", func(ctx context.Context, cs *sdk.ClientSession) error {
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
		// Sessions kept only for the calls still on them.
		for _, l := range c.takeRetired() {
			wg.Add(1)
			go func() {
				defer wg.Done()
				l.close(true)
			}()
		}
	}
	wg.Wait()
	return nil
}

// do runs f on a live session for server, starting it when needed. When f
// fails because the server went away, the session is dropped so the next
// call starts it again; when an HTTP server answers 404 or 401, or closes
// the connection without an answer, the session is retired and f is run once
// more on a new session. Once the server has begun to answer, or may have, f
// is not run again: a tool may do its work twice. Over HTTP/2 it may have as
// soon as the request went out. f must use the context it is given. what names
// the operation in errors. An error never carries a secret: a failed
// request names its URL, and a server that exits may have printed anything.
func (m *Manager) do(ctx context.Context, server, what string, f func(context.Context, *sdk.ClientSession) error) (err error) {
	defer func() {
		if err != nil {
			err = errors.New(secrets.NewRedactor(m.store()).String(err.Error()))
		}
	}()
	c, err := m.conn(server)
	if err != nil {
		return err
	}
	again, err := m.try(ctx, c, what, f)
	if again {
		_, err = m.try(ctx, c, what, f)
	}
	return err
}

// try is one attempt of do. again reports that an HTTP session was retired
// with f's request refused or unanswered, so another attempt on a fresh
// session may work.
func (m *Manager) try(ctx context.Context, c *conn, what string, f func(context.Context, *sdk.ClientSession) error) (again bool, err error) {
	l, err := c.acquire(ctx, m)
	if err != nil {
		return false, err
	}
	defer c.release(l)
	var post postState
	err = f(context.WithValue(ctx, postKey{}, &post), l.session)
	if err == nil {
		return false, nil
	}
	proc := l.proc
	if ctx.Err() != nil {
		// A stdio server may still be working on the call; stop it so nothing
		// is left behind. It starts again on the next call. Not while another
		// run's call is in progress on it: serve shares one server between runs.
		if proc != nil {
			c.dropUnshared(l)
		}
		return false, fmt.Errorf("stopped: %v", context.Cause(ctx))
	}
	closed := errors.Is(err, sdk.ErrConnectionClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	state := post.Load()
	cut := fmt.Errorf("MCP server %q: the connection broke before the answer to %s was complete, and it is not sent again because the server may have carried it out: %v", c.name, what, err)
	if proc == nil && (errors.Is(err, sdk.ErrSessionMissing) || state == postRefused || closed) {
		c.retire(l)
		again = state != postAnswered && state != postSent
		switch {
		case closed && again:
			return true, fmt.Errorf("MCP server %q closed the connection during %s", c.name, what)
		case tooLarge(err): // below
		case closed:
			return false, cut
		default:
			return again, fmt.Errorf("MCP server %q: %v", c.name, err)
		}
	}
	if proc == nil && tooLarge(err) {
		return false, fmt.Errorf("MCP server %q sent an event over the limit of 16 MiB during %s, which is not sent again because the server may have carried it out", c.name, what)
	}
	if proc == nil && post.broke.Load() {
		return false, cut
	}
	if proc != nil && (proc.exited() || closed && proc.waitExit(time.Second)) {
		c.drop(l)
		return false, fmt.Errorf("MCP server %q exited during %s%s", c.name, what, proc.why())
	}
	if closed {
		c.drop(l)
		return false, fmt.Errorf("MCP server %q closed the connection during %s", c.name, what)
	}
	return false, fmt.Errorf("MCP server %q: %v", c.name, err)
}

// postKey holds the *postState headerTransport keeps for one attempt. The
// SDK's error does not tell whether the server had the request: a connection
// it calls closed may have broken in the middle of an answer, or because of
// another call on it.
type postKey struct{}

// postState is how far the attempt's latest POST has come.
type postState struct {
	atomic.Int32
	broke atomic.Bool // the connection failed after it went out, before the answer's end
}

const (
	postNone     int32 = iota // none went out
	postSent                  // on its way
	postDropped               // it failed with not one byte of an answer
	postRefused               // 404 or 401: the session or the token is no longer good
	postAnswered              // any other answer has begun, or may have
)

// tooLarge reports whether err is the SDK's for an event over its limit,
// which it gives no type.
func tooLarge(err error) bool { return strings.Contains(err.Error(), "SSE event exceeded ") }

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

// conn is one server's slot: the session new calls use, and older ones
// still finishing calls.
type conn struct {
	name string
	cfg  config.MCPServer

	stale atomic.Bool // a secret it reads changed: start again before the next call

	mu  sync.Mutex // held while starting or stopping the current session
	cur *link      // nil until a call needs it

	// refs guards every link's calls and the retired links. It is never
	// held while waiting, so a call ends even as another one connects.
	refs    sync.Mutex
	retired map[*link]bool // no longer current, with calls still on them
}

// link is one session, and its process when it runs over stdio.
type link struct {
	session *sdk.ClientSession
	proc    *process
	calls   int // in progress; guarded by conn.refs
	once    sync.Once
}

// acquire returns the live session with one more call on it, starting the
// server when there is none, its process has exited or a secret it reads
// changed. Calls still on an outdated session finish on it.
func (c *conn) acquire(ctx context.Context, m *Manager) (*link, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stale := c.stale.Swap(false)
	if l := c.cur; l != nil {
		exited := l.proc != nil && l.proc.exited()
		if !stale && !exited {
			c.count(l, 1)
			return l, nil
		}
		if exited || !c.setAside(l) {
			c.shutdown(stale)
		}
	}
	timeout := c.cfg.StartTimeoutDuration()
	if timeout <= 0 {
		timeout = m.StartTimeout
	}
	if timeout <= 0 {
		timeout = DefaultStartTimeout
	}
	cs, proc, err := c.connect(ctx, m.store(), timeout)
	if err != nil {
		return nil, err
	}
	c.cur = &link{session: cs, proc: proc}
	c.count(c.cur, 1)
	return c.cur, nil
}

// release ends one call on l, and closes l when it was the last one on a
// retired session.
func (c *conn) release(l *link) {
	if c.count(l, -1) > 0 {
		return
	}
	c.refs.Lock()
	last := c.retired[l]
	delete(c.retired, l)
	c.refs.Unlock()
	if last {
		l.close(true)
	}
}

// count changes how many calls l has in progress and returns the new number.
func (c *conn) count(l *link, by int) int {
	c.refs.Lock()
	defer c.refs.Unlock()
	l.calls += by
	return l.calls
}

// setAside stops new calls using l, and reports whether calls still on it
// keep it open; the last of them closes it. Callers hold c.mu.
func (c *conn) setAside(l *link) bool {
	c.refs.Lock()
	defer c.refs.Unlock()
	if l.calls == 0 {
		return false
	}
	if c.retired == nil {
		c.retired = map[*link]bool{}
	}
	c.retired[l] = true
	if c.cur == l {
		c.cur = nil
	}
	return true
}

// takeRetired returns the retired links, for Close to close.
func (c *conn) takeRetired() []*link {
	c.refs.Lock()
	defer c.refs.Unlock()
	var ls []*link
	for l := range c.retired {
		ls = append(ls, l)
	}
	c.retired = nil
	return ls
}

// retire stops new calls using l; the caller has a call on it.
func (c *conn) retire(l *link) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur == l {
		c.setAside(l)
	}
}

// drop ends l at once, whatever calls are on it: it no longer works.
func (c *conn) drop(l *link) {
	c.mu.Lock()
	if c.cur == l {
		c.cur = nil
	}
	c.mu.Unlock()
	l.close(false)
}

// dropUnshared drops l unless another call is in progress on it. It holds
// c.mu throughout, so no new call can start on l meanwhile.
func (c *conn) dropUnshared(l *link) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.count(l, 0) > 1 {
		return
	}
	if c.cur == l {
		c.cur = nil
	}
	l.close(false)
}

// shutdown closes the current session. Callers hold c.mu.
func (c *conn) shutdown(polite bool) {
	if l := c.cur; l != nil {
		c.cur = nil
		l.close(polite)
	}
}

// close ends the session and stops the process, once. Polite closes the
// server's input first and gives it stopGrace to exit.
func (l *link) close(polite bool) {
	l.once.Do(func() {
		if l.proc != nil && !polite {
			l.proc.kill()
		}
		closed := make(chan struct{})
		go func() { l.session.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(stopGrace):
		}
		if l.proc != nil {
			l.proc.waitExit(stopGrace)
			l.proc.kill()
			l.proc.waitExit(stopGrace)
		}
	})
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

// start runs a stdio server in its own process group, which is stopped when
// the server exits.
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
		if !strings.HasPrefix(kv, secrets.EnvPrefix) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(c.cfg.Env)) {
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
	errR, errW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		return fail(err)
	}
	p := &process{cmd: cmd, done: make(chan struct{})}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	p.stopGroup, err = startGroup(cmd)
	inR.Close()
	outW.Close()
	errW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		errR.Close()
		return fail(err)
	}
	copied := make(chan struct{})
	go func() { io.Copy(&p.stderr, errR); close(copied) }()
	go func() {
		p.err = cmd.Wait()
		p.stopGroup() // what it started has nobody to serve, and holds stderr
		select {
		case <-copied:
		case <-time.After(stopGrace): // something that left the group holds it
		}
		errR.Close()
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
	at, err := url.Parse(u)
	if err != nil {
		at = &url.URL{} // connecting says what is wrong with it
	}
	headers := http.Header{}
	for _, k := range slices.Sorted(maps.Keys(c.cfg.Headers)) {
		v, err := config.Expand(c.cfg.Headers[k], get)
		if err != nil {
			return fail(err)
		}
		headers.Set(k, v)
	}
	return &sdk.StreamableClientTransport{
		Endpoint:             u,
		HTTPClient:           &http.Client{Transport: headerTransport{headers, at.Scheme, at.Host, c.cfg.HTTPTransport()}},
		DisableStandaloneSSE: true,
	}, nil
}

// headerTransport adds fixed headers to every request to the server's own
// scheme and host. A redirect to another host, or from https to http, does
// not get them: they hold secrets.
type headerTransport struct {
	headers http.Header
	scheme  string
	host    string
	base    http.RoundTripper
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == t.host && r.URL.Scheme == t.scheme {
		r = r.Clone(r.Context())
		for k, v := range t.headers {
			r.Header[k] = v
		}
	}
	post, ok := r.Context().Value(postKey{}).(*postState)
	if !ok {
		return t.base.RoundTrip(r)
	}
	if r.Method != http.MethodPost { // a GET resumes the answer to a POST
		resp, err := t.base.RoundTrip(r)
		if err == nil && resp.StatusCode == http.StatusOK {
			post.broke.Store(false)
			resp.Body = &answerBody{ReadCloser: resp.Body, broke: &post.broke}
		}
		return resp, err
	}
	post.Store(postSent)
	// An answer cut off in its headers is only an error below, so watch for its
	// first byte. HTTP/2 reports that byte only once the headers are whole:
	// there a request that went out may have been answered. A field whose name
	// starts with a colon goes out on HTTP/2 alone, whatever the URL says.
	var out, begun atomic.Bool
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		GotFirstResponseByte: func() { begun.Store(true) },
		WroteHeaderField: func(name string, _ []string) {
			out.Store(true)
			if strings.HasPrefix(name, ":") {
				begun.Store(true)
			}
		},
	}))
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		post.broke.Store(out.Load())
		switch {
		case !out.Load():
			post.Store(postNone)
		case !begun.Load() && !errors.Is(err, io.ErrUnexpectedEOF): // that is part of a TLS record
			post.Store(postDropped)
		default:
			post.Store(postAnswered)
		}
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized {
		post.Store(postRefused)
		return resp, nil
	}
	post.Store(postAnswered)
	resp.Body = &answerBody{ReadCloser: resp.Body, broke: &post.broke}
	return resp, nil
}

// answerBody notes when the connection fails under the body of an answer: the
// SDK's error does not always say.
type answerBody struct {
	io.ReadCloser
	broke  *atomic.Bool
	closed atomic.Bool
}

func (b *answerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && !b.closed.Load() && !errors.Is(err, context.Canceled) {
		b.broke.Store(true)
	}
	return n, err
}

func (b *answerBody) Close() error {
	b.closed.Store(true)
	return b.ReadCloser.Close()
}

// process is a running stdio server.
type process struct {
	cmd       *exec.Cmd
	stopGroup func()
	stderr    tail
	done      chan struct{} // closed when the process has exited
	err       error         // from Wait, once done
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
	p.stopGroup()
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
