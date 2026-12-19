package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/mcp/mcpfake"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

var fakeBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "onq-mcp-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeBin, err = mcpfake.Build(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// stdioServer returns a config for the fake over stdio, logging to a file
// in a temp dir, and the log's path.
func stdioServer(t *testing.T, flags ...string) (config.MCPServer, string) {
	log := filepath.Join(t.TempDir(), "fake.log")
	return config.MCPServer{Command: append([]string{fakeBin, "-log", log}, flags...)}, log
}

// logged returns the pids on lines of the log that start with what.
func logged(t *testing.T, log, what string) []int {
	t.Helper()
	b, _ := os.ReadFile(log)
	var pids []int
	for _, line := range strings.Split(string(b), "\n") {
		if w, pid, ok := strings.Cut(line, " "); ok && w == what {
			n, _ := strconv.Atoi(pid)
			pids = append(pids, n)
		}
	}
	return pids
}

// assertGone fails unless every process started under log has exited.
func assertGone(t *testing.T, log string) {
	t.Helper()
	pids := logged(t, log, "start")
	if len(pids) == 0 {
		t.Fatal("the fake never started")
	}
	deadline := time.Now().Add(3 * time.Second)
	for _, pid := range pids {
		for alive(pid) {
			if time.Now().After(deadline) {
				t.Fatalf("process %d is still running", pid)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestStdioCallsReuseOneSession(t *testing.T) {
	srv, log := stdioServer(t)
	m := NewManager(map[string]config.MCPServer{"fake": srv}, nil)
	ctx := context.Background()
	res, err := m.Call(ctx, "fake", "echo", map[string]any{"text": "hi", "times": 2})
	if err != nil || res.Text != "hi hi" || res.IsError {
		t.Fatalf("echo: %+v, %v", res, err)
	}
	if got := string(res.Content); got != `[{"type":"text","text":"hi hi"}]` {
		t.Errorf("content %s", got)
	}
	res, err = m.Call(ctx, "fake", "structured", map[string]any{"n": 21})
	if err != nil || string(res.Structured) != `{"double":42,"n":21}` {
		t.Fatalf("structured: %+v, %v", res, err)
	}
	if n := len(logged(t, log, "handshake")); n != 1 {
		t.Errorf("%d handshakes, want 1", n)
	}
	tools, err := m.Tools(ctx, "fake")
	if err != nil || len(tools) != 7 || tools[0].Name != "echo" || tools[0].InputSchema["type"] != "object" {
		t.Fatalf("tools: %+v, %v", tools, err)
	}
	m.Close()
	assertGone(t, log)
	if _, err := m.Call(ctx, "fake", "echo", map[string]any{"text": "x"}); err == nil {
		t.Error("a call after Close worked")
	}
}

func TestHTTPHeaderFromSecret(t *testing.T) {
	fake := &mcpfake.Fake{}
	ts := httptest.NewServer(fake.Handler())
	defer ts.Close()
	store := secrets.FromEnv([]string{"ONQ_SECRET_FAKE_TOKEN=s3cret-value-91"})
	srv := config.MCPServer{URL: ts.URL, Headers: map[string]string{mcpfake.TokenHeader: "${secrets.fake_token}"}}
	m := NewManager(map[string]config.MCPServer{"remote": srv}, store)
	defer m.Close()
	ctx := context.Background()
	res, err := m.Call(ctx, "remote", "needs_header", nil)
	if err != nil || res.IsError {
		t.Fatalf("needs_header: %+v, %v", res, err)
	}
	if fake.LastToken() != "s3cret-value-91" {
		t.Errorf("the server saw %q", fake.LastToken())
	}
	if strings.Contains(string(res.Content)+res.Text, "s3cret") {
		t.Error("the secret is in the result")
	}
	if _, err := m.Call(ctx, "remote", "echo", map[string]any{"text": "again"}); err != nil {
		t.Fatal(err)
	}
	if fake.Handshakes() != 1 {
		t.Errorf("%d handshakes, want 1", fake.Handshakes())
	}

	// Without the header the tool reports an error.
	bare := NewManager(map[string]config.MCPServer{"remote": {URL: ts.URL}}, nil)
	defer bare.Close()
	res, err = bare.Call(ctx, "remote", "needs_header", nil)
	if err != nil || !res.IsError || !strings.Contains(res.Text, "missing") {
		t.Errorf("no header: %+v, %v", res, err)
	}
}

func TestFailures(t *testing.T) {
	cases := []struct {
		name    string
		flags   []string
		command []string // instead of the fake
		url     bool     // an http server that is not listening
		tool    string
		want    string
	}{
		{name: "not configured", tool: "echo", want: `MCP server "nope" is not in config.yaml`},
		{name: "no such program", command: []string{"/no/such/program-onq"}, tool: "echo", want: `MCP server "s" did not start: fork/exec /no/such/program-onq`},
		{name: "crashes", flags: []string{"-crash"}, tool: "echo", want: `MCP server "s" did not start: it exited: exit status 1: fakemcp: crashing on purpose`},
		{name: "hangs", flags: []string{"-hang", "-spawn"}, tool: "echo", want: `MCP server "s" did not finish starting within 500ms`},
		{name: "exits mid-call", tool: "exit", want: `MCP server "s" exited during the call: exit status 3: fakemcp: exiting mid-call on purpose`},
		{name: "unknown tool", tool: "nope", want: `MCP server "s": `},
		{name: "http not listening", url: true, tool: "echo", want: `MCP server "s" did not start: `},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, log := stdioServer(t, c.flags...)
			if c.command != nil {
				srv = config.MCPServer{Command: c.command}
				if runtime.GOOS == "windows" {
					c.want = `MCP server "s" did not start:`
				}
			}
			if c.url {
				ts := httptest.NewServer(nil)
				ts.Close()
				srv = config.MCPServer{URL: ts.URL}
			}
			name := "s"
			if c.name == "not configured" {
				name = "nope"
			}
			m := NewManager(map[string]config.MCPServer{"s": srv}, nil)
			m.StartTimeout = 500 * time.Millisecond
			start := time.Now()
			_, err := m.Call(context.Background(), name, c.tool, map[string]any{"text": "x"})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("took %s", d)
			}
			m.Close()
			if c.command == nil && !c.url && name == "s" {
				assertGone(t, log)
			}
		})
	}
}

func TestRestartAfterExit(t *testing.T) {
	srv, log := stdioServer(t)
	m := NewManager(map[string]config.MCPServer{"s": srv}, nil)
	defer m.Close()
	ctx := context.Background()
	if _, err := m.Call(ctx, "s", "exit", nil); err == nil {
		t.Fatal("exit worked")
	}
	res, err := m.Call(ctx, "s", "echo", map[string]any{"text": "back"})
	if err != nil || res.Text != "back" {
		t.Fatalf("after restart: %+v, %v", res, err)
	}
	if n := len(logged(t, log, "handshake")); n != 2 {
		t.Errorf("%d handshakes, want 2", n)
	}
}

func TestCancelStopsTheServer(t *testing.T) {
	srv, log := stdioServer(t, "-spawn")
	m := NewManager(map[string]config.MCPServer{"s": srv}, nil)
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := m.Call(ctx, "s", "sleep", map[string]any{"seconds": 30})
	if err == nil || !strings.HasPrefix(err.Error(), "stopped: ") {
		t.Fatalf("error %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s to stop", d)
	}
	assertGone(t, log)
}

func TestMissingSecrets(t *testing.T) {
	store := secrets.FromEnv([]string{"ONQ_SECRET_HAVE=x"})
	m := NewManager(map[string]config.MCPServer{
		"s": {URL: "https://example.com/${secrets.have}", Headers: map[string]string{"A": "${secrets.gone}"}},
	}, store)
	if got := m.MissingSecrets("s"); len(got) != 1 || got[0] != "gone" {
		t.Errorf("missing %v", got)
	}
	_, err := m.Call(context.Background(), "s", "echo", nil)
	if err == nil || !strings.Contains(err.Error(), `secret "gone" is not defined`) {
		t.Errorf("error %v", err)
	}
}

// TestSetSecrets checks a changed secret reaches a server already in use,
// and a secret added later stops being missing.
func TestSetSecrets(t *testing.T) {
	fake := &mcpfake.Fake{}
	ts := httptest.NewServer(fake.Handler())
	defer ts.Close()
	srv := config.MCPServer{URL: ts.URL, Headers: map[string]string{mcpfake.TokenHeader: "${secrets.fake_token}"}}
	m := NewManager(map[string]config.MCPServer{"remote": srv}, secrets.FromEnv(nil))
	defer m.Close()
	if got := m.MissingSecrets("remote"); len(got) != 1 {
		t.Fatalf("missing %v", got)
	}
	ctx := context.Background()
	for _, token := range []string{"first-token-11", "second-token-22"} {
		m.SetSecrets(secrets.FromEnv([]string{"ONQ_SECRET_FAKE_TOKEN=" + token}))
		if got := m.MissingSecrets("remote"); len(got) != 0 {
			t.Errorf("still missing %v", got)
		}
		if res, err := m.Call(ctx, "remote", "needs_header", nil); err != nil || res.IsError {
			t.Fatalf("needs_header: %+v, %v", res, err)
		}
		if fake.LastToken() != token {
			t.Errorf("the server saw %q, want %q", fake.LastToken(), token)
		}
	}
}

// TestErrorsHideSecrets checks a failed request, which names its URL, does
// not print a secret the URL holds.
func TestErrorsHideSecrets(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	url := ts.URL
	ts.Close() // nothing listens there now
	store := secrets.FromEnv([]string{"ONQ_SECRET_KEY=s3cret-value-91"})
	m := NewManager(map[string]config.MCPServer{"s": {URL: url + "/mcp?key=${secrets.key}"}}, store)
	defer m.Close()
	_, err := m.Tools(context.Background(), "s")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error %v", err)
	}
}

