package lockout

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestLimiterBackoffAndReset(t *testing.T) {
	l := New()
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	for i := 0; i < FreeTries; i++ {
		l.Fail("1.2.3.4", now)
		if w := l.Wait("1.2.3.4", now); w != 0 {
			t.Fatalf("after %d failures: wait %v, want 0", i+1, w)
		}
	}
	l.Fail("1.2.3.4", now)
	if w := l.Wait("1.2.3.4", now); w != FirstWait {
		t.Fatalf("after %d failures: wait %v, want %v", FreeTries+1, w, FirstWait)
	}
	l.Reset("1.2.3.4")
	if w := l.Wait("1.2.3.4", now); w != 0 {
		t.Fatalf("after reset: wait %v, want 0", w)
	}
}

func TestLimiterForgetsOldest(t *testing.T) {
	l := New()
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	for i := 0; i < MaxTracked+50; i++ {
		l.Fail(fmt.Sprint(i), t0.Add(time.Duration(i)*time.Millisecond))
	}
	if len(l.byIP) != MaxTracked {
		t.Errorf("%d addresses kept, want %d", len(l.byIP), MaxTracked)
	}
	if l.byIP["0"] != nil || l.byIP[fmt.Sprint(MaxTracked+49)] == nil {
		t.Error("the oldest address was kept, or the newest dropped")
	}
}

func TestClientAddr(t *testing.T) {
	req, _ := http.NewRequest("POST", "http://example.com/", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Add("X-Forwarded-For", "198.51.100.1, 203.0.113.7")
	if got := ClientAddr(req, false); got != "127.0.0.1" {
		t.Errorf("trustProxy=false: got %q, want 127.0.0.1", got)
	}
	if got := ClientAddr(req, true); got != "203.0.113.7" {
		t.Errorf("trustProxy=true: got %q, want 203.0.113.7", got)
	}
}
