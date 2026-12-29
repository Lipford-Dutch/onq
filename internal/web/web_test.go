package web

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/mcp/mcpfake"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// fixtureSecrets are the secrets the valid fixtures use, as in internal/cli.
var fixtureSecrets = secrets.Map{
	"chat_webhook": "https://chat.example.com/hook",
	"api_token":    "token-for-tests-7f3a",
	"hook_token":   "hook-token-for-tests",
}

// testClock starts at a fixed time, moves 10ms per read and does not
// really wait, so retries cost no time.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(10 * time.Millisecond)
	return c.t
}

func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return ctx.Err()
}

func skipWithoutShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fixtures use sh")
	}
}

// site is a UI over a scratch data folder, served on a free loopback port.
type site struct {
	*httptest.Server
	folder *Folder
	client *http.Client
}

// newSite copies the valid fixtures (and any extra files) into a data
// folder and serves the UI over it.
func newSite(t *testing.T, sec secrets.Map, extra map[string]string) *site {
	t.Helper()
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "workflows", "valid", "*.yaml"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(wfDir, filepath.Base(f)), b, 0o644)
	}
	for name, src := range extra {
		os.WriteFile(filepath.Join(wfDir, name), []byte(src), 0o644)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	folder := &Folder{DB: db, Data: dir, Secrets: sec, Clock: &testClock{t: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)}}
	srv := httptest.NewServer(New(Options{History: folder, Workflows: folder, Runner: folder, Redactor: secrets.NewRedactor(sec), Settings: Settings{SecretNames: sec.Names}}))
	t.Cleanup(func() {
		srv.Close()
		folder.Wait()
		db.Close()
	})
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &site{Server: srv, folder: folder, client: client}
}

// get fetches a path and returns the status and body.
func (s *site) get(t *testing.T, path string) (int, string, http.Header) {
	t.Helper()
	resp, err := s.client.Get(s.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, plain(string(b)), resp.Header
}

var svgRE = regexp.MustCompile(`(?s)<svg .*?</svg>`)

// plain drops the inline icons, so a test can look for the words around them.
func plain(html string) string { return svgRE.ReplaceAllString(html, "") }

var tokenRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// token loads a page with a form and returns the form's token.
func (s *site) token(t *testing.T, path string) string {
	t.Helper()
	_, body, _ := s.get(t, path)
	m := tokenRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("%s has no form token", path)
	}
	return m[1]
}

// post sends a form as a same-origin browser does and returns the status,
// the Location header and the body.
func (s *site) post(t *testing.T, path string, form url.Values, hdr map[string]string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, s.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Origin", s.URL)
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// fire starts a run of slug with payload through the form and returns the
// new run's path.
func (s *site) fire(t *testing.T, slug, payload string) string {
	t.Helper()
	tok := s.token(t, "/workflows/"+slug)
	code, loc, body := s.post(t, "/workflows/"+slug+"/run", url.Values{"csrf": {tok}, "payload": {payload}}, nil)
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/runs/") {
		t.Fatalf("fire %s: %d %q\n%s", slug, code, loc, body)
	}
	s.folder.Wait()
	return loc
}

