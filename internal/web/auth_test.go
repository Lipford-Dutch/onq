package web

import (
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

const testPassword = "correct-horse-battery"

// manualClock is a clock a test moves by hand.
type manualClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *manualClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// loginSite serves the UI with a password over fake data.
func loginSite(t *testing.T, trustProxy bool) (*httptest.Server, *manualClock) {
	t.Helper()
	clock := &manualClock{t: t0}
	files := []File{{Path: "/data/workflows/w.yaml", Workflow: &workflow.Workflow{Slug: "w", Name: "Dub"}, Active: true}}
	srv := httptest.NewServer(New(Options{
		History: &fakeHistory{runs: everyStatus()}, Workflows: fakeWorkflows{files}, Runner: noRunner{},
		Redactor: secrets.NewRedactor(secrets.Map{}), Now: clock.Now, Password: testPassword, TrustProxy: trustProxy,
	}))
	t.Cleanup(srv.Close)
	return srv, clock
}

type client struct {
	*http.Client
	base string
}

func newClient(base string) *client {
	jar, _ := cookiejar.New(nil)
	return &client{&http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, base}
}

func (c *client) do(t *testing.T, method, path string, form url.Values, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, c.base+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", c.base)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, plain(string(b))
}

// logIn posts a password from the login form and returns the response.
func (c *client) logIn(t *testing.T, password string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	_, page := c.do(t, "GET", "/login?next=/runs/2", nil, hdr)
	m := tokenRE.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("login page has no token: %s", page)
	}
	return c.do(t, "POST", "/login", url.Values{"csrf": {m[1]}, "password": {password}, "next": {"/runs/2"}}, hdr)
}

