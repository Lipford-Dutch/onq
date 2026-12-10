package triggers

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRateLimit(t *testing.T) {
	l := newRateLimit(3, 2)
	now := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if wait, _ := l.take("/a", now); wait != 0 {
			t.Fatalf("take %d waits %s", i, wait)
		}
	}
	if wait, first := l.take("/a", now); wait != 500*time.Millisecond || !first {
		t.Errorf("past the burst: wait %s, first %t", wait, first)
	}
	if _, first := l.take("/a", now); first {
		t.Error("the second refusal says it is the first")
	}
	if wait, _ := l.take("/b", now); wait != 0 {
		t.Error("one path's limit holds another back")
	}
	now = now.Add(500 * time.Millisecond)
	if wait, _ := l.take("/a", now); wait != 0 {
		t.Errorf("after the wait: %s", wait)
	}
	// Idle time refills it only up to the burst, and a clock set back is harmless.
	now = now.Add(time.Hour)
	for i := 0; i < 3; i++ {
		l.take("/a", now)
	}
	if wait, first := l.take("/a", now.Add(-time.Hour)); wait == 0 || !first {
		t.Errorf("after an hour: wait %s, first %t", wait, first)
	}
}

// A webhook posted to faster than its limit answers 429 with Retry-After
// and stores nothing; another path, and a later post, are taken. A post
// without the secret does not use up the limit.
func TestWebhookRateLimit(t *testing.T) {
	f := newFixture(t, map[string]string{
		"lead.yaml":  strings.Replace(secretHook, "name: Secret hook", "name: Secret hook\noverlap: allow", 1),
		"other.yaml": strings.Replace(secretHook, "/hooks/lead", "/hooks/other", 1),
	})
	f.svc.hookLimit = newRateLimit(3, 0.25)
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	const token = "hook-token-for-tests"
	for i := 0; i < 10; i++ {
		hookPost(f.svc, "/hooks/lead", "wrong", `{}`, nil)
	}
	for i := 0; i < 3; i++ {
		if w := hookPost(f.svc, "/hooks/lead", token, fmt.Sprintf(`{"name":"n%d"}`, i), nil); w.Code != 202 {
			t.Fatalf("post %d: %d %s", i, w.Code, w.Body)
		}
	}
	for i := 0; i < 5; i++ {
		w := hookPost(f.svc, "/hooks/lead", token, `{"name":"over"}`, nil)
		if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "4" {
			t.Fatalf("past the limit: %d %s, Retry-After %q", w.Code, w.Body, w.Header().Get("Retry-After"))
		}
	}
	if n := strings.Count(f.log.String(), "too many requests to /hooks/lead"); n != 1 {
		t.Errorf("logged %d times, want once", n)
	}
	if w := hookPost(f.svc, "/hooks/other", token, `{"name":"x"}`, nil); w.Code != 202 {
		t.Errorf("another webhook: %d", w.Code)
	}
	f.waitRuns("lead", 3)
	f.clock.Advance(4 * time.Second)
	if w := hookPost(f.svc, "/hooks/lead", token, `{"name":"later"}`, nil); w.Code != 202 {
		t.Errorf("after Retry-After: %d", w.Code)
	}
	f.waitRuns("lead", 4)
}

// The limit out of the box lets a burst through.
func TestWebhookRateLimitDefault(t *testing.T) {
	f := newFixture(t, nil)
	now := f.clock.Now()
	for i := 0; i < 300; i++ {
		if wait, _ := f.svc.hookLimit.take("/hooks/x", now); wait != 0 {
			t.Fatalf("request %d of a burst waits %s", i+1, wait)
		}
	}
	if wait, _ := f.svc.hookLimit.take("/hooks/x", now); wait != 100*time.Millisecond {
		t.Errorf("request 301 waits %s", wait)
	}
}
