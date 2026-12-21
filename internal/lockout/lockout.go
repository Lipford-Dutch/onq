// Package lockout slows repeated wrong credentials by client address.
// The web UI's password login counts them per account as well; the API and
// the HTTP MCP endpoint, where a wrong token names no account, by address.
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
	FreeTries    = 5               // wrong tries for one account (or wrong tokens) from one address; the next try waits
	AddressTries = 20              // wrong passwords for any accounts from one address; the next try waits
	FirstWait    = time.Second     // the wait before the first try past the free ones; it doubles
	LongestWait  = 5 * time.Minute // the cap, so the right credential always gets in again
	MaxTracked   = 10000           // cap on remembered counters, bounding memory
	forgetAfter  = time.Hour       // a counter with no wrong try for this long is dropped
)

// Limiter counts failed tries by key: an address, or an address and an
// account. Once a key has used its free tries, the next try must wait
// FirstWait, doubling per failure, up to LongestWait. It is safe for
// concurrent use.
type Limiter struct {
	mu    sync.Mutex
	byKey map[string]*tries
}

type tries struct {
	free    int // wrong tries before any wait
	wrong   int
	pending int
	last    time.Time // the last failure, or when the counter was made
	until   time.Time // no try before this
}

// New returns an empty Limiter.
func New() *Limiter {
	return &Limiter{byKey: map[string]*tries{}}
}

// accountKey and addressKey never equal a bare address, the key of Fail and Wait.
func accountKey(addr, account string) string { return addr + "\x00" + strings.ToLower(account) }
func addressKey(addr string) string          { return addr + "\x01" }

// blocked is how long t must still wait at now, counting tries in flight.
func (t *tries) blocked(now time.Time) time.Duration {
	if now.Before(t.until) {
		return t.until.Sub(now)
	}
	if t.pending > 0 && t.wrong+t.pending >= t.free {
		return backoff(t.wrong+t.pending, t.free)
	}
	return 0
}

// Limit is which count a refused try hit.
type Limit int

const (
	ForAccount  Limit = iota // wrong passwords for this account from this address
	FromAddress              // wrong passwords for any accounts from this address
)

// ReserveFor checks whether addr may try a password for account at now,
// and holds an in-flight slot so concurrent attempts cannot race past the
// free tries. Wrong passwords count against the account from addr
// (FreeTries) and against addr for all accounts (AddressTries). When wait
// is more than 0, limit says which count refused the try. When wait is 0,
// the caller must call finish(true) on a match or finish(false) on a wrong
// password. A match clears only that account's count from addr: never
// another account's, and never the address-wide one.
func (l *Limiter) ReserveFor(addr, account string, now time.Time) (wait time.Duration, limit Limit, finish func(ok bool)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	keys := [2]string{accountKey(addr, account), addressKey(addr)}
	free := [2]int{FreeTries, AddressTries}
	for i, k := range keys {
		if t := l.byKey[k]; t != nil {
			if w := t.blocked(now); w > wait {
				wait, limit = w, Limit(i)
			}
		}
	}
	if wait > 0 {
		return wait, limit, nil
	}
	l.prune(now)
	var ts [2]*tries
	for i, k := range keys {
		ts[i] = l.get(k, free[i], now)
		ts[i].pending++
	}
	var done bool
	return 0, ForAccount, func(ok bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if done {
			return
		}
		done = true
		for i, t := range ts {
			t.pending--
			switch {
			case !ok:
				l.failed(keys[i], t, now)
			case i == 0:
				t.wrong, t.until = 0, time.Time{}
			}
			if t.wrong == 0 && t.pending == 0 && l.byKey[keys[i]] == t {
				delete(l.byKey, keys[i])
			}
		}
	}
}

// WaitFor is how long a password for account from addr must still wait.
func (l *Limiter) WaitFor(addr, account string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	var wait time.Duration
	for _, k := range [2]string{accountKey(addr, account), addressKey(addr)} {
		if t := l.byKey[k]; t != nil && now.Before(t.until) {
			wait = max(wait, t.until.Sub(now))
		}
	}
	return wait
}

// Wait is how long addr must still wait before trying a token again.
func (l *Limiter) Wait(addr string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t := l.byKey[addr]; t != nil && now.Before(t.until) {
		return t.until.Sub(now)
	}
	return 0
}

// Fail records one wrong token from addr at now. Nothing clears the count
// but time: a right token from the same address does not, so it cannot wipe
// the wrong ones another client sent.
func (l *Limiter) Fail(addr string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	l.failed(addr, l.get(addr, FreeTries, now), now)
}

// get returns key's counter, making it if there is none. Callers hold l.mu.
func (l *Limiter) get(key string, free int, now time.Time) *tries {
	t := l.byKey[key]
	if t == nil {
		if len(l.byKey) >= MaxTracked {
			l.forgetOldest()
		}
		t = &tries{free: free, last: now}
		l.byKey[key] = t
	}
	return t
}

// failed counts one wrong try on t, putting it back under key if it was
// dropped meanwhile. Callers hold l.mu.
func (l *Limiter) failed(key string, t *tries, now time.Time) {
	t.wrong++
	t.last = now
	if d := backoff(t.wrong, t.free); d > 0 {
		t.until = now.Add(d)
	}
	if l.byKey[key] == nil {
		if len(l.byKey) >= MaxTracked {
			l.forgetOldest()
		}
		l.byKey[key] = t
	}
}

// backoff is the wait after wrong tries, of which free cost nothing: none
// before the free ones are used, then FirstWait, doubling per wrong try.
func backoff(wrong, free int) time.Duration {
	if wrong < free {
		return 0
	}
	d := FirstWait
	for i := free; i < wrong && d < LongestWait; i++ {
		d *= 2
	}
	return min(d, LongestWait)
}

func (l *Limiter) prune(now time.Time) {
	for k, t := range l.byKey {
		if t.pending == 0 && now.Sub(t.last) > forgetAfter && !now.Before(t.until) {
			delete(l.byKey, k)
		}
	}
}

// forgetOldest drops the counter whose last failure is oldest. Callers hold l.mu.
func (l *Limiter) forgetOldest() {
	var oldest string
	var at time.Time
	for k, t := range l.byKey {
		if t.pending == 0 && (oldest == "" || t.last.Before(at)) {
			oldest, at = k, t.last
		}
	}
	if oldest == "" {
		for k, t := range l.byKey {
			if oldest == "" || t.last.Before(at) {
				oldest, at = k, t.last
			}
		}
	}
	delete(l.byKey, oldest)
}

// ClientAddr returns the client address to count failures by. Behind a
// trusted proxy it is the last X-Forwarded-For entry, the one the proxy
// wrote: everything before it came from the client and can be made up. An
// IPv6 address other than loopback counts by its /64, since one client
// usually holds a whole /64 and could walk through it.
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
				return addrKey(ip)
			}
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		return addrKey(ip)
	}
	return host
}

// addrKey is ip as a counting key: an IPv6 address other than loopback
// by its /64, anything else whole.
func addrKey(ip net.IP) string {
	if ip.To4() != nil || ip.IsLoopback() {
		return ip.String()
	}
	return (&net.IPNet{IP: ip.Mask(net.CIDRMask(64, 128)), Mask: net.CIDRMask(64, 128)}).String()
}
