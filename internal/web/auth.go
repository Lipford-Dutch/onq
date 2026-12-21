package web

import (
	"context"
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

	"github.com/Lipford-Dutch/onq/internal/lockout"
	"github.com/Lipford-Dutch/onq/internal/users"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

// Login settings.
const (
	sessionCookie = "onq_session"
	sessionLife   = 30 * 24 * time.Hour
	freeTries     = lockout.FreeTries
	longestWait   = lockout.LongestWait

	// Checking an account's password costs real CPU time on purpose, so
	// only a few run at once: a flood of logins from many addresses, which
	// no per-address lockout stops, cannot take the machine from the runs.
	maxChecks = 4
	checkWait = 5 * time.Second
)

// sessions are the logged-in browsers, in memory: a restart logs everyone out.
type sessions struct {
	mu      sync.Mutex
	byToken map[string]*session
}

// session is one logged-in browser. account is "" for the shared
// password; stamp is the account's stamp when it logged in, so a change
// of its role or password ends the session.
type session struct {
	expires        time.Time
	account, stamp string
}

func (s *sessions) create(now time.Time, account, stamp string) string {
	b := make([]byte, 32)
	rand.Read(b)
	t := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, se := range s.byToken {
		if !now.Before(se.expires) {
			delete(s.byToken, k)
		}
	}
	s.byToken[t] = &session{expires: now.Add(sessionLife), account: account, stamp: stamp}
	return t
}

// get returns a live session.
func (s *sessions) get(token string, now time.Time) (session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	se, ok := s.byToken[token]
	if !ok || !now.Before(se.expires) {
		return session{}, false
	}
	return *se, true
}

// restamp keeps a session alive across its own account's change.
func (s *sessions) restamp(token, stamp string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if se, ok := s.byToken[token]; ok {
		se.stamp = stamp
	}
}

func (s *sessions) end(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.byToken, token)
}

