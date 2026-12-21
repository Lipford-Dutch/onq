package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/users"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func TestMain(m *testing.M) {
	users.SetTestCost(1000) // logins in these tests need not be slow
	os.Exit(m.Run())
}

// Passwords of the test accounts, planted so a test can search for them.
const (
	pwAdmin  = "admin-pass-planted-1"
	pwEditor = "editor-pass-planted-2"
	pwViewer = "viewer-pass-planted-3"
	pwSpare  = "spare-pass-planted-4"
)

var planted = []string{pwAdmin, pwEditor, pwViewer, pwSpare, testPassword, "pbkdf2"}

// recordingRunner remembers who fired each run.
type recordingRunner struct {
	mu    sync.Mutex
	fired []string
}

func (r *recordingRunner) Start(slug string, _ any, meta store.Meta) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fired = append(r.fired, meta.FiredBy)
	return 7, nil
}

func (r *recordingRunner) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.fired) == 0 {
		return "(none)"
	}
	return r.fired[len(r.fired)-1]
}

type accountSiteOpts struct {
	password  string
	needLogin bool
	accounts  bool // add admin, editor, viewer and spare
	secrets   secrets.Map
}

type accountSite struct {
	*httptest.Server
	srv    *server
	live   *users.Live
	runner *recordingRunner
	clock  *manualClock
}

func newAccountSite(t *testing.T, o accountSiteOpts) *accountSite {
	t.Helper()
	path := filepath.Join(t.TempDir(), users.FileName)
	if o.accounts {
		_, err := users.Update(path, func(s *users.Set) error {
			for _, a := range []struct {
				name string
				role users.Role
				pw   string
			}{{"ad", users.Admin, pwAdmin}, {"ed", users.Editor, pwEditor}, {"vi", users.Viewer, pwViewer}, {"spare", users.Viewer, pwSpare}} {
				if err := s.Add(a.name, strings.ToUpper(a.name)+" Display", a.role, a.pw); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	live, err := users.OpenLive(path)
	if err != nil {
		t.Fatal(err)
	}
	clock := &manualClock{t: t0}
	runner := &recordingRunner{}
	files := []File{{Path: "/data/workflows/w.yaml", Workflow: &workflow.Workflow{Slug: "w", Name: "Dub"}, Active: true}}
	s, h := newServer(Options{
		History: &fakeHistory{runs: everyStatus()}, Workflows: fakeWorkflows{files}, Runner: runner,
		Redactor: secrets.NewRedactor(o.secrets), Now: clock.Now, Users: live,
		Password: o.password, NeedLogin: o.needLogin,
	})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return &accountSite{Server: ts, srv: s, live: live, runner: runner, clock: clock}
}

// logInAs logs a new browser in with a name and password.
func (a *accountSite) logInAs(t *testing.T, name, password string) (*client, *http.Response, string) {
	t.Helper()
	c := newClient(a.URL)
	resp, page := c.logInName(t, name, password)
	return c, resp, page
}

func (c *client) logInName(t *testing.T, name, password string) (*http.Response, string) {
	t.Helper()
	return c.logInNameNext(t, name, password, "/")
}

func (c *client) logInNameNext(t *testing.T, name, password, next string) (*http.Response, string) {
	t.Helper()
	_, page := c.do(t, "GET", "/login", nil, nil)
	m := tokenRE.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("login page has no token: %s", page)
	}
	return c.do(t, "POST", "/login", url.Values{"csrf": {m[1]}, "name": {name}, "password": {password}, "next": {next}}, nil)
}

// token is the browser's form token, from any page it can open.
func (c *client) token(t *testing.T) string {
	t.Helper()
	for _, p := range []string{"/profile", "/login"} {
		_, page := c.do(t, "GET", p, nil, nil)
		if m := tokenRE.FindStringSubmatch(page); m != nil {
			return m[1]
		}
	}
	t.Fatal("no page has a form token")
	return ""
}

func (c *client) post(t *testing.T, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf", c.token(t))
	return c.do(t, "POST", path, form, nil)
}

func sessionOf(resp *http.Response) string {
	for _, ck := range resp.Cookies() {
		if ck.Name == sessionCookie {
			return ck.Value
		}
	}
	return ""
}

func toLogin(resp *http.Response) bool {
	return resp.StatusCode == http.StatusSeeOther && strings.HasPrefix(resp.Header.Get("Location"), "/login")
}

// TestRouteTable walks every route in the permission table as nobody and
// as each role: nobody is sent to the login, a lesser role gets 403, and
// the stated role or a greater one gets through.
func TestRouteTable(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	routes := a.srv.routes()
	if len(routes) < 20 {
		t.Fatalf("only %d routes", len(routes))
	}
	// What each route needs, written down from the plan apart from the
	// table: a route the table has and this list lacks fails the test.
	want := map[string]level{
		"GET /static/": public, "GET /login": public, "POST /login": public, "POST /logout": public,
		"GET /{$}": viewer, "GET /workflows/{slug}": viewer, "GET /runs": viewer, "GET /runs/{id}": viewer,
		"POST /theme": viewer, "GET /profile": viewer, "POST /profile": viewer, "POST /profile/password": viewer, "/": viewer,
		"POST /workflows/{slug}/run": editor, "POST /workflows/{slug}/dry-run": editor, "POST /workflows/{slug}/toggle": editor,
		"POST /runs/{id}/rerun": editor, "POST /runs/{id}/cancel": editor,
		"GET /new": editor, "POST /workflows": editor, "GET /workflows/{slug}/edit": editor,
		"POST /workflows/{slug}/edit": editor, "GET /workflows/{slug}/delete": editor, "POST /workflows/{slug}/delete": editor,
		"GET /settings": editor, "POST /settings/secrets": admin, "GET /settings/secrets/{name}/delete": admin, "GET /tokens": admin, "POST /tokens": admin, "POST /tokens/{id}/revoke": admin,
		"GET /users": admin, "POST /users": admin, "POST /users/{name}/role": admin,
		"POST /users/{name}/password": admin, "GET /users/{name}/remove": admin, "POST /users/{name}/remove": admin,
	}
	for _, rt := range routes {
		w, ok := want[rt.pattern]
		switch {
		case rt.least == unset || rt.handle == nil:
			t.Errorf("%s has no stated role", rt.pattern)
		case !ok:
			t.Errorf("%s is not in this test's list; add it with the role it needs", rt.pattern)
		case w != rt.least:
			t.Errorf("%s needs %d in the table, want %d", rt.pattern, rt.least, w)
		}
		delete(want, rt.pattern)
	}
	for p := range want {
		t.Errorf("%s is not in the table", p)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("a route with no role was registered")
			}
		}()
		a.srv.register(http.NewServeMux(), []route{{"GET /x", unset, a.srv.notFound}})
	}()

	clients := map[level]*client{public: newClient(a.URL)}
	for lv, who := range map[level][2]string{viewer: {"vi", pwViewer}, editor: {"ed", pwEditor}, admin: {"ad", pwAdmin}} {
		c, resp, _ := a.logInAs(t, who[0], who[1])
		if resp.StatusCode != http.StatusSeeOther || sessionOf(resp) == "" {
			t.Fatalf("log in as %s: %d", who[0], resp.StatusCode)
		}
		clients[lv] = c
	}
	path := func(pattern string) (method, p string) {
		method, p, ok := strings.Cut(pattern, " ")
		if !ok {
			method, p = "GET", pattern
		}
		switch p {
		case "/":
			p = "/nope"
		case "/{$}":
			p = "/"
		case "/static/":
			p = assetURL("onq.css")
		}
		r := strings.NewReplacer("{slug}", "w", "{id}", "1", "{name}", "spare")
		return method, r.Replace(p)
	}
	for _, lv := range []level{public, viewer, editor, admin} {
		c := clients[lv]
		for _, rt := range routes {
			method, p := path(rt.pattern)
			if rt.pattern == "POST /logout" || rt.pattern == "POST /users/{name}/remove" {
				continue // they end what the walk needs; tested on their own
			}
			var resp *http.Response
			var page string
			if method == "POST" {
				form := url.Values{"csrf": {c.token(t)}}
				resp, page = c.do(t, method, p, form, nil)
			} else {
				resp, page = c.do(t, method, p, nil, nil)
			}
			switch {
			case rt.least == public:
				if resp.StatusCode == http.StatusForbidden {
					t.Errorf("%s as %d: 403 on a public route", rt.pattern, lv)
				}
			case lv == public:
				if !toLogin(resp) {
					t.Errorf("%s as nobody: %d %s, want the login", rt.pattern, resp.StatusCode, resp.Header.Get("Location"))
				}
			case lv < rt.least:
				if resp.StatusCode != http.StatusForbidden || !strings.Contains(page, "Not allowed") || !strings.Contains(page, `class="problem"`) {
					t.Errorf("%s as %d: %d, want 403 with the error page", rt.pattern, lv, resp.StatusCode)
				}
			default:
				if resp.StatusCode == http.StatusForbidden || toLogin(resp) {
					t.Errorf("%s as %d: %d %s, want it let through", rt.pattern, lv, resp.StatusCode, resp.Header.Get("Location"))
				}
			}
		}
	}
	// The remove: a viewer and an editor are refused, an admin removes.
	for _, lv := range []level{viewer, editor} {
		if resp, _ := clients[lv].post(t, "/users/spare/remove", nil); resp.StatusCode != http.StatusForbidden {
			t.Errorf("remove as %d: %d", lv, resp.StatusCode)
		}
	}
	if resp, _ := clients[admin].post(t, "/users/spare/remove", nil); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("remove as admin: %d", resp.StatusCode)
	}
	if _, ok := a.live.Current().Get("spare"); ok {
		t.Error("spare was not removed")
	}
}

