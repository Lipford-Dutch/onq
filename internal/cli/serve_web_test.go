package cli

import (
	"io"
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
	for _, p := range []string{"/", "/runs", "/runs/1", "/workflows/hi"} {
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