// stamp changes whenever an account's role or password does.
func stamp(a users.Account) string {
	h := sha256.Sum256([]byte(a.Name + "\x00" + string(a.Role) + "\x00" + a.Password))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// secure reports whether the browser reached OnQ over TLS: directly, or
// through a proxy that says so when trust_proxy is set.
func (s *server) secure(r *http.Request) bool {
	return r.TLS != nil || (s.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
}

// clientAddr is the address wrong passwords are counted by.
func (s *server) clientAddr(r *http.Request) string {
	return lockout.ClientAddr(r, s.TrustProxy)
}

// identity is who a request comes from.
type identity struct {
	in      bool       // logged in, or the UI is open
	account string     // the account's name; "" for the shared password or the open UI
	display string     // what the header shows; "" without an account
	role    users.Role // admin for the shared password and the open UI
	token   string     // the session's token, if any
}

func (id identity) level() level {
	if !id.in {
		return public
	}
	return levelOf(id.role)
}

// accounts returns the accounts now; none when there is no Users.
func (s *server) accounts() *users.Set {
	if s.Users == nil {
		return &users.Set{}
	}
	return s.Users.Current()
}

// sharedRetired reports whether accounts have ever existed, retiring web_password.
func (s *server) sharedRetired() bool {
	return s.Users != nil && s.Users.Retired()
}

// loginNeeded reports whether pages need a login: there is an account, accounts
// were enabled, there is a shared password, or serve refuses the open UI.
func (s *server) loginNeeded() bool {
	return s.NeedLogin || s.Password != "" || s.accounts().Len() > 0 || s.sharedRetired()
}

// localOnly guards the open UI, where every visitor is an admin. It lets
// in only requests this machine made itself: a Host that names another
// machine is a proxy's or a DNS rebinding page's, and a forwarding header
// is a proxy's or a tunnel's, which reach loopback for anyone.
func (s *server) localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.loginNeeded() && (!localHost(r.Host) || forwarded(r.Header)) {
			http.Error(w, "onq: this web UI has no login, so it answers only http://localhost, http://127.0.0.1 and http://[::1] on its own machine, and never through a proxy or a tunnel.\n"+
				"Create an account with: onq users add <name>, or set a shared password with: onq secrets set web_password, then restart onq serve. "+
				"Behind a proxy or a tunnel, also set trust_proxy: true in config.yaml.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// localHost reports whether a Host header, less its port, names this machine.
func localHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
		if strings.HasPrefix(hostport, "[") {
			host = "[" + h + "]"
		}
	}
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "[::1]":
		return true
	}
	return false
}

// forwarded reports whether a proxy or a tunnel passed the request on.
func forwarded(h http.Header) bool {
	for k := range h {
		if k == "Forwarded" || strings.HasPrefix(k, "X-Forwarded-") {
			return true
		}
	}
	return false
}

type whoKey struct{}

// who works out the request's identity. With accounts, only a session of
// an account that still exists with the same role and password counts;
// with none, the v0.1 rules: the shared password, or the open UI.
func (s *server) who(r *http.Request) identity {
	if id, ok := r.Context().Value(whoKey{}).(identity); ok {
		return id
	}
	var se session
	var token string
	if c, err := r.Cookie(sessionCookie); err == nil {
		if got, ok := s.sessions.get(c.Value, s.Now()); ok {
			se, token = got, c.Value
		}
	}
	set := s.accounts()
	switch {
	case set.Len() > 0:
		if token == "" {
			return identity{}
		}
		if se.account == "" {
			// A shared-password session: retired by the first account, for
			// good, so emptying users.yaml later does not bring it back.
			s.sessions.end(token)
			return identity{}
		}
		a, ok := set.Get(se.account)
		if !ok || subtle.ConstantTimeCompare([]byte(stamp(a)), []byte(se.stamp)) != 1 {
			s.sessions.end(token)
			return identity{}
		}
		return identity{in: true, account: a.Name, display: a.Shown(), role: a.Role, token: token}
	case s.sharedRetired():
		if token != "" {
			s.sessions.end(token)
		}
		return identity{}
	case s.Password != "":
		if token == "" || se.account != "" {
			return identity{}
		}
		return identity{in: true, role: users.Admin, token: token}
	case s.NeedLogin:
		return identity{}
	}
	return identity{in: true, role: users.Admin}
}

// allow lets a request through to h when its identity has at least the
// role least: without a login it goes to the login page, and with a
// lesser role it is refused with 403.
func (s *server) allow(least level, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if least == public {
			h(w, r)
			return
		}
		id := s.who(r)
		if !id.in {
			if r.Method == http.MethodPost && isEditorPost(r) && strings.TrimSpace(r.PostFormValue("text")) != "" {
				saved := s.clean(strings.ToValidUTF8(normalizeNewlines(r.PostFormValue("text")), ""))
				s.loginWithSaved(w, r, http.StatusUnauthorized, "Your session expired before your changes could be saved. Log in again — your unsaved workflow text is preserved below.", saved, safeReturnPath(r.URL.Path))
				return
			}
			to := "/login"
			if r.Method == http.MethodGet && r.URL.Path != "/" {
				to += "?next=" + url.QueryEscape(r.URL.RequestURI())
			}
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		r = r.WithContext(context.WithValue(wfiles.WithActor(r.Context(), id.account), whoKey{}, id))
		if id.level() < least {
			s.fail(w, r, http.StatusForbidden, "Not allowed",
				fmt.Sprintf("Your role, %s, may not do this. An admin can change roles on the Users page.", id.role), nil)
			return
		}
		h(w, r)
	})
}

// startCheck waits for one of the password check slots and returns the
// function that frees it, which may be called twice, or nil when none came free in time or the browser
// went away.
func (s *server) startCheck(ctx context.Context) (done func()) {
	ctx, cancel := context.WithTimeout(ctx, s.wait)
	defer cancel()
	select {
	case s.checks <- struct{}{}:
		return sync.OnceFunc(func() { <-s.checks })
	case <-ctx.Done():
		return nil
	}
}

// tooBusy is what a login that got no slot says; it is not a wrong password.
const tooBusy = "Too many passwords are being checked right now. Try again in a few seconds."

type loginPage struct {
	base
	Next          string
	Problem       string
	Accounts      bool   // ask for a name
	Name          string // the name typed, kept after a wrong password
	NoWayIn       bool   // no account and no usable password: nobody can log in
	SharedRetired bool   // accounts existed before, so web_password is retired
	SavedText     string // preserved editor YAML when a POST hit an expired session
}