// TestControlsFollowTheRole checks a page never shows a control the role
// cannot use, and that a run fired by hand records who fired it.
func TestControlsFollowTheRole(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	vi, _, _ := a.logInAs(t, "vi", pwViewer)
	ed, _, _ := a.logInAs(t, "ed", pwEditor)
	ad, _, _ := a.logInAs(t, "ad", pwAdmin)
	for _, c := range []struct {
		c                  *client
		run, rerun, admins bool
		display            string
	}{{vi, false, false, false, "VI Display"}, {ed, true, true, false, "ED Display"}, {ad, true, true, true, "AD Display"}} {
		_, wf := c.c.do(t, "GET", "/workflows/w", nil, nil)
		_, run := c.c.do(t, "GET", "/runs/1", nil, nil)
		_, home := c.c.do(t, "GET", "/", nil, nil)
		if got := strings.Contains(wf, `action="/workflows/w/run"`); got != c.run {
			t.Errorf("%s: fire form %v", c.display, got)
		}
		if got := strings.Contains(run, `action="/runs/1/rerun"`); got != c.rerun {
			t.Errorf("%s: re-run form %v", c.display, got)
		}
		if got := strings.Contains(home, `href="/settings"`); got != c.run {
			t.Errorf("%s: settings link %v", c.display, got)
		}
		if got := strings.Contains(home, `href="/users"`); got != c.admins {
			t.Errorf("%s: users link %v", c.display, got)
		}
		if !strings.Contains(home, `href="/profile"`) || !strings.Contains(home, c.display) {
			t.Errorf("%s: the header does not show the account", c.display)
		}
	}
	if resp, _ := vi.post(t, "/workflows/w/run", url.Values{"payload": {"{}"}}); resp.StatusCode != http.StatusForbidden || a.runner.last() != "(none)" {
		t.Errorf("viewer fire: %d, fired %q", resp.StatusCode, a.runner.last())
	}
	if resp, _ := ed.post(t, "/workflows/w/run", url.Values{"payload": {"{}"}}); resp.StatusCode != http.StatusSeeOther || a.runner.last() != "ed" {
		t.Errorf("editor fire: %d, fired by %q", resp.StatusCode, a.runner.last())
	}
	if resp, _ := ad.post(t, "/runs/1/rerun", nil); resp.StatusCode != http.StatusSeeOther || a.runner.last() != "ad" {
		t.Errorf("admin re-run: %d, fired by %q", resp.StatusCode, a.runner.last())
	}
}