// TestHeadersStayOnTheServersHost checks a redirect to another host is not
// sent the configured headers.
func TestHeadersStayOnTheServersHost(t *testing.T) {
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization") + r.Header.Get("X-Key")
	}))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Key") != "k" {
			t.Error("the server's own host did not get the header")
		}
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer first.Close()
	cn := &conn{name: "s", cfg: config.MCPServer{URL: first.URL, Headers: map[string]string{"Authorization": "Bearer b", "X-Key": "k"}}}
	tr, err := cn.httpTransport(secrets.FromEnv(nil).Get)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.(*sdk.StreamableClientTransport).HTTPClient.Get(first.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got != "" {
		t.Errorf("another host was sent %q", got)
	}
}

// TestCancelLeavesAnotherRunsCall checks a stopped call does not kill a
// stdio server while another call on it is in progress.
func TestCancelLeavesAnotherRunsCall(t *testing.T) {
	srv, _ := stdioServer(t)
	m := NewManager(map[string]config.MCPServer{"s": srv}, nil)
	defer m.Close()
	if _, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "up"}); err != nil {
		t.Fatal(err)
	}
	long := make(chan error, 1)
	go func() {
		_, err := m.Call(context.Background(), "s", "sleep", map[string]any{"seconds": 2})
		long <- err
	}()
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := m.Call(ctx, "s", "sleep", map[string]any{"seconds": 30}); err == nil || !strings.HasPrefix(err.Error(), "stopped: ") {
		t.Fatalf("error %v", err)
	}
	if err := <-long; err != nil {
		t.Errorf("the other call failed: %v", err)
	}
}