func TestPages(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{
		"broken.yaml": "name: Broken\non: {webhook: {path: /hooks/b}}\nsteps:\n  - name: post\n    http: {url: \"${secrets.chat}\"}\n",
	})
	s.fire(t, "retry-fails", "{}")                                   // run 1: failed after three attempts
	s.fire(t, "early-stop", `{"body":{"kind":"lead","name":"Ada"}}`) // run 2: ok
	s.fire(t, "early-stop", "{}")                                    // run 3: skipped

	cases := []struct {
		path string
		code int
		want []string
	}{
		{"/", 200, []string{
			"<h1>Workflows</h1>", `href="/workflows/retry-fails"`, "schedule 0 7 * * * (Europe/London)", "webhook /hooks/contact",
			"poll https://api.example.com/issues every ", `<span class="status status--skipped">skipped</span>`, "no runs yet",
			`<div class="problem" role="alert"><div class="problem__body"><p>invalid: <code>onq validate</code> says</p>`, `broken.yaml: step &#34;post&#34;: http.url: secret &#34;chat&#34; is not defined`,
			`href="/workflows/early-stop"`,
		}},
		{"/workflows/retry-fails", 200, []string{
			"A step that keeps failing", `action="/workflows/retry-fails/run"`, `<textarea id="payload" name="payload"`,
			`<button class="button button--primary" type="submit">Run retry-fails</button>`, `href="/runs/1"`, "The file",
		}},
		{"/workflows/broken", 200, []string{"invalid", "is not defined"}},
		{"/workflows/nope", 404, []string{"There is no workflow &#34;nope&#34;"}},
		{"/runs", 200, []string{"<h1>Runs</h1>", `href="/runs/3"`, `href="/runs/1"`, `href="/runs?status=failed">Failed</a>`}},
		{"/runs?status=failed", 200, []string{`href="/runs/1"`, `href="/runs?status=failed" aria-current="page">Failed</a>`, `href="/runs">Clear</a>`}},
		{"/runs?workflow=early-stop", 200, []string{`href="/runs/2"`, `href="/runs/3"`, `<option value="early-stop" selected>`, `href="/runs?status=failed&amp;workflow=early-stop"`}},
		{"/runs?workflow=early-stop&status=ok", 200, []string{`href="/runs/2"`, `href="/runs?status=ok&amp;workflow=early-stop" aria-current="page">OK</a>`}},
		{"/runs?status=done", 400, []string{"is not a run status"}},
		{"/runs?before=x", 400, []string{"is not a run id"}},
		{"/runs/1", 200, []string{
			`<h1>Run 1</h1><span class="status status--failed">failed</span>`, `<button class="button button--primary" type="submit" name="from_step" value="flaky">`, `Re-run from flaky</button>`, `<button class="button" type="submit" name="all" value="true">`, `Re-run all steps</button>`,
			`<time datetime="2026-11-30T09:00:00Z">`, "attempt 3 of 3", "Earlier attempts", "attempt 1 of 3",
			"exit code 1: still down", `<li class="chain__step chain__step--trigger"><span class="chain__marker" role="img" aria-label="trigger: manual">`,
			`aria-label="flaky: failed"`, `aria-label="never: not reached"`, `<span class="step__name">never</span>`, "not reached",
		}},
		{"/runs/2", 200, []string{`<span class="status status--ok">ok</span>`, "Hello Ada", "Input", "Output"}},
		{"/runs/3", 200, []string{`<span class="status status--skipped">skipped</span>`, "stopped the run: not a lead", `<span class="step__name">greet</span>`, "not reached"}},
		{"/runs/99", 404, []string{"There is no run 99."}},
		{"/runs/abc", 404, []string{"is not a run id"}},
		{"/nope", 404, []string{"There is no page at /nope."}},
	}
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			code, body, hdr := s.get(t, c.path)
			if code != c.code {
				t.Errorf("status %d, want %d\n%s", code, c.code, body)
			}
			if !strings.Contains(hdr.Get("Content-Type"), "text/html") || !strings.Contains(body, `<header class="app-header">`) {
				t.Errorf("not a page in the layout: %s", hdr.Get("Content-Type"))
			}
			for _, w := range c.want {
				if !strings.Contains(body, w) {
					t.Errorf("lacks %q", w)
				}
			}
		})
	}
	// The runs filter leaves out what it does not pick.
	if _, body, _ := s.get(t, "/runs?status=failed"); strings.Contains(body, `href="/runs/2"`) {
		t.Error("the failed filter shows an ok run")
	}
	if _, body, _ := s.get(t, "/runs/2"); strings.Contains(body, "not reached") || strings.Contains(body, `http-equiv="refresh"`) {
		t.Error("an ok run shows unreached steps or reloads")
	}
}