// TestFiredByShown checks the run list and a run's page say who fired it.
func TestFiredByShown(t *testing.T) {
	runs := everyStatus()
	runs[0].FiredBy = "keith"
	srv := fakeSite(t, secrets.Map{}, runs, nil)
	for _, p := range []string{"/runs", "/runs/1"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b := new(strings.Builder)
		buf := make([]byte, 1<<16)
		for {
			n, err := resp.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		resp.Body.Close()
		if !strings.Contains(plain(b.String()), "manual, by keith") {
			t.Errorf("%s does not say who fired run 1", p)
		}
	}
}

func TestLoginWithAccounts(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true, password: testPassword})
	c := newClient(a.URL)
	resp, page := c.do(t, "GET", "/login", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(page, `name="name"`) || !strings.Contains(page, `name="password"`) {
		t.Fatalf("login form: %d\n%s", resp.StatusCode, page)
	}
	// The shared password no longer logs in once there is an account.
	if resp, _ := c.logIn(t, testPassword, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("shared password with accounts: %d", resp.StatusCode)
	}
	r1, p1 := c.logInName(t, "nobody", pwViewer)
	r2, p2 := c.logInName(t, "vi", "wrong-password-here")
	msg := "That name and password do not match an account."
	if r1.StatusCode != http.StatusUnauthorized || r2.StatusCode != http.StatusUnauthorized ||
		!strings.Contains(p1, msg) || !strings.Contains(p2, msg) {
		t.Errorf("unknown name %d, wrong password %d", r1.StatusCode, r2.StatusCode)
	}
	// Right name and password: a session, and logging in again rotates it.
	c, resp, _ = a.logInAs(t, "vi", pwViewer)
	first := sessionOf(resp)
	if resp.StatusCode != http.StatusSeeOther || first == "" {
		t.Fatalf("right password: %d", resp.StatusCode)
	}
	resp, _ = c.post(t, "/login", url.Values{"name": {"vi"}, "password": {pwViewer}})
	second := sessionOf(resp)
	if second == "" || second == first {
		t.Errorf("the session token did not change at login")
	}
	stale := newClient(a.URL)
	u, _ := url.Parse(a.URL)
	stale.Jar.SetCookies(u, []*http.Cookie{{Name: sessionCookie, Value: first}})
	if resp, _ := stale.do(t, "GET", "/", nil, nil); !toLogin(resp) {
		t.Errorf("the old token still works: %d", resp.StatusCode)
	}
	// Log out ends the session.
	resp, _ = c.post(t, "/logout", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("log out: %d", resp.StatusCode)
	}
	again := newClient(a.URL)
	again.Jar.SetCookies(u, []*http.Cookie{{Name: sessionCookie, Value: second}})
	if resp, _ := again.do(t, "GET", "/", nil, nil); !toLogin(resp) {
		t.Errorf("the session lives on after log out: %d", resp.StatusCode)
	}
}

// TestLoginTiming checks an unknown name takes about as long as a wrong
// password: neither returns early.
func TestLoginTiming(t *testing.T) {
	defer users.SetTestCost(50000)()
	a := newAccountSite(t, accountSiteOpts{})
	if _, err := a.live.Update(func(s *users.Set) error { return s.Add("vi", "", users.Admin, pwViewer) }); err != nil {
		t.Fatal(err)
	}
	took := func(name string) time.Duration {
		best := time.Hour
		for i := 0; i < 3; i++ {
			c := newClient(a.URL)
			_, page := c.do(t, "GET", "/login", nil, nil)
			tok := tokenRE.FindStringSubmatch(page)[1]
			start := time.Now()
			c.do(t, "POST", "/login", url.Values{"csrf": {tok}, "name": {name}, "password": {"wrong-password-x"}}, nil)
			best = min(best, time.Since(start))
		}
		return best
	}
	known, unknown := took("vi"), took("nobody")
	if unknown < known/2 || unknown > known*2 {
		t.Errorf("wrong password %v, unknown name %v", known, unknown)
	}
}

func TestAccountLockout(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	c := newClient(a.URL)
	for i := 0; i < freeTries; i++ {
		if resp, _ := c.logInName(t, "vi", "wrong-password-x"); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("try %d: %d", i+1, resp.StatusCode)
		}
	}
	c.logInName(t, "nobody", "wrong-password-x") // an unknown name has its own count
	if resp, _ := c.logInName(t, "vi", "wrong-password-x"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("sixth wrong try: %d", resp.StatusCode)
	}
	if resp, _ := c.logInName(t, "vi", pwViewer); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("right password while locked out: %d", resp.StatusCode)
	}
	if resp, _ := newClient(a.URL).logInName(t, "ed", pwEditor); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("another account from the same address: %d", resp.StatusCode)
	}
	a.clock.add(longestWait)
	if resp, _ := c.logInName(t, "vi", pwViewer); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("after the wait: %d", resp.StatusCode)
	}
}

