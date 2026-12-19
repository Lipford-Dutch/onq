package cli

import (
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/web"
)

// webData is a data folder with one webhook workflow, hi.
func webData(t *testing.T) string {
	t.Helper()
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	hook := "name: Say hi\non:\n  webhook:\n    path: /hooks/hi\n    secret: hook_token\nsteps:\n  - name: say\n    command:\n      argv: [echo, \"${trigger.body.word}\"]\n"
	os.WriteFile(filepath.Join(data, "workflows", "hi.yaml"), []byte(hook), 0o644)
	return data
}

// browser is an HTTP client with cookies that does not follow redirects.
func browser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func get(t *testing.T, c *http.Client, u string) (*http.Response, string) {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// postForm posts a form as a same-origin browser does.
func postForm(t *testing.T, c *http.Client, base, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", base)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var formToken = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// waitFor polls f for up to ten seconds.
func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestServeWebUI checks the UI under serve: pages, a webhook run's page, the
// form checks, and firing by hand through serve's runner.
func TestServeWebUI(t *testing.T) {
	skipWithoutShell(t)
	data := webData(t)
	base, logs, _ := startServe(t, data, fixtureSecrets)
	c := browser()

	resp, body := get(t, c, base+"/")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Security-Policy") != web.CSP || !strings.Contains(body, "Say hi") {
		t.Fatalf("/: %d %q", resp.StatusCode, resp.Header.Get("Content-Security-Policy"))
	}
	if strings.Contains(body, "Log out") {
		t.Error("loopback serve shows a log out button")
	}

	req, _ := http.NewRequest("POST", base+"/hooks/hi", strings.NewReader(`{"word":"hello"}`))
	req.Header.Set("X-OnQ-Secret", fixtureSecrets["ONQ_SECRET_HOOK_TOKEN"])
	req.Header.Set("Content-Type", "application/json")
	hr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	hb, _ := io.ReadAll(hr.Body)
	hr.Body.Close()
	id := regexp.MustCompile(`"run_id":(\d+)`).FindStringSubmatch(string(hb))
	if hr.StatusCode != 202 || id == nil {
		t.Fatalf("webhook: %d %s", hr.StatusCode, hb)
	}
	var last string
	defer func() {
		if t.Failed() {
			t.Log(last)
		}
	}()
	waitFor(t, "the webhook run to finish", func() bool {
		_, last = get(t, c, base+"/runs/"+id[1])
		return strings.Contains(last, `status--ok">`)
	})

	// The form checks: no token is refused, and nothing runs.
	resp, _ = postForm(t, c, base, "/runs/"+id[1]+"/rerun", url.Values{})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("rerun without a token: %d", resp.StatusCode)
	}

	// Firing by hand goes through serve's runner: it is logged as fired.
	_, page := get(t, c, base+"/workflows/hi")
	tok := formToken.FindStringSubmatch(page)
	if tok == nil {
		t.Fatal("no form token")
	}
	resp, body = postForm(t, c, base, "/workflows/hi/run", url.Values{"csrf": {tok[1]}, "payload": {`{"body":{"word":"by hand"}}`}})
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/runs/") {
		t.Fatalf("fire: %d %s", resp.StatusCode, body)
	}
	runID := strings.TrimPrefix(loc, "/runs/")
	waitFor(t, "the manual run to finish", func() bool {
		_, body := get(t, c, base+loc)
		return strings.Contains(body, `status--ok">`) && strings.Contains(body, "by hand")
	})
	if !strings.Contains(logs.String(), "event=fired workflow=hi trigger=manual run="+runID) {
		t.Errorf("the manual run did not go through serve's runner:\n%s", logs)
	}
	// A re-run too, and it records the run it re-ran.
	resp, _ = postForm(t, c, base, loc+"/rerun", url.Values{"csrf": {tok[1]}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("rerun: %d", resp.StatusCode)
	}
	rerun := resp.Header.Get("Location")
	waitFor(t, "the re-run to finish", func() bool {
		_, body := get(t, c, base+rerun)
		return strings.Contains(body, `status--ok">`) && strings.Contains(body, "rerun of")
	})
}

