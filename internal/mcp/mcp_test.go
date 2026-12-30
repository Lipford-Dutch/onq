package mcp

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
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

// TestRedirects checks a call follows a redirect only within the server's
// origin and with its method kept, and that nothing is sent anywhere else.
func TestRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	mux := http.NewServeMux()
	var changed atomic.Int32
	fake := (&mcpfake.Fake{}).Handler()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			changed.Add(1)
		}
		fake.ServeHTTP(w, r)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	for _, c := range []struct {
		name, to string
		status   int
		ok       bool
	}{
		{"/same307", server.URL + "/mcp", http.StatusTemporaryRedirect, true},
		{"/same308", server.URL + "/mcp", http.StatusPermanentRedirect, true},
		{"/same302", server.URL + "/mcp", http.StatusFound, false},
		{"/other307", other.URL, http.StatusTemporaryRedirect, false},
		{"/other308", other.URL, http.StatusPermanentRedirect, false},
		{"/other302", other.URL, http.StatusFound, false},
	} {
		t.Run(c.name[1:], func(t *testing.T) {
			mux.Handle(c.name, http.RedirectHandler(c.to, c.status))
			m := NewManager(map[string]config.MCPServer{"s": {URL: server.URL + c.name}}, nil)
			defer m.Close()
			res, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "hi"})
			if c.ok && (err != nil || res.Text != "hi") {
				t.Errorf("got %+v, %v", res, err)
			}
			if !c.ok && err == nil {
				t.Errorf("the redirect was followed: %+v", res)
			}
		})
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the other origin got %d requests", n)
	}
	if n := changed.Load(); n != 0 {
		t.Errorf("%d calls became a GET", n)
	}
}

// TestEventSizeLimit checks an answer over 16 MiB in one event is refused,
// and one below it is read.
func TestEventSizeLimit(t *testing.T) {
	server := httptest.NewServer((&mcpfake.Fake{}).Handler())
	defer server.Close()
	m := NewManager(map[string]config.MCPServer{"s": {URL: server.URL}}, nil)
	defer m.Close()
	mib := strings.Repeat("x", 1<<20-1) // echo puts a space between copies
	if res, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": mib, "times": 15}); err != nil || len(res.Text) != 15<<20-1 {
		t.Fatalf("15 MiB: %v", err)
	}
	if _, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": mib, "times": 17}); err == nil {
		t.Error("an event over 16 MiB was accepted")
	} else if !strings.Contains(err.Error(), "over the limit of 16 MiB") {
		t.Errorf("the error does not name the limit: %v", err)
	}
}