// TestLockoutInterleaved checks that one account's right password does not
// clear the wrong ones another account's name ran up from the same address:
// five wrong for ad, vi logs in, one more wrong for ad, and ad is locked.
func TestLockoutInterleaved(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	c := newClient(a.URL)
	for i := 0; i < freeTries; i++ {
		if resp, _ := c.logInName(t, "ad", "wrong-password-x"); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("try %d: %d", i+1, resp.StatusCode)
		}
	}
	if resp, _ := newClient(a.URL).logInName(t, "vi", pwViewer); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("vi's right password: %d", resp.StatusCode)
	}
	if resp, _ := c.logInName(t, "ad", "wrong-password-x"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("sixth wrong try: %d", resp.StatusCode)
	}
	if resp, _ := c.logInName(t, "ad", "wrong-password-x"); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("seventh try for ad after vi logged in between: %d, want 429", resp.StatusCode)
	}
	if resp, _ := newClient(a.URL).logInName(t, "vi", pwViewer); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("vi while ad is locked: %d", resp.StatusCode)
	}
}

// TestProfilePasswordLockout checks that a locked-out password change says
// how long to wait, as the login does.
func TestProfilePasswordLockout(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	vi, _, _ := a.logInAs(t, "vi", pwViewer)
	wrong := url.Values{"current": {"wrong-password-x"}, "new": {"new-password-77"}, "again": {"new-password-77"}}
	for i := 0; i <= freeTries; i++ {
		if resp, _ := vi.post(t, "/profile/password", wrong); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("wrong try %d: %d", i+1, resp.StatusCode)
		}
	}
	resp, page := vi.post(t, "/profile/password", wrong)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "1" || !strings.Contains(page, "Try again in 1s.") {
		t.Errorf("locked out: %d Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

// TestSessionsEnd checks a session ends when its account's password or
// role changes, or the account is removed, from the CLI as well as here.
func TestSessionsEnd(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	alive := func(c *client) bool {
		resp, _ := c.do(t, "GET", "/runs", nil, nil)
		return resp.StatusCode == 200
	}
	// A new password, set elsewhere (onq users passwd).
	vi, _, _ := a.logInAs(t, "vi", pwViewer)
	if !alive(vi) {
		t.Fatal("not logged in")
	}
	if _, err := users.Update(a.live.Path(), func(s *users.Set) error { return s.SetPassword("vi", "another-password-9") }); err != nil {
		t.Fatal(err)
	}
	if alive(vi) {
		t.Error("the session outlived a new password")
	}
	// A new role, from the Users page.
	ed, _, _ := a.logInAs(t, "ed", pwEditor)
	ad, _, _ := a.logInAs(t, "ad", pwAdmin)
	if resp, _ := ad.post(t, "/users/ed/role", url.Values{"role": {"viewer"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("role change: %d", resp.StatusCode)
	}
	if alive(ed) {
		t.Error("the session outlived a role change")
	}
	if ed2, _, _ := a.logInAs(t, "ed", pwEditor); !alive(ed2) {
		t.Error("cannot log in after a role change")
	} else if resp, _ := ed2.post(t, "/workflows/w/run", nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("the new role does not apply: %d", resp.StatusCode)
	}
	// Removed.
	sp, _, _ := a.logInAs(t, "spare", pwSpare)
	if resp, _ := ad.post(t, "/users/spare/remove", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("remove: %d", resp.StatusCode)
	}
	if alive(sp) {
		t.Error("the session outlived its account")
	}
	if !alive(ad) {
		t.Error("the admin's own session ended")
	}
}

// TestProfile changes the display name and the password: the current
// password is needed, and the other sessions end while this one goes on.
func TestProfile(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	vi, _, _ := a.logInAs(t, "vi", pwViewer)
	other, _, _ := a.logInAs(t, "vi", pwViewer)
	resp, page := vi.do(t, "GET", "/profile", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(page, `name="display"`) || !strings.Contains(page, `name="current"`) {
		t.Fatalf("profile: %d", resp.StatusCode)
	}
	if resp, _ := vi.post(t, "/profile", url.Values{"display": {"Vivian"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("display: %d", resp.StatusCode)
	}
	if _, home := vi.do(t, "GET", "/", nil, nil); !strings.Contains(home, "Vivian") {
		t.Error("the header does not show the new display name")
	}
	if resp, _ := vi.post(t, "/profile/password", url.Values{"current": {"wrong-password-x"}, "new": {"new-password-77"}, "again": {"new-password-77"}}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong current password: %d", resp.StatusCode)
	}
	if resp, _ := vi.post(t, "/profile/password", url.Values{"current": {pwViewer}, "new": {"new-password-77"}, "again": {"new-password-78"}}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("two new passwords: %d", resp.StatusCode)
	}
	if resp, _ := vi.post(t, "/profile/password", url.Values{"current": {pwViewer}, "new": {"short"}, "again": {"short"}}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("short password: %d", resp.StatusCode)
	}
	if resp, _ := vi.post(t, "/profile/password", url.Values{"current": {pwViewer}, "new": {"new-password-77"}, "again": {"new-password-77"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("new password: %d", resp.StatusCode)
	}
	if resp, _ := vi.do(t, "GET", "/runs", nil, nil); resp.StatusCode != 200 {
		t.Errorf("this session ended: %d", resp.StatusCode)
	}
	if resp, _ := other.do(t, "GET", "/runs", nil, nil); !toLogin(resp) {
		t.Errorf("the other session goes on: %d", resp.StatusCode)
	}
	if _, resp, _ := a.logInAs(t, "vi", "new-password-77"); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("the new password does not log in: %d", resp.StatusCode)
	}
}

// TestUsersPage adds, changes and removes accounts as an admin, and keeps
// the last admin.
func TestUsersPage(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	ad, _, _ := a.logInAs(t, "ad", pwAdmin)
	resp, page := ad.do(t, "GET", "/users", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(page, "spare") || !strings.Contains(page, "(you)") {
		t.Fatalf("users page: %d", resp.StatusCode)
	}
	if resp, _ := ad.post(t, "/users", url.Values{"name": {"newbie"}, "display": {"New"}, "role": {"editor"}, "password": {"newbie-pass-11"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add: %d", resp.StatusCode)
	}
	if got, ok := a.live.Current().Get("newbie"); !ok || got.Role != users.Editor {
		t.Errorf("added %+v %v", got, ok)
	}
	for name, form := range map[string]url.Values{
		"bad name":  {"name": {"New Bie"}, "role": {"viewer"}, "password": {"newbie-pass-11"}},
		"duplicate": {"name": {"newbie"}, "role": {"viewer"}, "password": {"newbie-pass-11"}},
		"short":     {"name": {"other"}, "role": {"viewer"}, "password": {"short"}},
		"role":      {"name": {"other"}, "role": {"owner"}, "password": {"newbie-pass-11"}},
	} {
		if resp, page := ad.post(t, "/users", form); resp.StatusCode != http.StatusBadRequest || !strings.Contains(page, "was not added") {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	if resp, _ := ad.post(t, "/users/newbie/password", url.Values{"password": {"newbie-pass-22"}}); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("set password: %d", resp.StatusCode)
	}
	if _, ok := a.live.Current().Verify("newbie", "newbie-pass-22"); !ok {
		t.Error("the new password does not verify")
	}
	if resp, page := ad.do(t, "GET", "/users/newbie/remove", nil, nil); resp.StatusCode != 200 || !strings.Contains(page, "Remove newbie?") {
		t.Errorf("ask: %d", resp.StatusCode)
	}
	if resp, _ := ad.do(t, "GET", "/users/ghost/remove", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("ask about a ghost: %d", resp.StatusCode)
	}
	if resp, _ := ad.post(t, "/users/ghost/role", url.Values{"role": {"viewer"}}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("role of a ghost: %d", resp.StatusCode)
	}
	// The last admin keeps the role and the account.
	if resp, page := ad.post(t, "/users/ad/role", url.Values{"role": {"editor"}}); resp.StatusCode != http.StatusConflict || !strings.Contains(page, "last admin") {
		t.Errorf("demote the last admin: %d", resp.StatusCode)
	}
	if resp, _ := ad.post(t, "/users/ad/remove", nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("remove the last admin: %d", resp.StatusCode)
	}
	// An admin setting their own password stays logged in.
	if resp, _ := ad.post(t, "/users/ad/password", url.Values{"password": {"admin-pass-new-5"}}); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("own password: %d", resp.StatusCode)
	}
	if resp, _ := ad.do(t, "GET", "/users", nil, nil); resp.StatusCode != 200 {
		t.Errorf("own session ended after setting own password: %d", resp.StatusCode)
	}
}

// TestFirstAccountRetiresPassword: the shared login is an admin, sees the
// Users page with the warning, and once it adds the first account the
// shared password and its session stop working.
func TestFirstAccountRetiresPassword(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{password: testPassword})
	c := newClient(a.URL)
	if resp, _ := c.logIn(t, testPassword, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("shared login: %d", resp.StatusCode)
	}
	resp, page := c.do(t, "GET", "/users", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(page, "retires the shared password") {
		t.Fatalf("users page for the shared login: %d\n%s", resp.StatusCode, page)
	}
	if strings.Contains(page, `value="viewer"`) {
		t.Error("the first account may be given a role other than admin")
	}
	if _, home := c.do(t, "GET", "/", nil, nil); strings.Contains(home, `href="/profile"`) || !strings.Contains(home, `href="/settings"`) {
		t.Error("the shared login shows a profile link, or no settings link")
	}
	if resp, _ := c.post(t, "/users", url.Values{"name": {"keith"}, "role": {"admin"}, "password": {"keith-pass-123"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add the first account: %d", resp.StatusCode)
	}
	if resp, _ := c.do(t, "GET", "/runs", nil, nil); !toLogin(resp) {
		t.Errorf("the shared session goes on: %d", resp.StatusCode)
	}
	if resp, _ := newClient(a.URL).logIn(t, testPassword, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the shared password still logs in: %d", resp.StatusCode)
	}
	if _, resp, _ := a.logInAs(t, "keith", "keith-pass-123"); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("the new account does not log in: %d", resp.StatusCode)
	}
}

// TestOpenLoopbackAddsFirstAccount: with no login the UI is open as admin,
// fires record no one, and the first account closes it.
func TestOpenLoopbackAddsFirstAccount(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{})
	c := newClient(a.URL)
	if resp, _ := c.do(t, "GET", "/settings", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("open settings: %d", resp.StatusCode)
	}
	if resp, _ := c.post(t, "/workflows/w/run", nil); resp.StatusCode != http.StatusSeeOther || a.runner.last() != "" {
		t.Errorf("open fire: %d by %q", resp.StatusCode, a.runner.last())
	}
	if resp, page := c.do(t, "GET", "/users", nil, nil); resp.StatusCode != 200 || !strings.Contains(page, "retires the open access") {
		t.Errorf("open users page: %d", resp.StatusCode)
	}
	if resp, _ := c.post(t, "/users", url.Values{"name": {"keith"}, "role": {"admin"}, "password": {"keith-pass-123"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add: %d", resp.StatusCode)
	}
	if resp, _ := c.do(t, "GET", "/", nil, nil); !toLogin(resp) {
		t.Errorf("still open after the first account: %d", resp.StatusCode)
	}
}

// TestNoWayIn: serve refuses the open UI beyond loopback, so with no
// account and no password nobody gets in and the login page says why.
func TestNoWayIn(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{needLogin: true})
	c := newClient(a.URL)
	if resp, _ := c.do(t, "GET", "/", nil, nil); !toLogin(resp) {
		t.Errorf("open: %d", resp.StatusCode)
	}
	if _, page := c.do(t, "GET", "/login", nil, nil); !strings.Contains(page, "nobody can log in") {
		t.Error("the login page does not say why")
	}
	if resp, _ := c.logIn(t, "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("an empty password logs in: %d", resp.StatusCode)
	}
}

// TestNoSecretOnAnyPage plants every password and looks for them, and for
// any hash, on every page every role can open.
func TestNoSecretOnAnyPage(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	ad, _, _ := a.logInAs(t, "ad", pwAdmin)
	vi, _, _ := a.logInAs(t, "vi", pwViewer)
	var pages []string
	for _, c := range []*client{ad, vi, newClient(a.URL)} {
		for _, p := range []string{"/", "/runs", "/runs/1", "/workflows/w", "/settings", "/profile", "/users", "/users/spare/remove", "/login"} {
			_, page := c.do(t, "GET", p, nil, nil)
			pages = append(pages, page)
		}
	}
	// Refused forms show their pages too.
	_, page := ad.post(t, "/users", url.Values{"name": {"x y"}, "password": {pwSpare}})
	pages = append(pages, page)
	_, page = vi.post(t, "/profile/password", url.Values{"current": {pwSpare}, "new": {pwEditor}, "again": {pwAdmin}})
	pages = append(pages, page)
	_, page = newClient(a.URL).logInName(t, "vi", pwAdmin)
	pages = append(pages, page)
	for _, page := range pages {
		for _, s := range planted {
			if strings.Contains(page, s) {
				t.Errorf("%q appears on a page", s)
			}
		}
	}
}

// TestSharedSessionEndsWithAccounts: a shared-password session met while
// accounts exist is ended, so emptying users.yaml later does not revive it.
func TestSharedSessionEndsWithAccounts(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{password: testPassword})
	c := newClient(a.URL)
	if resp, _ := c.logIn(t, testPassword, nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("shared login: %d", resp.StatusCode)
	}
	if _, err := users.Update(a.live.Path(), func(s *users.Set) error { return s.Add("keith", "", users.Admin, pwAdmin) }); err != nil {
		t.Fatal(err)
	}
	if resp, _ := c.do(t, "GET", "/runs", nil, nil); !toLogin(resp) {
		t.Fatalf("the shared session works beside accounts: %d", resp.StatusCode)
	}
	// Every account removed by hand: back to the shared password.
	if err := os.WriteFile(a.live.Path(), []byte("users: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.clock.add(time.Second)
	if resp, _ := c.do(t, "GET", "/runs", nil, nil); !toLogin(resp) {
		t.Errorf("the old shared session came back: %d", resp.StatusCode)
	}
}

// TestHeaderNameIsClean: the display name in the header is redacted like
// every other value from a file.
func TestHeaderNameIsClean(t *testing.T) {
	const secret = "display-secret-value-42"
	a := newAccountSite(t, accountSiteOpts{accounts: true, secrets: secrets.Map{"planted": secret}})
	if _, err := a.live.Update(func(s *users.Set) error { return s.SetDisplay("vi", "Vi "+secret) }); err != nil {
		t.Fatal(err)
	}
	vi, _, _ := a.logInAs(t, "vi", pwViewer)
	_, home := vi.do(t, "GET", "/", nil, nil)
	if strings.Contains(home, secret) || !strings.Contains(home, "${secrets.planted}") {
		t.Errorf("the header shows the display name unredacted")
	}
}

// TestSettingsSaysRetiredOnlyWithAPassword: the settings page mentions a
// retired shared password only when one is set.
func TestSettingsSaysRetiredOnlyWithAPassword(t *testing.T) {
	for _, pw := range []string{"", testPassword} {
		a := newAccountSite(t, accountSiteOpts{accounts: true, password: pw})
		ad, _, _ := a.logInAs(t, "ad", pwAdmin)
		_, page := ad.do(t, "GET", "/settings", nil, nil)
		if got := strings.Contains(page, "retired"); got != (pw != "") {
			t.Errorf("password %q: the page says retired: %v", pw, got)
		}
		if !strings.Contains(page, "accounts (users.yaml)") {
			t.Errorf("password %q: the page does not say accounts", pw)
		}
	}
}

// editorSite serves a real data folder that can be edited in the browser,
// with the accounts of newAccountSite. Its one workflow, w, holds the
// value of the secret planted as text, which the editor shows as written.
func editorSite(t *testing.T) (*httptest.Server, *Folder, *users.Live) {
	t.Helper()
	const planted = "planted-secret-in-a-file-77"
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "workflows"), 0o755)
	src := "name: W\non:\n  webhook:\n    path: /hooks/w\nsteps:\n  - name: say\n    command:\n      argv: [echo, " + planted + "]\n"
	os.WriteFile(filepath.Join(dir, "workflows", "w.yaml"), []byte(src), 0o644)
	path := filepath.Join(dir, users.FileName)
	_, err := users.Update(path, func(s *users.Set) error {
		if err := s.Add("ad", "", users.Admin, pwAdmin); err != nil {
			return err
		}
		if err := s.Add("ed", "", users.Editor, pwEditor); err != nil {
			return err
		}
		return s.Add("vi", "", users.Viewer, pwViewer)
	})
	if err != nil {
		t.Fatal(err)
	}
	live, err := users.OpenLive(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	sec := secrets.Map{"planted": planted}
	folder := &Folder{DB: db, Data: dir, Secrets: sec}
	srv := httptest.NewServer(New(Options{
		History: folder, Workflows: folder, Editor: folder, Runner: folder,
		Redactor: secrets.NewRedactor(sec), Users: live,
	}))
	t.Cleanup(func() {
		srv.Close()
		folder.Wait()
		db.Close()
	})
	return srv, folder, live
}

// TestEditorRoutesFollowTheRole: a viewer is shown no New, Edit or Delete
// and is refused them (403 on GET and POST, nothing written), and cannot
// reach the unredacted text of the editor or the settings; an editor can.
func TestEditorRoutesFollowTheRole(t *testing.T) {
	srv, folder, _ := editorSite(t)
	a := &accountSite{Server: srv}
	vi, _, _ := a.logInAs(t, "vi", pwViewer)
	ed, _, _ := a.logInAs(t, "ed", pwEditor)
	const planted = "planted-secret-in-a-file-77"
	file := filepath.Join(folder.Dir(), "w.yaml")
	before, _ := os.ReadFile(file)

	_, home := vi.do(t, "GET", "/", nil, nil)
	_, wf := vi.do(t, "GET", "/workflows/w", nil, nil)
	if strings.Contains(home, `href="/new"`) || strings.Contains(wf, `/workflows/w/edit"`) || strings.Contains(wf, `/workflows/w/delete"`) {
		t.Error("a viewer is shown New, Edit or Delete")
	}
	if strings.Contains(wf, planted) {
		t.Error("the workflow's read page shows the secret's value")
	}
	for _, p := range []string{"/new", "/workflows/w/edit", "/workflows/w/delete", "/settings"} {
		resp, page := vi.do(t, "GET", p, nil, nil)
		if resp.StatusCode != http.StatusForbidden || strings.Contains(page, planted) {
			t.Errorf("viewer GET %s: %d", p, resp.StatusCode)
		}
	}
	for p, form := range map[string]url.Values{
		"/workflows":          {"slug": {"made-by-viewer"}, "text": {validYAML}, "action": {"save"}},
		"/workflows/w/edit":   {"text": {validYAML}, "action": {"save"}},
		"/workflows/w/delete": {},
	} {
		if resp, _ := vi.post(t, p, form); resp.StatusCode != http.StatusForbidden {
			t.Errorf("viewer POST %s: %d", p, resp.StatusCode)
		}
	}
	after, err := os.ReadFile(file)
	if err != nil || string(after) != string(before) {
		t.Error("a viewer's request changed or removed w.yaml")
	}
	if _, err := os.Stat(filepath.Join(folder.Dir(), "made-by-viewer.yaml")); !os.IsNotExist(err) {
		t.Error("a viewer created a workflow")
	}

	// An editor sees and uses them; the editor redacts literal secrets too.
	_, home = ed.do(t, "GET", "/", nil, nil)
	_, wf = ed.do(t, "GET", "/workflows/w", nil, nil)
	if !strings.Contains(home, `href="/new"`) || !strings.Contains(wf, `/workflows/w/edit"`) || !strings.Contains(wf, `/workflows/w/delete"`) {
		t.Error("an editor is not shown New, Edit and Delete")
	}
	if resp, page := ed.do(t, "GET", "/workflows/w/edit", nil, nil); resp.StatusCode != 200 || strings.Contains(page, planted) {
		t.Errorf("editor GET edit: %d (leaked secret=%v)", resp.StatusCode, strings.Contains(page, planted))
	}
	if resp, _ := ed.do(t, "GET", "/settings", nil, nil); resp.StatusCode != http.StatusOK {
		t.Errorf("editor GET /settings: %d", resp.StatusCode)
	}
	if resp, _ := ed.post(t, "/workflows", url.Values{"slug": {"made-by-editor"}, "text": {validYAML}, "action": {"save"}}); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("editor create: %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(folder.Dir(), "made-by-editor.yaml")); err != nil {
		t.Error("the editor's workflow was not written")
	}
}

// TestConcurrentLoginLockout checks that a burst of concurrent wrong-password
// logins cannot race past the lockout threshold during slow PBKDF2 checks.
func TestConcurrentLoginLockout(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	const n = 20
	codes := make([]int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := newClient(a.URL)
			// Prime the CSRF cookie before the burst.
			c.do(t, "GET", "/login", nil, nil)
			<-start
			resp, _ := c.post(t, "/login", url.Values{"name": {"ad"}, "password": {"wrong-password-123"}})
			codes[i] = resp.StatusCode
		}(i)
	}
	close(start)
	wg.Wait()
	var n401, n429 int
	for _, code := range codes {
		switch code {
		case http.StatusUnauthorized:
			n401++
		case http.StatusTooManyRequests:
			n429++
		default:
			t.Errorf("unexpected status %d", code)
		}
	}
	if n401 > freeTries+1 {
		t.Errorf("got %d 401s and %d 429s; at most %d attempts may pass before lockout", n401, n429, freeTries+1)
	}
	if n429 == 0 {
		t.Errorf("got no 429 responses out of %d concurrent wrong logins", n)
	}
}

// TestSharedPasswordStaysRetiredAfterEmptyUsers checks that once an account
// has existed, emptying users.yaml does not bring back web_password (or open
// loopback access), either live or after restarting on the same data folder.
func TestSharedPasswordStaysRetiredAfterEmptyUsers(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true, password: testPassword})
	// Empty users.yaml while serve is running.
	if err := os.WriteFile(a.live.Path(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := newClient(a.URL)
	// Must not fall back to open UI on loopback.
	if resp, _ := c.do(t, "GET", "/", nil, nil); !toLogin(resp) {
		t.Fatalf("GET / after emptying users.yaml: %d, want redirect to /login", resp.StatusCode)
	}
	// Shared web_password must be refused.
	resp, page := c.post(t, "/login", url.Values{"password": {testPassword}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login with web_password after emptying users.yaml: %d, want 401", resp.StatusCode)
	}
	if !strings.Contains(page, "onq users add") {
		t.Errorf("login page does not say how to add an account:\n%s", plain(page))
	}

	// Reopening the same folder (as on serve restart) must still remember.
	reopened, err := users.OpenLive(a.live.Path())
	if err != nil {
		t.Fatal(err)
	}
	a2 := &accountSite{live: reopened}
	srv2 := httptest.NewServer(New(Options{
		History: &fakeHistory{}, Workflows: fakeWorkflows{}, Runner: a.runner,
		Redactor: secrets.NewRedactor(secrets.Map{}), Users: reopened, Password: testPassword,
	}))
	defer srv2.Close()
	a2.Server = srv2
	c2 := newClient(srv2.URL)
	if resp, _ := c2.do(t, "GET", "/", nil, nil); !toLogin(resp) {
		t.Fatalf("GET / after restart with emptied users.yaml: %d, want redirect to /login", resp.StatusCode)
	}
	if resp, _ := c2.post(t, "/login", url.Values{"password": {testPassword}}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login with web_password after restart: %d, want 401", resp.StatusCode)
	}
}

// Only so many passwords are checked at once; a login past that waits a
// little, then is told to try again, and is not counted as a wrong one.
func TestPasswordChecksAreCapped(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	a.srv.wait = 50 * time.Millisecond
	ed, _, _ := a.logInAs(t, "ed", pwEditor)
	_, profile := ed.do(t, "GET", "/profile", nil, nil)
	tok := tokenRE.FindStringSubmatch(profile)[1]

	if cap(a.srv.checks) != maxChecks || maxChecks != 4 {
		t.Fatalf("%d slots, want 4", cap(a.srv.checks))
	}
	for i := 0; i < maxChecks; i++ {
		a.srv.checks <- struct{}{}
	}
	for i := 0; i < freeTries+2; i++ {
		_, resp, page := a.logInAs(t, "vi", pwViewer)
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" || !strings.Contains(page, "Too many passwords are being checked") {
			t.Fatalf("login %d with every slot taken: %d, Retry-After %q", i, resp.StatusCode, resp.Header.Get("Retry-After"))
		}
	}
	resp, _ := ed.do(t, "POST", "/profile/password", url.Values{"csrf": {tok}, "current": {pwEditor}, "new": {"another-pass-99"}, "again": {"another-pass-99"}}, nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a password change with every slot taken: %d", resp.StatusCode)
	}

	// A browser that gives up stops waiting.
	a.srv.wait = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if a.srv.startCheck(ctx) != nil {
		t.Error("a cancelled request got a slot")
	}

	// A login that is waiting goes through when a slot comes free, and gives
	// it back, whether the password was right or wrong.
	got := make(chan int)
	go func() {
		_, resp, _ := a.logInAs(t, "vi", pwViewer)
		got <- resp.StatusCode
	}()
	time.Sleep(50 * time.Millisecond)
	for i := 0; i < maxChecks; i++ {
		<-a.srv.checks
	}
	if code := <-got; code != http.StatusSeeOther {
		t.Errorf("login after a slot came free: %d (busy answers must not count as wrong passwords)", code)
	}
	a.logInAs(t, "vi", "wrong-password")
	ed.do(t, "POST", "/profile/password", url.Values{"csrf": {tok}, "current": {"wrong"}}, nil)
	if n := len(a.srv.checks); n != 0 {
		t.Errorf("%d slots still taken", n)
	}
}

func TestSettingsNamesAndWriteOnlySecrets(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	path := filepath.Join(t.TempDir(), secrets.FileName)
	a.srv.Settings = Settings{SecretPath: path, DataDir: filepath.Dir(path),
		MCPServers: map[string]config.MCPServer{"tools-name": {URL: "https://private.example"}},
		Agents:     map[string]config.Agent{"agent-name": {Command: []string{"private-command"}}},
		SecretNames: func() []string {
			f, err := secrets.OpenFile(path)
			if err != nil {
				return nil
			}
			return f.Names()
		},
	}
	ed, _, _ := a.logInAs(t, "ed", pwEditor)
	ad, _, _ := a.logInAs(t, "ad", pwAdmin)
	post := func(c *client, action, value string, want int) {
		t.Helper()
		resp, body := c.post(t, "/settings/secrets", url.Values{"action": {action}, "name": {"service_key"}, "value": {value}})
		if resp.StatusCode != want || value != "" && strings.Contains(body, value) {
			t.Fatalf("unexpected response or reflected value, status %d", resp.StatusCode)
		}
	}
	post(ed, "set", "editor-secret", 403)
	post(ad, "set", "short", 400)
	for _, value := range []string{"first-secret", "next-secret"} {
		post(ad, "set", value, 303)
		f, err := secrets.OpenFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := f.Get("service_key"); got != value {
			t.Fatal("secret did not change")
		}
		for _, c := range []*client{ed, ad} {
			_, body := c.do(t, "GET", "/settings", nil, nil)
			if strings.Contains(body, value) || !strings.Contains(body, "service_key") || !strings.Contains(body, "agent-name") || !strings.Contains(body, "tools-name") {
				t.Fatal("missing name or exposed value")
			}
			if c == ed && (strings.Contains(body, "private") || strings.Contains(body, "/settings/secrets") || strings.Contains(body, filepath.Dir(path))) {
				t.Fatal("editor saw server details")
			}
			if c == ad && !strings.Contains(body, `type="password"`) {
				t.Fatal("missing password field")
			}
		}
	}
	post(ed, "delete", "", 403)
	post(ad, "delete", "", 303)
	if len(a.srv.Settings.SecretNames()) != 0 {
		t.Fatal("secret remains")
	}
}