// loginForm is GET /login.
func (s *server) loginForm(w http.ResponseWriter, r *http.Request) {
	if !s.loginNeeded() || s.who(r).in {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.login(w, r, http.StatusOK, "")
}

func (s *server) login(w http.ResponseWriter, r *http.Request, code int, problem string) {
	s.loginWithSaved(w, r, code, problem, "", localPath(r.FormValue("next")))
}

func (s *server) loginWithSaved(w http.ResponseWriter, r *http.Request, code int, problem, saved, next string) {
	b := s.base(w, r, "")
	b.Bare, b.LoggedIn = true, false
	p := loginPage{base: b, Next: localPath(next), Problem: problem, Accounts: s.accounts().Len() > 0, SavedText: saved}
	if p.Accounts {
		p.Name = r.PostFormValue("name")
	}
	p.SharedRetired = !p.Accounts && s.sharedRetired()
	p.NoWayIn = !p.Accounts && (s.Password == "" || p.SharedRetired)
	s.page(w, code, "login", p)
}

// logIn is POST /login: the right name and password, or with no accounts
// the shared password, start a new session; any session the browser had
// ends, so the token always changes at login.
func (s *server) logIn(w http.ResponseWriter, r *http.Request) {
	if !s.loginNeeded() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	addr := s.clientAddr(r)
	// Wrong passwords count per account name from this address, and for
	// the address as a whole; with no accounts the name is "".
	name := ""
	if s.accounts().Len() > 0 {
		name = r.PostFormValue("name")
	}
	// An address already told to wait takes no slot from the others.
	done := func() {}
	if s.accounts().Len() > 0 && s.lockout.WaitFor(addr, name, s.Now()) == 0 {
		done = s.startCheck(r.Context())
		if done == nil {
			w.Header().Set("Retry-After", "5")
			s.login(w, r, http.StatusServiceUnavailable, tooBusy)
			return
		}
		defer done()
	}
	now := s.Now()
	wait, limit, finish := s.lockout.ReserveFor(addr, name, now)
	if wait > 0 {
		done()
		secs := int(wait.Round(time.Second) / time.Second)
		w.Header().Set("Retry-After", fmt.Sprint(max(secs, 1)))
		s.login(w, r, http.StatusTooManyRequests, fmt.Sprintf("%s Try again in %ds.", tooManyWrong(limit, name), max(secs, 1)))
		return
	}
	var account, st string
	if set := s.accounts(); set.Len() > 0 {
		a, ok := set.Verify(name, r.PostFormValue("password"))
		done() // before the answer, which a slow browser may take its time to read
		if !ok {
			finish(false)
			s.login(w, r, http.StatusUnauthorized, "That name and password do not match an account.")
			return
		}
		account, st = a.Name, stamp(a)
	} else if s.sharedRetired() {
		finish(false)
		s.login(w, r, http.StatusUnauthorized, "Accounts were enabled, so web_password no longer logs anyone in, and users.yaml has no accounts. Add an account with: onq users add <name>.")
		return
	} else {
		got := sha256.Sum256([]byte(r.PostFormValue("password")))
		want := sha256.Sum256([]byte(s.Password))
		if s.Password == "" || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			finish(false)
			s.login(w, r, http.StatusUnauthorized, "That is not the password. It is the secret web_password.")
			return
		}
	}
	finish(true)
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.end(c.Value)
	}
	s.setSession(w, r, s.sessions.create(now, account, st))
	http.Redirect(w, r, localPath(r.PostFormValue("next")), http.StatusSeeOther)
}

func (s *server) setSession(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", MaxAge: int(sessionLife / time.Second),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secure(r),
	})
}

// logOut is POST /logout.
func (s *server) logOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.end(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secure(r)})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// localPath keeps a redirect target on this site: a path that starts with
// one "/", with no scheme or host, and no backslash or control byte, also
// once percent-decoded (a browser drops a tab or a newline, so "/<TAB>/host"
// would leave the site). Anything else is "/".
func localPath(p string) string {
	if !isLocalPath(p) {
		return "/"
	}
	return p
}

func isLocalPath(p string) bool {
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return false
	}
	for range 3 {
		if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.IndexFunc(p, func(c rune) bool {
			return c < 0x20 || c == 0x7f || c == '\\'
		}) >= 0 {
			return false
		}
		d, err := url.PathUnescape(p)
		if err != nil {
			return false
		}
		if d == p {
			return true
		}
		p = d
	}
	return false
}

// tooManyWrong says which wrong-password count refused a try for account
// ("" for the shared web_password, which has no account to name).
func tooManyWrong(limit lockout.Limit, account string) string {
	if limit == lockout.FromAddress || account == "" {
		return "Too many wrong passwords from this address."
	}
	return "Too many wrong passwords for this account."
}