// TestServeBeyondLoopback checks the access rule: no password, no start;
// with one, every page wants a login and /healthz and /hooks/ do not.
func TestServeBeyondLoopback(t *testing.T) {
	skipWithoutShell(t)
	data := webData(t)
	logs := &lockedBuffer{}
	c := &Context{Args: []string{"--listen", "0.0.0.0:0"}, DataFlag: data, Env: testEnv(fixtureSecrets, logs)}
	if code := c.serve(make(chan os.Signal)); code != exit.Error ||
		!strings.Contains(logs.String(), "needs a password") || !strings.Contains(logs.String(), "onq secrets set web_password") {
		t.Fatalf("serve beyond loopback without a password: exit %d\n%s", code, logs)
	}

	const password = "correct-horse-battery"
	env := map[string]string{"ONQ_SECRET_WEB_PASSWORD": password}
	for k, v := range fixtureSecrets {
		env[k] = v
	}
	base, _, _ := startServeOn(t, data, env, "0.0.0.0:0")
	b := browser()
	for _, p := range []string{"/", "/runs", "/runs/1", "/workflows/hi", "/settings"} {
		resp, _ := get(t, b, base+p)
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
			t.Errorf("%s: %d %s, want a redirect to the login", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if resp, _ := get(t, b, base+"/healthz"); resp.StatusCode != 200 {
		t.Errorf("/healthz: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest("POST", base+"/hooks/hi", strings.NewReader(`{"word":"x"}`))
	req.Header.Set("X-OnQ-Secret", fixtureSecrets["ONQ_SECRET_HOOK_TOKEN"])
	req.Header.Set("Content-Type", "application/json")
	hr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	hr.Body.Close()
	if hr.StatusCode != 202 {
		t.Errorf("/hooks/hi: %d", hr.StatusCode)
	}

	_, page := get(t, b, base+"/login")
	tok := formToken.FindStringSubmatch(page)
	if tok == nil || !strings.Contains(page, `type="password"`) || strings.Contains(page, data) {
		t.Fatalf("login page: %s", page)
	}
	resp, _ := postForm(t, b, base, "/login", url.Values{"csrf": {tok[1]}, "password": {"wrong"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong password: %d", resp.StatusCode)
	}
	resp, _ = postForm(t, b, base, "/login", url.Values{"csrf": {tok[1]}, "password": {password}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("right password: %d", resp.StatusCode)
	}
	resp, body := get(t, b, base+"/")
	if resp.StatusCode != 200 || !strings.Contains(body, "Say hi") || !strings.Contains(body, "Log out") {
		t.Errorf("after the login: %d", resp.StatusCode)
	}
}

// TestWebAccess is the rule for who may open the web UI, for every case.
func TestWebAccess(t *testing.T) {
	loop := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8377}
	loop6 := &net.TCPAddr{IP: net.IPv6loopback, Port: 8377}
	beyond := &net.TCPAddr{IP: net.IPv4zero, Port: 8377}
	cases := []struct {
		name     string
		addr     net.Addr
		password string
		proxy    bool
		accounts int
		mode     string
		problem  string // a substring
	}{
		{"loopback, no password", loop, "", false, 0, "open-loopback", ""},
		{"loopback v6, no password", loop6, "", false, 0, "open-loopback", ""},
		{"loopback with a password", loop, "pw", false, 0, "password", ""},
		{"loopback with a password and a proxy", loop, "pw", true, 0, "password", ""},
		{"beyond with a password", beyond, "pw", false, 0, "password", ""},
		{"beyond with a password and a proxy", beyond, "pw", true, 0, "password", ""},
		{"beyond, no password", beyond, "", false, 0, "", "beyond this machine"},
		{"loopback, trust_proxy, no password", loop, "", true, 0, "", "trust_proxy is set"},
		{"beyond, trust_proxy, no password", beyond, "", true, 0, "", "beyond this machine"},
		// Once there is an account, it is the login everywhere, password or not.
		{"loopback, an account", loop, "", false, 1, "accounts", ""},
		{"loopback v6, an account", loop6, "", false, 1, "accounts", ""},
		{"loopback, an account and a password", loop, "pw", false, 2, "accounts", ""},
		{"loopback, an account and a proxy", loop, "", true, 1, "accounts", ""},
		{"loopback, an account, a password and a proxy", loop, "pw", true, 1, "accounts", ""},
		{"beyond, an account", beyond, "", false, 1, "accounts", ""},
		{"beyond, an account and a password", beyond, "pw", false, 1, "accounts", ""},
		{"beyond, an account and a proxy", beyond, "", true, 1, "accounts", ""},
		{"beyond, an account, a password and a proxy", beyond, "pw", true, 1, "accounts", ""},
	}
	for _, c := range cases {
		mode, problem := webAccess(c.addr, c.password, c.proxy, c.accounts, false)
		if mode != c.mode || (c.problem == "") != (problem == "") || !strings.Contains(problem, c.problem) {
			t.Errorf("%s: mode %q problem %q, want %q and %q", c.name, mode, problem, c.mode, c.problem)
		}
		if problem != "" && !strings.Contains(problem, "onq secrets set web_password") {
			t.Errorf("%s: the message does not say how to set a password: %s", c.name, problem)
		}
		if problem != "" && !strings.Contains(problem, "onq users add") {
			t.Errorf("%s: the message does not say how to add an account: %s", c.name, problem)
		}
	}
	// Once accounts were enabled, emptying users.yaml never brings back web_password or open-loopback.
	for _, c := range []struct {
		name     string
		addr     net.Addr
		password string
		proxy    bool
	}{
		{"retired, loopback, no password", loop, "", false},
		{"retired, loopback, password", loop, "pw", false},
		{"retired, beyond, password", beyond, "pw", false},
		{"retired, beyond, no password", beyond, "", true},
	} {
		mode, problem := webAccess(c.addr, c.password, c.proxy, 0, true)
		if mode != webAccounts || problem != "" {
			t.Errorf("%s: mode %q problem %q, want %q and empty", c.name, mode, problem, webAccounts)
		}
	}
}

// TestServeLoopbackModes starts serve on loopback in each mode: open with no
// password, behind the login with one, and not at all with trust_proxy and no
// password. /healthz and /hooks/ answer in every mode that starts.
func TestServeLoopbackModes(t *testing.T) {
	skipWithoutShell(t)
	data := webData(t)
	hook := func(base string) int {
		req, _ := http.NewRequest("POST", base+"/hooks/hi", strings.NewReader(`{"word":"x"}`))
		req.Header.Set("X-OnQ-Secret", fixtureSecrets["ONQ_SECRET_HOOK_TOKEN"])
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	env := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range fixtureSecrets {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}

	// No password on loopback: open, and the log says so.
	base, logs, stop := startServe(t, data, env())
	if resp, _ := get(t, browser(), base+"/"); resp.StatusCode != 200 {
		t.Errorf("loopback without a password: %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(logs.String(), "web=open-loopback") || hook(base) != 202 {
		t.Errorf("open mode: hook %d\n%s", hook(base), logs)
	}
	stop()

	// A password on loopback: every page wants the login.
	base, logs, stop = startServe(t, data, env("ONQ_SECRET_WEB_PASSWORD", "correct-horse-battery"))
	for _, p := range []string{"/", "/runs", "/runs/1", "/workflows/hi", "/settings"} {
		resp, _ := get(t, browser(), base+p)
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
			t.Errorf("%s on loopback with a password: %d %s, want a redirect to the login", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if resp, _ := get(t, browser(), base+"/healthz"); resp.StatusCode != 200 {
		t.Errorf("/healthz: %d", resp.StatusCode)
	}
	if !strings.Contains(logs.String(), "web=password") || hook(base) != 202 {
		t.Errorf("password mode: hook %d\n%s", hook(base), logs)
	}

	stop()

	// trust_proxy without a password does not start.
	os.WriteFile(filepath.Join(data, "config.yaml"), []byte("trust_proxy: true\n"), 0o644)
	errs := &lockedBuffer{}
	c := &Context{Args: []string{"--listen", "127.0.0.1:0"}, DataFlag: data, Env: testEnv(env(), errs)}
	if code := c.serve(make(chan os.Signal)); code != exit.Error || !strings.Contains(errs.String(), "trust_proxy") ||
		!strings.Contains(errs.String(), "onq secrets set web_password") {
		t.Errorf("trust_proxy without a password: exit %d\n%s", code, errs)
	}
}

// TestServeAccounts adds accounts with onq users while serve runs: serve
// applies them at once, a viewer is refused a fire, an editor fires, and
// the run records who fired it. A bad edit of users.yaml is logged and the
// accounts before it stay. Nothing logged holds a password or a hash.
func TestServeAccounts(t *testing.T) {
	skipWithoutShell(t)
	data := webData(t)
	// An account before start lets serve start beyond loopback with no password.
	if code, _, e := usersRun(t, data, pwAdmin+"\n", nil, "add", "keith"); code != exit.OK {
		t.Fatalf("add keith: %s", e)
	}
	base, logs, stop := startServeOn(t, data, fixtureSecrets, "0.0.0.0:0")
	if !strings.Contains(logs.String(), "web=accounts") {
		t.Errorf("the log does not name the access mode:\n%s", logs)
	}
	for _, args := range [][]string{{"add", "vi", "--role", "viewer"}, {"add", "ed", "--role", "editor"}} {
		if code, _, e := usersRun(t, data, pwViewer+"\n", nil, args...); code != exit.OK {
			t.Fatalf("%v: %s", args, e)
		}
	}
	logIn := func(name string) *http.Client {
		c := browser()
		_, page := get(t, c, base+"/login")
		tok := formToken.FindStringSubmatch(page)
		if tok == nil || !strings.Contains(page, `name="name"`) {
			t.Fatalf("login page: %s", page)
		}
		resp, _ := postForm(t, c, base, "/login", url.Values{"csrf": {tok[1]}, "name": {name}, "password": {pwViewer}})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("log in as %s: %d", name, resp.StatusCode)
		}
		return c
	}
	fire := func(c *http.Client) *http.Response {
		_, page := get(t, c, base+"/runs")
		tok := formToken.FindStringSubmatch(page)
		resp, _ := postForm(t, c, base, "/workflows/hi/run", url.Values{"csrf": {tok[1]}, "payload": {`{"body":{"word":"x"}}`}})
		return resp
	}
	if resp := fire(logIn("vi")); resp.StatusCode != http.StatusForbidden {
		t.Errorf("viewer fire: %d", resp.StatusCode)
	}
	resp := fire(logIn("ed"))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("editor fire: %d", resp.StatusCode)
	}
	id := strings.TrimPrefix(resp.Header.Get("Location"), "/runs/")
	waitFor(t, "the run to be stored", func() bool {
		_, o, _ := runEnv(t, map[string]string{"ONQ_DATA": data}, "show", id, "--json")
		return strings.Contains(o, `"fired_by":"ed"`)
	})
	_, o, _ := runEnv(t, map[string]string{"ONQ_DATA": data, "TZ": "UTC"}, "show", id)
	if !strings.Contains(o, "trigger  manual, by ed") {
		t.Errorf("show does not say who fired it:\n%s", o)
	}
	// A broken edit is logged; the accounts before it still log in.
	os.WriteFile(filepath.Join(data, "users.yaml"), []byte("users: [\n"), 0o600)
	logIn("ed")
	if !strings.Contains(logs.String(), "event=users-invalid") {
		t.Errorf("a broken users.yaml was not logged:\n%s", logs)
	}
	stop()
	for _, s := range []string{pwAdmin, pwViewer, "pbkdf2"} {
		if strings.Contains(logs.String(), s) {
			t.Errorf("%q is in the serve log", s)
		}
	}
}

func TestServeSecretChangesStayPrivate(t *testing.T) {
	data := webData(t)
	base, logs, _ := startServe(t, data, fixtureSecrets)
	c := browser()
	_, page := get(t, c, base+"/settings")
	token := formToken.FindStringSubmatch(page)
	if len(token) != 2 {
		t.Fatal("missing settings form")
	}
	const first, second = "planted-secret-001", "planted-secret-002"
	for _, value := range []string{first, second, ""} {
		action := "set"
		if value == "" {
			action = "delete"
		}
		resp, body := postForm(t, c, base, "/settings/secrets", url.Values{"csrf": {token[1]}, "action": {action}, "name": {"rotating_key"}, "value": {value}})
		if resp.StatusCode != 303 {
			t.Fatal(resp.StatusCode)
		}
		for _, path := range []string{"/settings", "/api/v1/secrets"} {
			resp, page := get(t, c, base+path)
			if resp.StatusCode != 200 || strings.Contains(page, "rotating_key") != (value != "") {
				t.Fatalf("%s: %d or stale names", path, resp.StatusCode)
			}
			for _, secret := range []string{first, second} {
				if strings.Contains(body+page+logs.String(), secret) {
					t.Fatal("secret disclosed")
				}
			}
		}
	}
}
