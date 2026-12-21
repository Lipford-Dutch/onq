package lockout

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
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
	if w := l.Wait("1.2.3.4", now.Add(FirstWait)); w != 0 {
		t.Fatalf("after the wait: wait %v, want 0", w)
	}
}

func TestLimiterForgetsOldest(t *testing.T) {
	l := New()
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	for i := 0; i < MaxTracked+50; i++ {
		l.Fail(fmt.Sprint(i), t0.Add(time.Duration(i)*time.Millisecond))
	}
	if len(l.byKey) != MaxTracked {
		t.Errorf("%d addresses kept, want %d", len(l.byKey), MaxTracked)
	}
	if l.byKey["0"] != nil || l.byKey[fmt.Sprint(MaxTracked+49)] == nil {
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
	for _, c := range []struct{ remote, xff, want string }{
		{"[2001:db8:abcd:1::1]:5000", "", "2001:db8:abcd:1::/64"},
		{"127.0.0.1:1", "2001:db8:abcd:1::8", "2001:db8:abcd:1::/64"},
		{"127.0.0.1:1", "2001:db8:abcd:2::8", "2001:db8:abcd:2::/64"},
		{"[::1]:5000", "", "::1"},
		{"127.0.0.1:1", "::ffff:198.51.100.4", "198.51.100.4"},
	} {
		r, _ := http.NewRequest("POST", "http://example.com/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := ClientAddr(r, true); got != c.want {
			t.Errorf("ClientAddr(%s, %s) = %q, want %q", c.remote, c.xff, got, c.want)
		}
	}
}

func TestLimiterReserveConcurrent(t *testing.T) {
	l := New()
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	const burst = 40
	var allowed atomic.Int32
	start := make(chan struct{})
	release := make(chan struct{})
	var wg, tried sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		tried.Add(1)
		go func() {
			defer wg.Done()
			<-start
			wait, finish := l.ReserveFor("10.0.0.1", "ad", now)
			tried.Done()
			if wait == 0 {
				allowed.Add(1)
				<-release
				finish(false)
			}
		}()
	}
	close(start)
	// Every attempt has been reserved or refused while the allowed ones are in flight.
	tried.Wait()
	close(release)
	wg.Wait()

	if got := int(allowed.Load()); got != FreeTries+1 {
		t.Fatalf("allowed %d concurrent attempts, want %d", got, FreeTries+1)
	}
	if w := l.WaitFor("10.0.0.1", "ad", now); w != FirstWait {
		t.Fatalf("after burst: wait %v, want %v", w, FirstWait)
	}

	// After the wait expires, only one concurrent retry is allowed at a time.
	later := now.Add(FirstWait)
	allowed.Store(0)
	start2 := make(chan struct{})
	release2 := make(chan struct{})
	for i := 0; i < 10; i++ {
		wg.Add(1)
		tried.Add(1)
		go func() {
			defer wg.Done()
			<-start2
			wait, finish := l.ReserveFor("10.0.0.1", "ad", later)
			tried.Done()
			if wait == 0 {
				allowed.Add(1)
				<-release2
				finish(true)
			}
		}()
	}
	close(start2)
	tried.Wait()
	close(release2)
	wg.Wait()
	if got := int(allowed.Load()); got != 1 {
		t.Fatalf("after backoff: allowed %d concurrent retries, want 1", got)
	}
	if w := l.WaitFor("10.0.0.1", "ad", later); w != 0 {
		t.Fatalf("after successful retry: wait %v, want 0", w)
	}
}

// TestLimiterPerAccount is the interleaved case: five wrong passwords for
// one account, then another account's right one, over and over. The right
// password clears only its own account's count, so the sixth wrong guess
// for the first account waits, and so does the twenty-first wrong guess
// from the address for any account.
func TestLimiterPerAccount(t *testing.T) {
	l := New()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	try := func(account string, ok bool) bool {
		wait, finish := l.ReserveFor("10.0.0.9", account, now)
		if wait > 0 {
			return false
		}
		finish(ok)
		return true
	}
	for i := 0; i < FreeTries; i++ {
		if !try("ad", false) {
			t.Fatalf("wrong try %d for ad was refused", i+1)
		}
		if !try("vi", true) {
			t.Fatalf("vi's right password after try %d was refused", i+1)
		}
	}
	if !try("ad", false) {
		t.Fatal("the sixth wrong try for ad was refused before it was counted")
	}
	if w := l.WaitFor("10.0.0.9", "ad", now); w != FirstWait {
		t.Fatalf("after %d wrong tries for ad: wait %v, want %v", FreeTries+1, w, FirstWait)
	}
	if try("ad", true) {
		t.Fatal("ad's right password got in during ad's wait")
	}
	if !try("vi", true) {
		t.Fatal("vi was locked out by ad's wrong passwords")
	}

	// The address-wide cap: many names, each under its own limit.
	l2 := New()
	for i := 0; i < AddressTries; i++ {
		wait, finish := l2.ReserveFor("10.0.0.8", fmt.Sprint("name", i), now)
		if wait > 0 {
			t.Fatalf("wrong try %d refused before the address cap", i+1)
		}
		finish(false)
	}
	wait, finish := l2.ReserveFor("10.0.0.8", "other", now)
	if wait > 0 {
		t.Fatal("try past the cap refused before it was counted")
	}
	finish(true) // a right password does not clear the address count
	if w := l2.WaitFor("10.0.0.8", "yet-another", now); w != 0 {
		t.Fatalf("wait %v before the cap's wrong try", w)
	}
	wait, finish = l2.ReserveFor("10.0.0.8", "yet-another", now)
	if wait > 0 {
		t.Fatal("refused at the cap")
	}
	finish(false)
	if w := l2.WaitFor("10.0.0.8", "anyone", now); w != FirstWait {
		t.Fatalf("after %d wrong tries from one address: wait %v, want %v", AddressTries+1, w, FirstWait)
	}
}

// TestFailNotClearedByAnything checks that the token counter has no reset:
// only time clears it.
func TestFailNotClearedByAnything(t *testing.T) {
	l := New()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	for i := 0; i <= FreeTries; i++ {
		l.Fail("10.0.0.7", now)
	}
	if w := l.Wait("10.0.0.7", now); w != FirstWait {
		t.Fatalf("wait %v, want %v", w, FirstWait)
	}
	later := now.Add(forgetAfter + LongestWait + time.Second)
	l.Fail("10.0.0.6", later) // prunes
	if w := l.Wait("10.0.0.7", later); w != 0 {
		t.Fatalf("an hour later: wait %v, want 0", w)
	}
}
