package cli

import (
	"bufio"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestServeStopEndsStreams checks that stopping serve ends an open event
// stream at once, with a last comment, and stops the runs alongside the
// HTTP shutdown: the whole stop takes about shutdown_grace, not that plus
// the HTTP server's own wait.
func TestServeStopEndsStreams(t *testing.T) {
	data := t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), []byte("shutdown_grace: 2s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	slow := "name: Slow\non:\n  webhook:\n    path: /hooks/slow\nsteps:\n  - name: nap\n    command:\n      shell: sleep 30\n"
	if err := os.WriteFile(filepath.Join(data, "workflows", "slow.yaml"), []byte(slow), 0o644); err != nil {
		t.Fatal(err)
	}
	base, logs, stop := startServe(t, data, nil)

	req, _ := http.NewRequest("GET", base+"/api/v1/events", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("stream: %d", resp.StatusCode)
	}
	lines := make(chan string, 100)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	hook, err := http.Post(base+"/hooks/slow", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	hook.Body.Close()
	for started := false; !started; {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("the stream ended before the run started")
			}
			started = strings.Contains(l, "run.started")
		case <-time.After(10 * time.Second):
			t.Fatalf("no run.started on the stream: %s", logs)
		}
	}

	start := time.Now()
	stopped := make(chan time.Duration, 1)
	go func() { stop(); stopped <- time.Since(start) }()
	var got strings.Builder
	timeout := time.After(10 * time.Second)
read:
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				break read
			}
			got.WriteString(l + "\n")
		case <-timeout:
			t.Fatalf("the stream stayed open after stop: %q", got.String())
		}
	}
	if d := time.Since(start); d > time.Second || !strings.Contains(got.String(), ": server stopping") {
		t.Errorf("stream ended after %v with %q", d, got.String())
	}
	if d := <-stopped; d > 4*time.Second {
		t.Errorf("stop took %v with shutdown_grace 2s: %s", d, logs)
	}
}

// TestServeWarnsAdminTokenWorkflows checks the startup warning for an admin
// token that tokens.yaml gives a workflow list.
func TestServeWarnsAdminTokenWorkflows(t *testing.T) {
	data := t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := "tokens:\n  - id: 087e080c\n    name: adma\n    hash: sha256:" + strings.Repeat("ab", 32) +
		"\n    scopes: [admin]\n    workflows: [a]\n    created_at: 2026-12-15T10:00:00Z\n"
	if err := os.WriteFile(filepath.Join(data, "tokens.yaml"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	_, logs, stop := startServe(t, data, nil)
	stop()
	if n := strings.Count(logs.String(), "event=token-workflows-ignored token=adma"); n != 1 {
		t.Errorf("%d warnings for adma, want 1: %s", n, logs)
	}
}