// TestStdioChildEnvStripsSecrets checks that ONQ_SECRET_* variables in OnQ's
// environment are never inherited by a stdio MCP server child, while variables
// explicitly configured under env are expanded and passed.
func TestStdioChildEnvStripsSecrets(t *testing.T) {
	t.Setenv("ONQ_SECRET_LEAK_CHECK", "super-secret-leak-99")
	envDump := filepath.Join(t.TempDir(), "child.env")
	srv := config.MCPServer{
		Command: []string{"sh", "-c", fmt.Sprintf("env > %q; exec %q", envDump, fakeBin)},
		Env:     map[string]string{"EXPLICIT_KEY": "${secrets.allowed}"},
	}
	store := secrets.Map{"allowed": "allowed-val-42"}
	m := NewManager(map[string]config.MCPServer{"s": srv}, store)
	defer m.Close()
	if _, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "hi"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if strings.Contains(got, "ONQ_SECRET_LEAK_CHECK") || strings.Contains(got, "super-secret-leak-99") {
		t.Errorf("stdio MCP child inherited ONQ_SECRET_* from parent env:\n%s", got)
	}
	if !strings.Contains(got, "EXPLICIT_KEY=allowed-val-42") {
		t.Errorf("stdio MCP child missing configured env EXPLICIT_KEY:\n%s", got)
	}
}