func TestFireAndRerun(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{
		"broken.yaml": "name: Broken\non: {webhook: {path: /hooks/b}}\nsteps:\n  - name: post\n    http: {url: \"${secrets.chat}\"}\n",
	})
	run := s.fire(t, "early-stop", `{"body": {"kind": "lead", "name": "Grace"}}`)
	if run != "/runs/1" {
		t.Fatalf("first run is %s", run)
	}
	_, body, _ := s.get(t, run)
	for _, w := range []string{`<span class="status status--ok">ok</span>`, `<span class="k">&#34;name&#34;</span>: <span class="s">&#34;Grace&#34;</span>`, "Hello Grace"} {
		if !strings.Contains(body, w) {
			t.Errorf("run page lacks %q", w)
		}
	}

	t.Run("empty payload is {}", func(t *testing.T) {
		loc := s.fire(t, "early-stop", "  ")
		_, body, _ := s.get(t, loc)
		if !strings.Contains(body, `<pre tabindex="0">{}</pre>`) {
			t.Error("payload is not {}")
		}
	})

	t.Run("bad payload", func(t *testing.T) {
		tok := s.token(t, "/workflows/early-stop")
		code, _, body := s.post(t, "/workflows/early-stop/run", url.Values{"csrf": {tok}, "payload": {`{"body": 1`}}, nil)
		if code != http.StatusBadRequest {
			t.Errorf("status %d", code)
		}
		for _, w := range []string{"The payload is not valid JSON", `aria-invalid="true"`, `{&#34;body&#34;: 1</textarea>`} {
			if !strings.Contains(body, w) {
				t.Errorf("lacks %q", w)
			}
		}
	})

	t.Run("invalid workflow", func(t *testing.T) {
		tok := s.token(t, "/workflows/early-stop")
		code, _, body := s.post(t, "/workflows/broken/run", url.Values{"csrf": {tok}, "payload": {"{}"}}, nil)
		if code != http.StatusConflict || !strings.Contains(body, "does not validate") || !strings.Contains(body, "is not defined") {
			t.Errorf("status %d\n%s", code, body)
		}
	})

	t.Run("unknown workflow", func(t *testing.T) {
		tok := s.token(t, "/workflows/early-stop")
		for _, slug := range []string{"nope", "..%2Fsecrets"} {
			code, _, _ := s.post(t, "/workflows/"+slug+"/run", url.Values{"csrf": {tok}, "payload": {"{}"}}, nil)
			if code != http.StatusNotFound {
				t.Errorf("%s: status %d", slug, code)
			}
		}
	})

	t.Run("rerun", func(t *testing.T) {
		tok := s.token(t, run)
		code, loc, body := s.post(t, run+"/rerun", url.Values{"csrf": {tok}}, nil)
		if code != http.StatusSeeOther || loc != "/runs/3" {
			t.Fatalf("rerun: %d %q\n%s", code, loc, body)
		}
		s.folder.Wait()
		_, body, _ = s.get(t, loc)
		for _, w := range []string{`rerun of <a href="/runs/1">run 1</a>`, "Hello Grace"} {
			if !strings.Contains(body, w) {
				t.Errorf("rerun page lacks %q", w)
			}
		}
	})

	t.Run("rerun unknown", func(t *testing.T) {
		tok := s.token(t, run)
		for _, p := range []string{"/runs/99/rerun", "/runs/abc/rerun"} {
			if code, _, _ := s.post(t, p, url.Values{"csrf": {tok}}, nil); code != http.StatusNotFound {
				t.Errorf("%s: status %d", p, code)
			}
		}
	})

	t.Run("rerun is POST only", func(t *testing.T) {
		if code, _, _ := s.get(t, run+"/rerun"); code != http.StatusMethodNotAllowed && code != http.StatusNotFound {
			t.Errorf("GET rerun: %d", code)
		}
	})
}

