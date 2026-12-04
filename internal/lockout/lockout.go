// Package lockout slows repeated wrong credentials by client address.
// Both the web UI's password login and the HTTP MCP endpoint use it.
package lockout

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Policy constants shared by every caller.
const (
	FreeTries   = 5               // wrong tries from one address before any wait
	FirstWait   = time.Second     // the wait after the sixth wrong try; it doubles
	LongestWait = 5 * time.Minute // the cap, so the right credential always gets in again
	MaxTracked  = 10000           // cap on remembered addresses, bounding memory
)

// Limiter counts failed tries by address. After FreeTries, each try must
// wait FirstWait, doubling per failure, up to LongestWait. It is safe for
// concurrent use.
type Limiter struct {
	mu   sync.Mutex
	byIP map[string]*tries
}

type tries struct {
	wrong int
	last  time.Time // the last failure
	until time.Time // no try before this
}

// New returns an empty Limiter.
func New() *Limiter {
	return &Limiter{byIP: map[string]*tries{}}
}

// Wait is how long addr must still wait before trying again.
func (l *Limiter) Wait(addr string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t := l.byIP[addr]; t != nil && now.Before(t.until) {
		return t.until.Sub(now)
	}
	return 0
}

// Fail records one wrong credential from addr at now.
func (l *Limiter) Fail(addr string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, t := range l.byIP {
		if now.Sub(t.last) > time.Hour && !now.Before(t.until) {
			delete(l.byIP, k)
		}
	}
	t := l.byIP[addr]
	if t == nil {
		if len(l.byIP) >= MaxTracked {
			l.forgetOldest()
		}
		t = &tries{}
		l.byIP[addr] = t
	}
	t.wrong++
	t.last = now
	if t.wrong > FreeTries {
		d := FirstWait
		for i := FreeTries + 1; i < t.wrong && d < LongestWait; i++ {
			d *= 2
		}
		t.until = now.Add(min(d, LongestWait))
	}
}

// Reset clears addr's failure count after a successful authentication.
func (l *Limiter) Reset(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.byIP, addr)
}

// forgetOldest drops the address whose last failure is oldest. Callers hold l.mu.
func (l *Limiter) forgetOldest() {
	var oldest string
	var at time.Time
	for k, t := range l.byIP {
		if oldest == "" || t.last.Before(at) {
			oldest, at = k, t.last
		}
	}
	delete(l.byIP, oldest)
}

// ClientAddr returns the client address to count failures by. Behind a
// trusted proxy it is the last X-Forwarded-For entry, the one the proxy
// wrote: everything before it came from the client and can be made up.
func ClientAddr(r *http.Request, trustProxy bool) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if trustProxy {
		vals := r.Header.Values("X-Forwarded-For")
		if len(vals) > 0 {
			list := strings.Split(vals[len(vals)-1], ",")
			if ip := net.ParseIP(strings.TrimSpace(list[len(list)-1])); ip != nil {
				return ip.String()
			}
		}
	}
	return host
}
