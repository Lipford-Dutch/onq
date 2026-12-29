package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestServeOpenLoopbackIsLocalOnly checks that with no login, serve shows
// the web UI only to a request made on this machine: one that came through
// a proxy or a tunnel, or under another name (DNS rebinding), is refused.
// Webhooks and /healthz answer either way, and a login lifts the rule.
func TestServeOpenLoopbackIsLocalOnly(t *testing.T) {
	data := webData(t)
	base, _, stop := startServe(t, data, fixtureSecrets)
	_, port, _ := strings.Cut(strings.TrimPrefix(base, "http://"), ":")
	send := func(method, path, host string, hdr ...string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, strings.NewReader(`{"word":"x"}`))
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		for i := 0; i < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, body := sendReq(t, req)
		return resp.StatusCode, body
	}
	for _, host := range []string{"localhost", "LocalHost:" + port, "127.0.0.1", "127.0.0.1:" + port, "[::1]", "[::1]:" + port} {
		for _, path := range []string{"/", "/api/v1/tokens"} {
			if code, _ := send("GET", path, host); code != 200 {
				t.Errorf("Host %s %s: %d, want 200", host, path, code)
			}
		}
	}
	for _, host := range []string{"evil.example", "evil.example:" + port, "localhost.evil.example", "127.0.0.1.evil.example", "192.168.1.5:" + port} {
		if code, _ := send("GET", "/api/v1/tokens", host); code != http.StatusUnauthorized {
			t.Errorf("Host %s /api/v1/tokens: %d, want 401", host, code)
		}
		for _, p := range []string{"/", "/workflows/hi", "/static/x/onq.css", "/nope"} {
			if code, body := send("GET", p, host); code != 403 || !strings.Contains(body, "onq users add") || !strings.Contains(body, "web_password") || !strings.Contains(body, "trust_proxy: true") {
				t.Errorf("Host %s %s: %d, want 403 saying how to add a login", host, p, code)
			}
		}
	}
	for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port", "Forwarded"} {
		for _, v := range []string{"203.0.113.7", ""} {
			if code, _ := send("GET", "/api/v1/tokens", "127.0.0.1:"+port, h, v); code != http.StatusUnauthorized {
				t.Errorf("/api/v1/tokens with %s %q: %d, want 401", h, v, code)
			}
			if code, _ := send("GET", "/", "127.0.0.1:"+port, h, v); code != 403 {
				t.Errorf("%s %q: %d, want 403", h, v, code)
			}
		}
		if code, _ := send("POST", "/workflows/hi/run", "127.0.0.1:"+port, h, "x"); code != 403 {
			t.Errorf("POST with %s: %d, want 403", h, code)
		}
	}
	// Webhooks and the health check are for proxies.
	tok := fixtureSecrets["ONQ_SECRET_HOOK_TOKEN"]
	if code, _ := send("POST", "/hooks/hi", "hooks.example.com", "X-Forwarded-For", "203.0.113.7", "X-OnQ-Secret", tok); code != 202 {
		t.Errorf("webhook through a proxy: %d", code)
	}
	if code, _ := send("GET", "/healthz", "hooks.example.com", "X-Forwarded-For", "203.0.113.7"); code != 200 {
		t.Errorf("/healthz through a proxy: %d", code)
	}
	stop()

	// With a password the login decides instead.
	env := map[string]string{"ONQ_SECRET_WEB_PASSWORD": "correct-horse-battery"}
	for k, v := range fixtureSecrets {
		env[k] = v
	}
	base, _, _ = startServe(t, data, env)
	if code, _ := send("GET", "/api/v1/tokens", "localhost"); code != http.StatusUnauthorized {
		t.Errorf("local API request with login configured: %d, want 401", code)
	}
	if code, _ := send("GET", "/login", "onq.example.com", "X-Forwarded-Proto", "https"); code != 200 {
		t.Errorf("the login through a proxy: %d", code)
	}
}

func TestServeTimeouts(t *testing.T) {
	srv := newHTTPServer(http.NotFoundHandler())
	if srv.ReadHeaderTimeout != 10*time.Second || srv.ReadTimeout != 30*time.Second || srv.WriteTimeout != 30*time.Second || srv.IdleTimeout != 120*time.Second {
		t.Errorf("timeouts: header %s, read %s, write %s, idle %s", srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}
}

func sendReq(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	c := browser()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}