func TestCSRF(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, nil)
	s.fire(t, "early-stop", "{}")
	tok := s.token(t, "/runs/1")
	cases := []struct {
		name string
		form url.Values
		hdr  map[string]string
		code int
	}{
		{"no token", url.Values{}, nil, http.StatusForbidden},
		{"wrong token", url.Values{"csrf": {strings.Repeat("x", 43)}}, nil, http.StatusForbidden},
		{"cross-site fetch", url.Values{"csrf": {tok}}, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"other origin", url.Values{"csrf": {tok}}, map[string]string{"Sec-Fetch-Site": "", "Origin": "http://evil.example"}, http.StatusForbidden},
		{"same origin with token", url.Values{"csrf": {tok}}, nil, http.StatusSeeOther},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, _, body := s.post(t, "/runs/1/rerun", c.form, c.hdr)
			s.folder.Wait()
			if code != c.code {
				t.Errorf("status %d, want %d\n%s", code, c.code, body)
			}
			if c.code == http.StatusForbidden && !strings.Contains(body, "did not act on it") {
				t.Errorf("refusal does not say why:\n%s", body)
			}
		})
	}
	runs, _ := s.folder.List(store.Filter{})
	if len(runs) != 2 {
		t.Errorf("%d runs; only the accepted re-run should have started one", len(runs))
	}
	// The token cookie is not readable by script and not sent cross-site.
	resp, err := http.Get(s.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	c := resp.Cookies()
	if len(c) != 1 || c[0].Name != csrfCookie || !c[0].HttpOnly || c[0].SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie %+v", c)
	}
}

