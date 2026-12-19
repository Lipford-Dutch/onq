package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

func TestHealthzURL(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:8377": "http://127.0.0.1:8377/healthz",
		"0.0.0.0:8377":   "http://127.0.0.1:8377/healthz",
		":9000":          "http://127.0.0.1:9000/healthz",
		"[::]:8377":      "http://127.0.0.1:8377/healthz",
		"[::1]:8377":     "http://[::1]:8377/healthz",
		"onq.lan:80":     "http://onq.lan:80/healthz",
	}
	for listen, want := range cases {
		if got, err := healthzURL(listen); err != nil || got != want {
			t.Errorf("healthzURL(%q) = %q, %v; want %q", listen, got, err, want)
		}
	}
	if _, err := healthzURL("8377"); err == nil {
		t.Error("a listen address without a port was accepted")
	}
}

func TestHealthcheck(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	base, _, stop := startServe(t, data, nil)
	listen := strings.TrimPrefix(base, "http://")

	code, stdout, stderr := runEnv(t, nil, "--data", data, "healthcheck", "--listen", listen)
	if code != exit.OK || !strings.Contains(stdout, "healthy: onq test at "+base+"/healthz") {
		t.Errorf("healthy serve: exit %d %q %q", code, stdout, stderr)
	}
	// listen in config.yaml is the default address.
	os.WriteFile(filepath.Join(data, "config.yaml"), []byte("listen: "+listen+"\n"), 0o644)
	if code, stdout, stderr := runEnv(t, nil, "--data", data, "healthcheck"); code != exit.OK {
		t.Errorf("from config.yaml: exit %d %q %q", code, stdout, stderr)
	}
	stop()
	if code, _, stderr := runEnv(t, nil, "--data", data, "healthcheck"); code != exit.Error || !strings.Contains(stderr, "onq: unhealthy:") {
		t.Errorf("stopped serve: exit %d %q", code, stderr)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/down/healthz" {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"ok": false}`))
	}))
	defer bad.Close()
	if code, _, stderr := runEnv(t, nil, "healthcheck", "--url", bad.URL+"/down/"); code != exit.Error || !strings.Contains(stderr, "503") {
		t.Errorf("503: exit %d %q", code, stderr)
	}
	if code, _, stderr := runEnv(t, nil, "healthcheck", "--url", bad.URL); code != exit.Error || !strings.Contains(stderr, `did not answer {"ok": true}`) {
		t.Errorf("ok false: exit %d %q", code, stderr)
	}
	if code, _, _ := runEnv(t, nil, "healthcheck", "--url", bad.URL, "--listen", ":1"); code != exit.Usage {
		t.Errorf("both flags: exit %d", code)
	}
}

// Without the onq_test_clock build tag, ONQ_TEST_CLOCK is ignored.
func TestTestClockNeedsBuildTag(t *testing.T) {
	c := &Context{Env: Env{Getenv: func(k string) string {
		if k == TestClockEnv {
			return "2026-11-30T09:00:00Z"
		}
		return ""
	}}}
	if c.clock() == nil {
		t.Fatal("the tests should allow the test clock")
	}
	testClockAllowed = false
	defer func() { testClockAllowed = true }()
	if c.clock() != nil {
		t.Error("ONQ_TEST_CLOCK was honored without the build tag")
	}
}