// TestHTTPServerRestartRecovers checks a call on a session the server has
// forgotten, as after its restart, connects again and goes through, both
// for a plain 404 and for one that carries a JSON-RPC error.
func TestHTTPServerRestartRecovers(t *testing.T) {
	for _, body := range []string{"plain", "json-rpc"} {
		t.Run(body, func(t *testing.T) {
			var handler atomic.Pointer[http.Handler]
			var refused atomic.Int32
			start := func() {
				h := (&mcpfake.Fake{}).Handler()
				handler.Store(&h)
			}
			start()
			var known sync.Map // session ids the running server gave out
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				id := r.Header.Get("Mcp-Session-Id")
				if _, ok := known.Load(id); id != "" && !ok {
					refused.Add(1)
					if body == "json-rpc" {
						b, _ := io.ReadAll(r.Body)
						var msg struct {
							ID json.RawMessage `json:"id"`
						}
						json.Unmarshal(b, &msg)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32001,"message":"Session not found"}}`, msg.ID)
						return
					}
					http.Error(w, "session not found", http.StatusNotFound)
					return
				}
				rec := &sessionRecorder{ResponseWriter: w, known: &known}
				(*handler.Load()).ServeHTTP(rec, r)
			}))
			defer ts.Close()
			m := NewManager(map[string]config.MCPServer{"remote": {URL: ts.URL}}, nil)
			defer m.Close()
			ctx := context.Background()
			if _, err := m.Call(ctx, "remote", "echo", map[string]any{"text": "up"}); err != nil {
				t.Fatal(err)
			}
			n := 0
			known.Range(func(any, any) bool { n++; return true })
			if n == 0 {
				t.Fatal("the fake gave no session id, so this tests nothing")
			}
			for i := 0; i < 2; i++ {
				known.Clear()
				start()
				res, err := m.Call(ctx, "remote", "echo", map[string]any{"text": "back"})
				if err != nil || res.Text != "back" {
					t.Fatalf("after restart %d: %+v, %v", i+1, res, err)
				}
			}
			if refused.Load() == 0 {
				t.Error("the server refused no request")
			}
		})
	}
}

// TestHTTPNotFoundRetriesOnce checks a server that answers every call 404
// is tried twice, not forever.
func TestHTTPNotFoundRetriesOnce(t *testing.T) {
	fake := (&mcpfake.Fake{}).Handler()
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"tools/call"`) {
			calls.Add(1)
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		fake.ServeHTTP(w, r)
	}))
	defer ts.Close()
	m := NewManager(map[string]config.MCPServer{"remote": {URL: ts.URL}}, nil)
	defer m.Close()
	if _, err := m.Call(context.Background(), "remote", "echo", map[string]any{"text": "x"}); err == nil {
		t.Error("the call worked")
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("%d calls, want 2", n)
	}
}