// TestFireMCP fires a workflow with an mcp step over a fake MCP server, as
// onq run does: the server comes from config.yaml.
func TestFireMCP(t *testing.T) {
	skipWithoutShell(t)
	fake := &mcpfake.Fake{}
	ts := httptest.NewServer(fake.Handler())
	defer ts.Close()
	wf := "name: Echo\non: {webhook: {path: /hooks/e}}\nsteps:\n  - name: say\n    mcp:\n      server: remote\n      tool: echo\n      arguments: {text: \"${trigger.word}\"}\n"
	s := newSite(t, fixtureSecrets, map[string]string{"echo.yaml": wf})
	if code, body, _ := s.get(t, "/workflows/echo"); code != 200 || !strings.Contains(body, "invalid") {
		t.Errorf("without config.yaml the workflow is not invalid: %d", code)
	}
	cfg := "mcp_servers:\n  remote:\n    url: " + ts.URL + "\n"
	if err := os.WriteFile(filepath.Join(s.folder.Data, "config.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	loc := s.fire(t, "echo", `{"word": "marco"}`)
	_, body, _ := s.get(t, loc)
	for _, w := range []string{`<h1>Run 1</h1><span class="status status--ok">ok</span>`, `<span class="step__kind">mcp</span>`, "marco"} {
		if !strings.Contains(body, w) {
			t.Errorf("run page lacks %q", w)
		}
	}
}

func TestPass2UX(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{
		"broken.yaml": "name: Broken\non: {webhook: {path: /hooks/b}}\nsteps:\n  - name: post\n    http: {url: \"${secrets.chat}\"}\n",
	})
	s.fire(t, "retry-fails", "{}")                                   // run 1: failed, empty payload
	s.fire(t, "early-stop", `{"body":{"kind":"lead","name":"Ada"}}`) // run 2: ok, non-empty payload
	s.fire(t, "early-stop", "{}")                                    // run 3: skipped via stop step

	// Workflows list: compact filename, summary counts, split trigger.
	_, wfList, _ := s.get(t, "/")
	for _, w := range []string{
		`<span class="page-heading__summary">`,
		`workflows · 1 failing`,
		`invalid</span>`,
		`<span class="trigger__kind">schedule</span>`,
		`<span class="trigger__detail data trigger__detail--whole">0 7 * * * (Europe/London)</span>`,
	} {
		if !strings.Contains(wfList, w) {
			t.Errorf("/ lacks %q", w)
		}
	}

	// Workflow detail: 2-column grid, step summary & if condition, no redundant Workflow column.
	_, wfDetail, _ := s.get(t, "/workflows/early-stop")
	for _, w := range []string{
		`class="workflow-grid"`,
		`class="step__cond data"`,
		`class="step__summary data"`,
		`not a lead`,
		`>#2</a>`,
	} {
		if !strings.Contains(wfDetail, w) {
			t.Errorf("/workflows/early-stop lacks %q", w)
		}
	}
	if strings.Contains(wfDetail, `<th scope="col">Workflow</th>`) {
		t.Error("/workflows/early-stop repeats Workflow column in Recent runs")
	}

	// Runs list: skipped run's stop step uses skipped marker (not ok) and IDs have # prefix.
	_, runsSkipped, _ := s.get(t, "/runs?status=skipped")
	for _, w := range []string{
		`>#3</a>`,
		`chain__step--skipped`,
		`href="/runs">Clear</a>`,
	} {
		if !strings.Contains(runsSkipped, w) {
			t.Errorf("/runs?status=skipped lacks %q", w)
		}
	}
	if strings.Contains(runsSkipped, `chain__step--ok`) {
		t.Error("skipped run's stop step still shows green ok dot")
	}

	// Run detail (failed + empty payload): clickable chain, auto-open output, collapsed empty trigger payload.
	_, run1, _ := s.get(t, "/runs/1")
	for _, w := range []string{
		`href="#step-flaky"`,
		`id="step-flaky"`,
		`href="#step-never"`,
		`id="step-never"`,
		`<details open>`,
		`Trigger payload (empty)`,
	} {
		if !strings.Contains(run1, w) {
			t.Errorf("/runs/1 lacks %q", w)
		}
	}

	// Run detail (ok + non-empty payload): trigger payload shown expanded, output not auto-opened.
	_, run2, _ := s.get(t, "/runs/2")
	if !strings.Contains(run2, `<h2>Trigger</h2>`) {
		t.Error("/runs/2 does not show expanded Trigger section for non-empty payload")
	}
	if strings.Contains(run2, `<details open>`) {
		t.Error("/runs/2 auto-opened details on an ok run")
	}

	// Error page: recovery buttons.
	_, errPage, _ := s.get(t, "/nope")
	for _, w := range []string{`Back to workflows</a>`, `View runs</a>`} {
		if !strings.Contains(errPage, w) {
			t.Errorf("/nope lacks %q", w)
		}
	}
}

// The form token's cookie is Lax, as the session's is: with Strict, a link
// from another site arrived without it, so the page set a new one and every
// form already open in another tab was refused.
func TestCSRFCookieIsLax(t *testing.T) {
	s := newSite(t, fixtureSecrets, nil)
	resp, err := s.client.Get(s.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == csrfCookie {
			if c.SameSite != http.SameSiteLaxMode || !c.HttpOnly {
				t.Errorf("cookie %s, want HttpOnly and SameSite=Lax", c)
			}
			return
		}
	}
	t.Error("no form token cookie")
}

func TestResumeForm(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{"resume.yaml": `name: Resume
on: {webhook: {path: /hooks/resume}}
steps:
  - name: first
    command: {argv: [printf, paid]}
  - name: finish
    command: {argv: [test, "${steps.first.stdout}-${trigger.mode}", "=", paid-good]}
`})
	path := s.fire(t, "resume", `{"mode":"bad"}`)
	_, page, _ := s.get(t, path)
	if !strings.Contains(page, "Re-run from finish") || !strings.Contains(page, `name="from_step" value="finish"`) {
		t.Fatal("missing resume action")
	}
	form := url.Values{"from_step": {"finish"}, "payload": {`{"mode":"good"}`}}
	if code, _, _ := s.post(t, path+"/rerun", form, nil); code != 403 {
		t.Fatalf("no CSRF: %d", code)
	}
	form.Set("csrf", s.token(t, path))
	code, loc, body := s.post(t, path+"/rerun", form, nil)
	if code != 303 || loc != "/runs/2" {
		t.Fatalf("%d %s %s", code, loc, body)
	}
	s.folder.Wait()
	run, err := s.folder.DB.Get(2)
	if err != nil || run.Status != "ok" || run.RerunOf != 1 || run.Steps[0].Status != "reused" {
		t.Fatalf("%+v %v", run, err)
	}
	_, page, _ = s.get(t, loc)
	if !strings.Contains(page, "status--reused") {
		t.Fatal("missing reused status")
	}
}