// TestAnsweredCallRunsOnce checks a call the server has begun to answer is
// never sent again, however the answer fails, on the current protocol and on
// the older one, where one bad answer ends the whole session.
func TestAnsweredCallRunsOnce(t *testing.T) {
	const small = `data: {"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","content":[{"type":"text","text":"small"}]}}` + "\n\n"
	stream := func(w http.ResponseWriter, text string) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, text)
		w.(http.Flusher).Flush()
	}
	large := func(w http.ResponseWriter, id string) {
		stream(w, fmt.Sprintf(strings.Replace(small, "small", strings.Repeat("x", 17<<20), 1), id))
	}
	cut := func(w http.ResponseWriter) { panic(http.ErrAbortHandler) }
	// raw writes text as the whole answer, headers and all, and hangs up.
	raw := func(text string) func(http.ResponseWriter, string) {
		return func(w http.ResponseWriter, _ string) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			io.WriteString(c, text)
			c.Close()
		}
	}
	for _, c := range []struct {
		name          string
		first, second func(w http.ResponseWriter, id string)
		want          string
	}{
		{"large then large", large, large, "over the limit of 16 MiB"},
		{"large then small", large, nil, "over the limit of 16 MiB"},
		{"cut in the status line", raw("HTTP/1.1 200"), nil, ""},
		{"cut in the headers", raw("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n"), nil, "not sent again"},
		{"cut after the headers", raw("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 9\r\n\r\n"), nil, ""},
		{"json cut short", func(w http.ResponseWriter, _ string) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":`)
			w.(http.Flusher).Flush()
			cut(w)
		}, nil, ""},
		{"json that is not json", func(w http.ResponseWriter, _ string) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":`)
		}, nil, ""},
		{"stream cut before an event", func(w http.ResponseWriter, _ string) { stream(w, ": hi\n\n"); cut(w) }, nil, ""},
		{"event that is not json", func(w http.ResponseWriter, _ string) { stream(w, "data: {\n\n") }, nil, ""},
		{"stream cut and gone when resumed", func(w http.ResponseWriter, _ string) {
			stream(w, "id: 1\nretry: 1\ndata:\n\n")
			cut(w)
		}, nil, ""},
		{"server error", func(w http.ResponseWriter, _ string) { http.Error(w, "oops", http.StatusInternalServerError) }, nil, ""},
	} {
		for _, old := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/old=%v", c.name, old), func(t *testing.T) {
				var ran atomic.Int32
				ts := toolServer(t, old, func(w http.ResponseWriter, id, _ string) {
					switch n := ran.Add(1); {
					case n == 1:
						c.first(w, id)
					case n == 2 && c.second != nil:
						c.second(w, id)
					default:
						stream(w, fmt.Sprintf(small, id))
					}
				})
				m := NewManager(map[string]config.MCPServer{"s": {URL: ts.URL}}, nil)
				defer m.Close()
				res, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "a"})
				if n := ran.Load(); n != 1 {
					t.Errorf("the tool ran %d times, want 1", n)
				}
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("got %+v, %v; want an error with %q", res, err, c.want)
				}
				if c.second != nil {
					return
				}
				if res, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "b"}); err != nil || res.Text != "small" {
					t.Errorf("the next call: %+v, %v", res, err)
				}
			})
		}
	}

	// A connection closed with not one byte of an answer is the exception.
	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprintf("no answer at all is sent again/old=%v", old), func(t *testing.T) {
			var ran atomic.Int32
			ts := toolServer(t, old, func(w http.ResponseWriter, id, _ string) {
				if ran.Add(1) == 1 {
					raw("")(w, id)
					return
				}
				stream(w, fmt.Sprintf(small, id))
			})
			m := NewManager(map[string]config.MCPServer{"s": {URL: ts.URL}}, nil)
			defer m.Close()
			if res, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "a"}); err != nil || res.Text != "small" || ran.Load() != 2 {
				t.Errorf("ran %d times, want 2: %+v, %v", ran.Load(), res, err)
			}
		})
	}

	// On the older protocol another call's bad answer closes the session
	// under a call that is still being answered.
	t.Run("another call ends the session", func(t *testing.T) {
		var slow, bad atomic.Int32
		begun, done := make(chan struct{}, 2), make(chan struct{})
		ts := toolServer(t, true, func(w http.ResponseWriter, id, text string) {
			if text == "bad" {
				bad.Add(1)
				stream(w, "data: {\n\n")
				return
			}
			slow.Add(1)
			stream(w, ": working\n\n")
			begun <- struct{}{}
			<-done
		})
		m := NewManager(map[string]config.MCPServer{"s": {URL: ts.URL}}, nil)
		defer m.Close()
		defer close(done)
		if _, err := m.Tools(context.Background(), "s"); err != nil { // one session for both
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		go func() {
			_, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "slow"})
			ended <- err
		}()
		<-begun
		if _, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "bad"}); err == nil {
			t.Error("the bad answer was accepted")
		}
		select {
		case err := <-ended:
			if err == nil || !strings.Contains(err.Error(), "not sent again") {
				t.Errorf("the slow call: %v", err)
			}
		case <-begun:
			t.Error("the slow call was sent again")
		case <-time.After(10 * time.Second):
			t.Error("the slow call did not end")
		}
		if slow.Load() != 1 || bad.Load() != 1 {
			t.Errorf("the tools ran %d and %d times, want once each", slow.Load(), bad.Load())
		}
	})
}

// h2Conn is a test server's connection and how many requests came over it.
type h2Conn struct {
	net.Conn
	requests atomic.Uint32
}

type h2ConnKey struct{}