func TestLoginRequired(t *testing.T) {
	srv, _ := loginSite(t, false)
	c := newClient(srv.URL)
	for _, p := range []string{"/", "/runs", "/runs/1", "/workflows/w", "/settings", "/nope"} {
		resp, _ := c.do(t, "GET", p, nil, nil)
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
			t.Errorf("%s: %d %q", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	resp, _ := c.do(t, "GET", "/runs/1", nil, nil)
	if resp.Header.Get("Location") != "/login?next=%2Fruns%2F1" {
		t.Errorf("next: %q", resp.Header.Get("Location"))
	}
	if resp, _ := c.do(t, "GET", assetURL("onq.css"), nil, nil); resp.StatusCode != 200 {
		t.Errorf("the stylesheet is behind the login: %d", resp.StatusCode)
	}
	resp, page := c.do(t, "GET", "/login", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(page, `<input id="password" name="password" type="password"`) ||
		strings.Contains(page, "/data") || strings.Contains(page, `class="app-nav"`) || resp.Header.Get("Content-Security-Policy") != CSP {
		t.Errorf("login page: %d\n%s", resp.StatusCode, page)
	}
	// A POST without a session goes to the login, and nothing runs.
	if resp, _ := c.do(t, "POST", "/runs/1/rerun", url.Values{}, nil); resp.StatusCode == http.StatusSeeOther && resp.Header.Get("Location") == "/runs/1" {
		t.Error("a re-run without a session was accepted")
	}

	resp, page = c.logIn(t, "wrong", nil)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(page, "That is not the password") {
		t.Errorf("wrong password: %d", resp.StatusCode)
	}
	resp, _ = c.logIn(t, testPassword, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/runs/2" {
		t.Fatalf("right password: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	var session *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == sessionCookie {
			session = ck
		}
	}
	if session == nil || !session.HttpOnly || session.SameSite != http.SameSiteLaxMode || session.Secure || len(session.Value) < 43 {
		t.Errorf("session cookie %+v", session)
	}
	resp, page = c.do(t, "GET", "/", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(page, "Dub") || !strings.Contains(page, "Log out") {
		t.Errorf("logged in: %d", resp.StatusCode)
	}

	// Log out ends the session, even for a copy of its cookie.
	m := tokenRE.FindStringSubmatch(page)
	if resp, _ := c.do(t, "POST", "/logout", url.Values{"csrf": {m[1]}}, nil); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("logout: %d", resp.StatusCode)
	}
	other := newClient(srv.URL)
	u, _ := url.Parse(srv.URL)
	other.Jar.SetCookies(u, []*http.Cookie{session})
	if resp, _ := other.do(t, "GET", "/", nil, nil); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("an ended session still works: %d", resp.StatusCode)
	}
}

func TestSessionExpires(t *testing.T) {
	srv, clock := loginSite(t, false)
	c := newClient(srv.URL)
	c.logIn(t, testPassword, nil)
	clock.add(sessionLife - time.Minute)
	if resp, _ := c.do(t, "GET", "/", nil, nil); resp.StatusCode != 200 {
		t.Errorf("before 30 days: %d", resp.StatusCode)
	}
	clock.add(2 * time.Minute)
	if resp, _ := c.do(t, "GET", "/", nil, nil); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("after 30 days: %d", resp.StatusCode)
	}
}

func TestLockout(t *testing.T) {
	srv, clock := loginSite(t, false)
	c := newClient(srv.URL)
	for i := 1; i <= freeTries; i++ {
		if resp, _ := c.logIn(t, "wrong", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("wrong password %d: %d", i, resp.StatusCode)
		}
	}
	// The sixth wrong one starts a wait; during it even the right one is refused.
	c.logIn(t, "wrong", nil)
	resp, page := c.logIn(t, testPassword, nil)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "1" || !strings.Contains(page, "Try again in 1s") {
		t.Fatalf("during the wait: %d %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	// The wait doubles with each wrong password and stops at the cap.
	waits := []string{}
	for i := 0; i < 12; i++ {
		clock.add(longestWait)
		c.logIn(t, "wrong", nil)
		resp, _ := c.logIn(t, testPassword, nil)
		waits = append(waits, resp.Header.Get("Retry-After"))
	}
	if got := strings.Join(waits, ","); got != "2,4,8,16,32,64,128,256,300,300,300,300" {
		t.Errorf("waits %s", got)
	}
	// After the wait the right password gets in.
	clock.add(longestWait)
	if resp, _ := c.logIn(t, testPassword, nil); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("after the wait: %d", resp.StatusCode)
	}
	// Another address was never locked.
	c2 := newClient(srv.URL)
	if resp, _ := c2.logIn(t, testPassword, map[string]string{"X-Forwarded-For": "203.0.113.9"}); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("a fresh client: %d", resp.StatusCode)
	}
}

// TestTrustProxy checks X-Forwarded-Proto makes the cookies Secure only when
// trust_proxy is set.
func TestTrustProxy(t *testing.T) {
	https := map[string]string{"X-Forwarded-Proto": "https"}
	for _, trust := range []bool{false, true} {
		srv, _ := loginSite(t, trust)
		c := newClient(srv.URL)
		resp, _ := c.logIn(t, testPassword, https)
		for _, ck := range resp.Cookies() {
			if ck.Name == sessionCookie && ck.Secure != trust {
				t.Errorf("trust_proxy %v: session cookie Secure %v", trust, ck.Secure)
			}
		}
	}
}

func TestNoPasswordNoLogin(t *testing.T) {
	srv := fakeSite(t, secrets.Map{}, everyStatus(), nil)
	c := newClient(srv.URL)
	if resp, page := c.do(t, "GET", "/", nil, nil); resp.StatusCode != 200 || strings.Contains(page, "Log out") {
		t.Errorf("/: %d", resp.StatusCode)
	}
	if resp, _ := c.do(t, "GET", "/login", nil, nil); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("/login without a password: %d", resp.StatusCode)
	}
}

func TestLocalPath(t *testing.T) {
	cases := map[string]string{
		"/runs/2":                 "/runs/2",
		"/runs?q=a%20b&status=ok": "/runs?q=a%20b&status=ok",
		"/workflows/a%2Fb":        "/workflows/a%2Fb",
		"":                        "/",
		"runs":                    "/",
		"//evil.example":          "/",
		`/\evil.example`:          "/",
		"https://evil.example":    "/",
		"https://evil.example/x":  "/",
		"/\t/evil.example/x":      "/",
		"/\n/evil.example/x":      "/",
		"/\r/evil.example":        "/",
		"/\x7f/evil.example":      "/",
		"/%09/evil.example/x":     "/",
		"/%0a/evil.example":       "/",
		"/%2f/evil.example":       "/",
		"/%2F%2Fevil.example":     "/",
		"/%5cevil.example":        "/",
		"/%252f/evil.example":     "/",
		"/runs\\x":                "/",
		"/%zz":                    "/",
		"javascript:alert(1)":     "/",
		"/x?next=\tq":             "/",
	}
	for in, want := range cases {
		if got := localPath(in); got != want {
			t.Errorf("localPath(%q) = %q, want %q", in, got, want)
		}
		if want == "/" {
			if got := safeReturnPath(in); got != "/" {
				t.Errorf("safeReturnPath(%q) = %q, want /", in, got)
			}
		}
	}
}