// TestHTTPUnauthorizedRecoversOnce checks an HTTP 401 retires the session
// and retries once, recovering when the new session succeeds and stopping
// after a single retry without leaking secrets when 401 persists.
func TestHTTPUnauthorizedRecoversOnce(t *testing.T) {
	t.Run("recovers", func(t *testing.T) {
		var handler atomic.Pointer[http.Handler]
		start := func() {
			h := (&mcpfake.Fake{}).Handler()
			handler.Store(&h)
		}
		start()
		var first401 atomic.Bool
		var refused atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), `"tools/call"`) && first401.CompareAndSwap(true, false) {
				refused.Add(1)
				start()
				http.Error(w, "session expired", http.StatusUnauthorized)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			(*handler.Load()).ServeHTTP(w, r)
		}))
		defer ts.Close()
		m := NewManager(map[string]config.MCPServer{"remote": {URL: ts.URL}}, nil)
		defer m.Close()
		ctx := context.Background()
		if _, err := m.Call(ctx, "remote", "echo", map[string]any{"text": "up"}); err != nil {
			t.Fatal(err)
		}
		first401.Store(true)
		res, err := m.Call(ctx, "remote", "echo", map[string]any{"text": "recovered"})
		if err != nil || res.Text != "recovered" {
			t.Fatalf("after 401: %+v, %v", res, err)
		}
		if refused.Load() != 1 {
			t.Errorf("refused %d times, want 1", refused.Load())
		}
	})

	t.Run("retries once and hides secrets", func(t *testing.T) {
		fake := (&mcpfake.Fake{}).Handler()
		var calls atomic.Int32
		secretVal := "top-secret-bearer-401"
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), `"tools/call"`) {
				calls.Add(1)
				http.Error(w, "unauthorized for "+secretVal, http.StatusUnauthorized)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			fake.ServeHTTP(w, r)
		}))
		defer ts.Close()
		store := secrets.Map{"tok": secretVal}
		m := NewManager(map[string]config.MCPServer{
			"remote": {URL: ts.URL, Headers: map[string]string{"Authorization": "Bearer ${secrets.tok}"}},
		}, store)
		defer m.Close()
		_, err := m.Call(context.Background(), "remote", "echo", map[string]any{"text": "x"})
		if err == nil {
			t.Fatal("expected error on persistent 401")
		}
		if strings.Contains(err.Error(), secretVal) {
			t.Errorf("error leaked secret: %v", err)
		}
		if n := calls.Load(); n != 2 {
			t.Errorf("%d calls, want 2", n)
		}
	})
}

// TestHTTPClosedConnectionRecoversOnce checks an unexpected HTTP connection
// close retires the session and retries once, recovering when the fresh
// session succeeds and stopping after one retry when closes persist.
func TestHTTPClosedConnectionRecoversOnce(t *testing.T) {
	t.Run("recovers", func(t *testing.T) {
		fake := (&mcpfake.Fake{}).Handler()
		var dropNext atomic.Bool
		var dropped atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), `"tools/call"`) && dropNext.CompareAndSwap(true, false) {
				dropped.Add(1)
				if hj, ok := w.(http.Hijacker); ok {
					if c, _, err := hj.Hijack(); err == nil {
						c.Close()
						return
					}
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			fake.ServeHTTP(w, r)
		}))
		defer ts.Close()
		m := NewManager(map[string]config.MCPServer{"remote": {URL: ts.URL}}, nil)
		defer m.Close()
		ctx := context.Background()
		if _, err := m.Call(ctx, "remote", "echo", map[string]any{"text": "up"}); err != nil {
			t.Fatal(err)
		}
		dropNext.Store(true)
		res, err := m.Call(ctx, "remote", "echo", map[string]any{"text": "back"})
		if err != nil || res.Text != "back" {
			t.Fatalf("after closed conn: %+v, %v", res, err)
		}
		if dropped.Load() != 1 {
			t.Errorf("dropped %d times, want 1", dropped.Load())
		}
	})

	t.Run("retries once", func(t *testing.T) {
		fake := (&mcpfake.Fake{}).Handler()
		var calls atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), `"tools/call"`) {
				calls.Add(1)
				if hj, ok := w.(http.Hijacker); ok {
					if c, _, err := hj.Hijack(); err == nil {
						c.Close()
						return
					}
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			fake.ServeHTTP(w, r)
		}))
		defer ts.Close()
		m := NewManager(map[string]config.MCPServer{"remote": {URL: ts.URL}}, nil)
		defer m.Close()
		if _, err := m.Call(context.Background(), "remote", "echo", map[string]any{"text": "x"}); err == nil {
			t.Fatal("expected error on persistent closed connection")
		}
		if n := calls.Load(); n != 2 {
			t.Errorf("%d calls, want 2", n)
		}
	})
}

type sessionRecorder struct {
	http.ResponseWriter
	known *sync.Map
}