// TestCallOverTLSRunsOnce checks a call is not sent again over HTTP/2, where
// OnQ cannot see whether an answer had begun, nor over HTTP/1.1 when part of
// a TLS record came. Over HTTP/1.1 a close with nothing sent still is.
func TestCallOverTLSRunsOnce(t *testing.T) {
	for _, c := range []struct {
		name  string
		h2    bool
		plain bool // write under TLS, not through it
		sent  func(stream uint32) []byte
		runs  int32
	}{
		{"h2 cut between header frames", true, false, partialHeaders, 1},
		{"h2 cut in a frame", true, false, func(s uint32) []byte { return partialHeaders(s)[:9] }, 1},
		{"h2 cut in a frame header", true, false, func(s uint32) []byte { return partialHeaders(s)[:4] }, 1},
		{"h2 nothing sent", true, false, nil, 1},
		{"h1 cut in a TLS record", false, true, func(uint32) []byte { return []byte{23, 3, 3, 0, 99, 1, 2, 3} }, 1},
		{"h1 nothing sent", false, false, nil, 2},
	} {
		for _, old := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/old=%v", c.name, old), func(t *testing.T) {
				var ran atomic.Int32
				answer := toolHandler(t, old, func(w http.ResponseWriter, id, _ string) {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","content":[{"type":"text","text":"small"}]}}`, id)
				})
				ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if (r.ProtoMajor == 2) != c.h2 {
						t.Errorf("the request came over %s", r.Proto)
					}
					conn := r.Context().Value(h2ConnKey{}).(*h2Conn)
					n := conn.requests.Add(1)
					b, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(b))
					if !bytes.Contains(b, []byte(`"tools/call"`)) || ran.Add(1) != 1 {
						answer.ServeHTTP(w, r)
						return
					}
					under := conn.Conn.(*tls.Conn).NetConn()
					if c.sent != nil && c.plain {
						under.Write(c.sent(0))
					} else if c.sent != nil {
						conn.Write(c.sent(2*n - 1))
					}
					under.Close()
				}))
				ts.EnableHTTP2 = c.h2
				ts.Config.ErrorLog = log.New(io.Discard, "", 0)
				ts.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
					return context.WithValue(ctx, h2ConnKey{}, &h2Conn{Conn: conn})
				}
				ts.StartTLS()
				defer ts.Close()
				trustServer(t, ts)
				m := NewManager(map[string]config.MCPServer{"s": {URL: ts.URL}}, nil)
				defer m.Close()
				res, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "a"})
				if n := ran.Load(); n != c.runs {
					t.Errorf("the tool ran %d times, want %d", n, c.runs)
				}
				if c.runs == 1 && (err == nil || !strings.Contains(err.Error(), "not sent again")) {
					t.Errorf("got %+v, %v; want an error that says it is not sent again", res, err)
				}
				if c.runs == 2 && err != nil {
					t.Error(err)
				}
				if res, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "b"}); err != nil || res.Text != "small" {
					t.Errorf("the next call: %+v, %v", res, err)
				}
			})
		}
	}
}

// TestResetCallSaysItIsNotSentAgain checks a call whose connection was reset
// after it went out runs once, and that its error says so, however much of an
// answer came.
func TestResetCallSaysItIsNotSentAgain(t *testing.T) {
	const ok = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n"
	for _, c := range []struct {
		name string
		h2   bool
		sent string
	}{
		{"h1 nothing sent", false, ""},
		{"h1 in the status line", false, "H"},
		{"h1 in the headers", false, ok},
		{"h1 in the body", false, ok + "Content-Length: 99\r\n\r\n{"},
		{"h1 in a stream", false, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n: working\n\n"},
		{"h2 nothing sent", true, ""},
		{"h2 in the headers", true, "headers"},
	} {
		for _, old := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/old=%v", c.name, old), func(t *testing.T) {
				var ran atomic.Int32
				answer := toolHandler(t, old, func(w http.ResponseWriter, id, _ string) {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","content":[{"type":"text","text":"small"}]}}`, id)
				})
				ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn := r.Context().Value(h2ConnKey{}).(*h2Conn)
					n := conn.requests.Add(1)
					b, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(b))
					if !bytes.Contains(b, []byte(`"tools/call"`)) || ran.Add(1) != 1 {
						answer.ServeHTTP(w, r)
						return
					}
					sent := []byte(c.sent)
					if c.h2 && c.sent != "" {
						sent = partialHeaders(2*n - 1)
					}
					conn.Write(sent)
					if len(sent) > 0 {
						time.Sleep(50 * time.Millisecond) // for the client to read it before the reset
					}
					under := conn.Conn
					if s, ok := under.(*tls.Conn); ok {
						under = s.NetConn()
					}
					under.(*net.TCPConn).SetLinger(0)
					under.Close()
				}))
				ts.EnableHTTP2 = c.h2
				ts.Config.ErrorLog = log.New(io.Discard, "", 0)
				ts.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
					return context.WithValue(ctx, h2ConnKey{}, &h2Conn{Conn: conn})
				}
				if c.h2 {
					ts.StartTLS()
					trustServer(t, ts)
				} else {
					ts.Start()
				}
				defer ts.Close()
				m := NewManager(map[string]config.MCPServer{"s": {URL: ts.URL}}, nil)
				defer m.Close()
				_, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "a"})
				if n := ran.Load(); n != 1 {
					t.Errorf("the tool ran %d times, want 1", n)
				}
				if err == nil || !strings.Contains(err.Error(), "not sent again") {
					t.Errorf("got %v; want an error that says it is not sent again", err)
				}
				if res, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "b"}); err != nil || res.Text != "small" {
					t.Errorf("the next call: %+v, %v", res, err)
				}
			})
		}
	}
}