// TestLoginNextStaysLocal checks the redirect after a login with a next
// that a browser would read as another site.
func TestLoginNextStaysLocal(t *testing.T) {
	a := newAccountSite(t, accountSiteOpts{accounts: true})
	c := newClient(a.URL)
	resp, _ := c.logInNameNext(t, "vi", pwViewer, "/\t/evil.example/x")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Errorf("login with a tab in next: %d Location %q, want 303 to /", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// TestEarlierVersionActive checks a file whose latest edit is invalid,
// while the last good version runs, shows both.
func TestEarlierVersionActive(t *testing.T) {
	files := []File{{
		Path: "/data/workflows/w.yaml", Workflow: &workflow.Workflow{Slug: "w", Name: "Dub", Trigger: workflow.Trigger{Kind: "webhook", Path: "/hooks/w"}},
		Errors: []string{"w.yaml: on: a workflow needs a trigger"}, Active: true,
	}}
	srv := fakeSite(t, secrets.Map{}, nil, files)
	for _, p := range []string{"/", "/workflows/w"} {
		_, body := fetch(t, srv.URL+p)
		body = plain(body)
		for _, w := range []string{"the earlier version is still active", "a workflow needs a trigger", "webhook /hooks/w"} {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q", p, w)
			}
		}
		if p == "/workflows/w" && !strings.Contains(body, `action="/workflows/w/run"`) {
			t.Error("the running version cannot be fired by hand")
		}
	}
}

// TestQueuedRun checks a run stored as running before any step ran.
func TestQueuedRun(t *testing.T) {
	run := store.Run{ID: 1, Workflow: "w", Trigger: "webhook", Status: "running", Started: t0, Payload: map[string]any{}}
	srv := fakeSite(t, secrets.Map{}, []store.Run{run}, nil)
	resp, body := fetch(t, srv.URL+"/runs/1")
	body = plain(body)
	if resp.StatusCode != 200 || !strings.Contains(body, "No step has run yet") || !strings.Contains(body, `http-equiv="refresh"`) {
		t.Errorf("queued run page: %d", resp.StatusCode)
	}
}

// TestLockoutCountsTheProxysAddress checks a client cannot dodge the wait by
// writing its own X-Forwarded-For: the proxy appends the real address, and
// only that last entry counts.
func TestLockoutCountsTheProxysAddress(t *testing.T) {
	srv, _ := loginSite(t, true)
	c := newClient(srv.URL)
	var last *http.Response
	for i := 0; i <= freeTries+1; i++ {
		made := fmt.Sprintf("198.51.100.%d, 203.0.113.7", i)
		last, _ = c.logIn(t, "wrong", map[string]string{"X-Forwarded-For": made})
	}
	if last.StatusCode != http.StatusTooManyRequests {
		t.Errorf("a new first address on every try was never made to wait: %d", last.StatusCode)
	}
}

// TestRunListsReadNoRunInFull checks the tables of runs take each run's
// steps from the light query, never a run's stored input and output.
func TestRunListsReadNoRunInFull(t *testing.T) {
	h := &fakeHistory{runs: everyStatus()}
	files := []File{{Path: "/data/workflows/w.yaml", Workflow: &workflow.Workflow{Slug: "w", Name: "Dub"}, Active: true}}
	srv := httptest.NewServer(New(Options{History: h, Workflows: fakeWorkflows{files}, Runner: noRunner{}, Redactor: secrets.NewRedactor(secrets.Map{})}))
	defer srv.Close()
	for _, path := range []string{"/", "/runs", "/workflows/w"} {
		resp, page := fetch(t, srv.URL+path)
		if resp.StatusCode != http.StatusOK || !strings.Contains(page, "w") {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
	if n := h.gets.Load(); n != 0 {
		t.Errorf("the lists read %d runs in full", n)
	}
}