func (r *sessionRecorder) WriteHeader(code int) {
	if id := r.Header().Get("Mcp-Session-Id"); id != "" {
		r.known.Store(id, true)
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *sessionRecorder) Flush() { r.ResponseWriter.(http.Flusher).Flush() }

func (r *sessionRecorder) Write(b []byte) (int, error) {
	if id := r.Header().Get("Mcp-Session-Id"); id != "" {
		r.known.Store(id, true)
	}
	return r.ResponseWriter.Write(b)
}

// TestHeadersNeedTheServersScheme checks an https server's headers are not
// sent in the clear when it redirects to http on the same host.
func TestHeadersNeedTheServersScheme(t *testing.T) {
	var got string
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Key")
	}))
	defer plain.Close()
	c := &conn{name: "s", cfg: config.MCPServer{URL: strings.Replace(plain.URL, "http://", "HTTPS://", 1), Headers: map[string]string{"X-Key": "k"}}}
	tr, err := c.httpTransport(secrets.FromEnv(nil).Get)
	if err != nil {
		t.Fatal(err)
	}
	client := tr.(*sdk.StreamableClientTransport).HTTPClient
	resp, err := client.Get(plain.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got != "" {
		t.Errorf("the header was sent over plain http: %q", got)
	}
}

// TestSecretChangeLetsCallsFinish checks a changed secret starts a new
// server for new calls and leaves the old one until its calls are done.
func TestSecretChangeLetsCallsFinish(t *testing.T) {
	srv, log := stdioServer(t)
	srv.Env = map[string]string{"KEY": "${secrets.key}"}
	m := NewManager(map[string]config.MCPServer{"s": srv}, secrets.Map{"key": "one"})
	ctx := context.Background()
	if _, err := m.Call(ctx, "s", "echo", map[string]any{"text": "up"}); err != nil {
		t.Fatal(err)
	}
	long := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := m.Call(ctx, "s", "sleep", map[string]any{"seconds": 3 + float64(i)})
			long <- err
		}()
	}
	time.Sleep(300 * time.Millisecond)
	m.SetSecrets(secrets.Map{"key": "two"})
	began := time.Now()
	if _, err := m.Call(ctx, "s", "echo", map[string]any{"text": "new"}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > 2*time.Second {
		t.Errorf("the new call waited %s for the old ones", d)
	}
	pids := logged(t, log, "start")
	if len(pids) != 2 {
		t.Fatalf("started %v, want two servers", pids)
	}
	if err := <-long; err != nil {
		t.Errorf("a call in progress failed: %v", err)
	}
	if !alive(pids[0]) {
		t.Error("the old server stopped before its last call was done")
	}
	if err := <-long; err != nil {
		t.Errorf("a call in progress failed: %v", err)
	}
	for end := time.Now().Add(5 * time.Second); alive(pids[0]); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the old server is still running after its calls are done")
		}
	}
	if !alive(pids[1]) {
		t.Error("the new server stopped too")
	}
	m.Close()
	assertGone(t, log)
}

// TestCloseStopsRetiredServers checks Close also stops a server kept only
// for the calls still on it.
func TestCloseStopsRetiredServers(t *testing.T) {
	srv, log := stdioServer(t)
	srv.Env = map[string]string{"KEY": "${secrets.key}"}
	m := NewManager(map[string]config.MCPServer{"s": srv}, secrets.Map{"key": "one"})
	long := make(chan struct{})
	go func() {
		m.Call(context.Background(), "s", "sleep", map[string]any{"seconds": 30})
		close(long)
	}()
	time.Sleep(700 * time.Millisecond)
	m.SetSecrets(secrets.Map{"key": "two"})
	if _, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "new"}); err != nil {
		t.Fatal(err)
	}
	m.Close()
	assertGone(t, log)
	select {
	case <-long:
	case <-time.After(5 * time.Second):
		t.Error("the call on the old server never returned")
	}
}

func TestHTTPNetworkPolicy(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte("network: {allow_private: false}\nmcp_servers:\n  local:\n    url: http://localhost:8377/mcp\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(cfg.MCPServers, nil)
	defer m.Close()
	if _, err := m.Tools(t.Context(), "local"); err == nil || !strings.Contains(err.Error(), "network policy blocked") {
		t.Fatalf("expected blocked MCP connection, got %v", err)
	}
}