// TestCompleteAnswerIsNotCalledBroken checks an error the server answered in
// full, and a server that cannot be reached, are not reported as a call that
// may have been carried out.
func TestCompleteAnswerIsNotCalledBroken(t *testing.T) {
	for _, old := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			ts := toolServer(t, old, func(w http.ResponseWriter, id, _ string) {
				msg := `{"jsonrpc":"2.0","id":` + id + `,"error":{"code":-32000,"message":"no such file"}}`
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					msg = "data: " + msg + "\n\n"
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				io.WriteString(w, msg)
			})
			m := NewManager(map[string]config.MCPServer{"s": {URL: ts.URL}}, nil)
			_, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "a"})
			if err == nil || !strings.Contains(err.Error(), "no such file") || strings.Contains(err.Error(), "not sent again") {
				t.Errorf("old=%v stream=%v: %v", old, stream, err)
			}
			ts.CloseClientConnections()
			ts.Close()
			// Until the client sees that its connection was closed, a call may
			// go out on it, and that one does say it is not sent again.
			waitFor(t, func() bool {
				_, err = m.Call(context.Background(), "s", "echo", map[string]any{"text": "a"})
				return err == nil || !strings.Contains(err.Error(), "not sent again")
			})
			if err == nil {
				t.Errorf("old=%v stream=%v, server gone: the call worked", old, stream)
			}
			m.Close()
		}
	}
}

// partialHeaders is a HEADERS frame with ":status: 200" that says more will
// come.
func partialHeaders(stream uint32) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{0, 0, 1, 1, 0}, stream), 0x88)
}

// cutListener breaks the next TLS handshake once armed: it reads the client's
// hello, answers with part of a record and closes.
type cutListener struct {
	net.Listener
	armed atomic.Bool
	cuts  atomic.Int32
}

func (l *cutListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil || !l.armed.CompareAndSwap(true, false) {
			return c, err
		}
		head := make([]byte, 5) // a record's type, version and length
		if _, err := io.ReadFull(c, head); err == nil {
			io.CopyN(io.Discard, c, int64(binary.BigEndian.Uint16(head[3:])))
		}
		c.Write([]byte{22, 3, 3, 0, 99, 2, 0, 0}) // the start of a ServerHello
		c.Close()
		l.cuts.Add(1)
	}
}

// TestBrokenHandshakeConnectsAgain checks a call whose connection broke
// before the request went out is sent on a new one, once.
func TestBrokenHandshakeConnectsAgain(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		for _, old := range []bool{false, true} {
			t.Run(fmt.Sprintf("h2=%v/old=%v", h2, old), func(t *testing.T) {
				var ran atomic.Int32
				ts := httptest.NewUnstartedServer(toolHandler(t, old, func(w http.ResponseWriter, id, _ string) {
					ran.Add(1)
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","content":[{"type":"text","text":"small"}]}}`, id)
				}))
				l := &cutListener{Listener: ts.Listener}
				ts.Listener = l
				ts.EnableHTTP2 = h2
				ts.Config.ErrorLog = log.New(io.Discard, "", 0)
				ts.StartTLS()
				defer ts.Close()
				trustServer(t, ts)
				m := NewManager(map[string]config.MCPServer{"s": {URL: ts.URL}}, nil)
				defer m.Close()
				if _, err := m.Tools(context.Background(), "s"); err != nil { // the session is up
					t.Fatal(err)
				}
				l.armed.Store(true)
				// The last answer's connection may not be idle yet, and then
				// the call goes out on it: call until one needs a new one.
				calls := int32(0)
				waitFor(t, func() bool {
					config.MCPServer{}.HTTPTransport().(*http.Transport).CloseIdleConnections()
					res, err := m.Call(context.Background(), "s", "echo", map[string]any{"text": "a"})
					if err != nil || res.Text != "small" {
						t.Errorf("got %+v, %v", res, err)
					}
					calls++
					return l.cuts.Load() > 0
				})
				if l.cuts.Load() != 1 || ran.Load() != calls {
					t.Errorf("%d handshakes were cut and the tool ran %d times for %d calls, want 1 cut and once a call", l.cuts.Load(), ran.Load(), calls)
				}
			})
		}
	}
}

