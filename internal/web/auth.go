package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Login settings.
const (
	sessionCookie = "onq_session"
	sessionLife   = 30 * 24 * time.Hour
	freeTries     = 5               // wrong passwords from one address before any wait
	firstWait     = time.Second     // the wait after the sixth wrong password; it doubles
	longestWait   = 5 * time.Minute // the cap, so the right password always gets in again
)

// sessions are the logged-in browsers, in memory: a restart logs everyone out.
type sessions struct {
	mu      sync.Mutex
	expires map[string]time.Time // by token
}

func (s *sessions) create(now time.Time) string {
	b := make([]byte, 32)
	rand.Read(b)
	t := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, exp := range s.expires {
		if !now.Before(exp) {
			delete(s.expires, k)
		}
	}
	s.expires[t] = now.Add(sessionLife)
	return t
}

func (s *sessions) valid(token string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.expires[token]
	return ok && now.Before(exp)
}

func (s *sessions) end(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.expires, token)
}

// lockout counts wrong passwords by address. After freeTries, each try
// must wait firstWait, doubling per wrong password, at most longestWait.
type lockout struct {
	mu   sync.Mutex
	byIP map[string]*tries
}

type tries struct {
	wrong int
	last  time.Time // the last wrong password
	until time.Time // no try before this
}

// wait is how long addr must still wait before trying again.
func (l *lockout) wait(addr string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t := l.byIP[addr]; t != nil && now.Before(t.until) {
		return t.until.Sub(now)
	}
	return 0
}

func (l *lockout) fail(addr string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, t := range l.byIP {
		if now.Sub(t.last) > time.Hour && !now.Before(t.until) {
			delete(l.byIP, k)
		}
	}
	t := l.byIP[addr]
	if t == nil {
		if len(l.byIP) >= maxTracked {
			l.forgetOldest()
		}
		t = &tries{}
		l.byIP[addr] = t
	}
	t.wrong++
	t.last = now
	if t.wrong > freeTries {
		d := firstWait
		for i := freeTries + 1; i < t.wrong && d < longestWait; i++ {
			d *= 2
		}
		t.until = now.Add(min(d, longestWait))
	}
}

// maxTracked caps how many addresses the lockout remembers, so a flood of
// wrong passwords from made-up addresses cannot grow it without end.
const maxTracked = 10000

// forgetOldest drops the address whose last wrong password is oldest.
// Callers hold l.mu.
func (l *lockout) forgetOldest() {
	var oldest string
	var at time.Time
	for k, t := range l.byIP {
		if oldest == "" || t.last.Before(at) {
			oldest, at = k, t.last
		}
	}
	delete(l.byIP, oldest)
}

func (l *lockout) reset(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.byIP, addr)
}

// secure reports whether the browser reached OnQ over TLS: directly, or
// through a proxy that says so when trust_proxy is set.
func (s *server) secure(r *http.Request) bool {
	return r.TLS != nil || (s.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
}

// clientAddr is the address wrong passwords are counted by. Behind a
// trusted proxy it is the last X-Forwarded-For entry, the one the proxy
// wrote: everything before it came from the client and can be made up.
func (s *server) clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if s.TrustProxy {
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

// loggedIn reports whether the request carries a live session.
func (s *server) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	return err == nil && s.sessions.valid(c.Value, s.Now())
}

// requireLogin sends every request without a session to the login page,
// except the login page itself and the static files. With no password it
// does nothing.
func (s *server) requireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Password == "" || r.URL.Path == "/login" || strings.HasPrefix(r.URL.Path, "/static/") || s.loggedIn(r) {
			next.ServeHTTP(w, r)
			return
		}
		to := "/login"
		if r.Method == http.MethodGet && r.URL.Path != "/" {
			to += "?next=" + url.QueryEscape(r.URL.RequestURI())
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	})
}

type loginPage struct {
	base
	Next    string
	Problem string
}

// loginForm is GET /login.
func (s *server) loginForm(w http.ResponseWriter, r *http.Request) {
	if s.Password == "" || s.loggedIn(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.login(w, r, http.StatusOK, "")
}

func (s *server) login(w http.ResponseWriter, r *http.Request, code int, problem string) {
	b := s.base(w, r, "")
	b.Bare, b.LoggedIn = true, false
	s.page(w, code, "login", loginPage{base: b, Next: localPath(r.FormValue("next")), Problem: problem})
}

// logIn is POST /login: the right password starts a session.
func (s *server) logIn(w http.ResponseWriter, r *http.Request) {
	if s.Password == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	addr, now := s.clientAddr(r), s.Now()
	if wait := s.lockout.wait(addr, now); wait > 0 {
		secs := int(wait.Round(time.Second) / time.Second)
		w.Header().Set("Retry-After", fmt.Sprint(max(secs, 1)))
		s.login(w, r, http.StatusTooManyRequests, fmt.Sprintf("Too many wrong passwords from this address. Try again in %ds.", max(secs, 1)))
		return
	}
	got := sha256.Sum256([]byte(r.PostFormValue("password")))
	want := sha256.Sum256([]byte(s.Password))
	if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		s.lockout.fail(addr, now)
		s.login(w, r, http.StatusUnauthorized, "That is not the password. It is the secret web_password.")
		return
	}
	s.lockout.reset(addr)
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: s.sessions.create(now), Path: "/", MaxAge: int(sessionLife / time.Second),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secure(r),
	})
	http.Redirect(w, r, localPath(r.PostFormValue("next")), http.StatusSeeOther)
}

// logOut is POST /logout.
func (s *server) logOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.end(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secure(r)})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// localPath keeps a redirect target on this site: a path, never //host.
func localPath(p string) string {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, `/\`) {
		return "/"
	}
	return p
}