// TestPostStateFollowsTheWire checks what decides is the protocol a request
// went out on, also for HTTP/2 without TLS.
func TestPostStateFollowsTheWire(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		var conns sync.Map
		ts := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if (r.ProtoMajor == 2) != h2 {
				t.Errorf("the request came over %s", r.Proto)
			}
			io.Copy(io.Discard, r.Body)
			c, _ := conns.Load(r.RemoteAddr)
			c.(net.Conn).Close()
		}))
		ts.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
			conns.Store(c.RemoteAddr().String(), c)
			return ctx
		}
		p := new(http.Protocols)
		p.SetHTTP1(!h2)
		p.SetUnencryptedHTTP2(h2)
		ts.Config.Protocols = p
		ts.Start()
		base := &http.Transport{Protocols: p}
		post := func(url string) int32 {
			var state postState
			r, err := http.NewRequestWithContext(context.WithValue(t.Context(), postKey{}, &state), http.MethodPost, url, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			if resp, err := (headerTransport{base: base}).RoundTrip(r); err == nil {
				resp.Body.Close()
				t.Error("the closed connection gave an answer")
			}
			return state.Load()
		}
		want := postDropped
		if h2 {
			want = postAnswered
		}
		if got := post(ts.URL); got != want {
			t.Errorf("h2=%v: state %d, want %d", h2, got, want)
		}
		ts.Close()
		if got := post(ts.URL); got != postNone {
			t.Errorf("h2=%v: a request that never went out has state %d, want %d", h2, got, postNone)
		}
		base.CloseIdleConnections()
	}
}

// trustServer makes OnQ's HTTP client trust ts's certificate for the test.
func trustServer(t *testing.T, ts *httptest.Server) {
	t.Helper()
	tr := config.MCPServer{}.HTTPTransport().(*http.Transport)
	was := tr.TLSClientConfig
	c := &tls.Config{}
	if was != nil {
		c = was.Clone()
	}
	c.RootCAs = ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	tr.TLSClientConfig = c
	t.Cleanup(func() {
		tr.CloseIdleConnections()
		tr.TLSClientConfig = was
	})
}

// toolServer is the fake with call answering every tools/call; old makes it
// speak the older protocol, with sessions.
func toolServer(t *testing.T, old bool, call func(w http.ResponseWriter, id, text string)) *httptest.Server {
	ts := httptest.NewServer(toolHandler(t, old, call))
	t.Cleanup(ts.Close)
	return ts
}

func toolHandler(t *testing.T, old bool, call func(w http.ResponseWriter, id, text string)) http.Handler {
	server := (&mcpfake.Fake{}).Server()
	fake := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: !old})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.Error(w, "nothing to resume", http.StatusNotFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var msg struct {
			ID     json.RawMessage
			Method string
			Params struct{ Arguments struct{ Text string } }
		}
		json.Unmarshal(b, &msg)
		switch {
		case msg.Method == "tools/call":
			if v := r.Header.Get("Mcp-Protocol-Version"); (v < "2026-07-28") != old {
				t.Errorf("the call speaks protocol %q", v)
			}
			call(w, string(msg.ID), msg.Params.Arguments.Text)
		case msg.Method == "server/discover" && old:
			http.Error(w, "unknown method", http.StatusBadRequest)
		default:
			r.Body = io.NopCloser(bytes.NewReader(b))
			fake.ServeHTTP(w, r)
		}
	})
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

// waitFor calls ok until it is true.
func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("waited 10 seconds")
		}
	}
}
