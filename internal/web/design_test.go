package web

import (
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// fakeHistory holds runs in memory, unredacted, so a test can show the
// pages redact on their own.
type fakeHistory struct {
	runs []store.Run
	gets atomic.Int32 // how many runs were read in full
}

func (h *fakeHistory) List(f store.Filter) ([]store.Run, error) {
	var got []store.Run
	for i := len(h.runs) - 1; i >= 0; i-- {
		r := h.runs[i]
		if (f.Workflow == "" || r.Workflow == f.Workflow) && (f.Status == "" || r.Status == f.Status) && (f.Before == 0 || r.ID < f.Before) {
			got = append(got, r)
		}
		if f.Limit > 0 && len(got) == f.Limit {
			break
		}
	}
	return got, nil
}

func (h *fakeHistory) Chain(id int64) ([]store.StepStatus, error) {
	var chain []store.StepStatus
	for _, r := range h.runs {
		if r.ID != id {
			continue
		}
		for _, a := range r.Steps {
			if n := len(chain); n > 0 && chain[n-1].Name == a.Name && a.Attempt > 1 {
				chain[n-1] = store.StepStatus{Name: a.Name, Kind: a.Kind, Status: a.Status}
			} else {
				chain = append(chain, store.StepStatus{Name: a.Name, Kind: a.Kind, Status: a.Status})
			}
		}
	}
	return chain, nil
}

func (h *fakeHistory) Get(id int64) (*store.Run, error) {
	h.gets.Add(1)
	for _, r := range h.runs {
		if r.ID == id {
			return &r, nil
		}
	}
	return nil, store.ErrNotFound
}

type fakeWorkflows struct{ files []File }

func (w fakeWorkflows) Workflows() ([]File, error) { return w.files, nil }
func (w fakeWorkflows) Dir() string                { return "/data/workflows" }

type noRunner struct{}

func (noRunner) Start(string, any, store.Meta) (int64, error) { return 0, ErrNoWorkflow }

var t0 = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// fakeSite serves runs of every status from memory.
func fakeSite(t *testing.T, sec secrets.Map, runs []store.Run, files []File) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(New(Options{
		History: &fakeHistory{runs: runs}, Workflows: fakeWorkflows{files}, Runner: noRunner{},
		Redactor: secrets.NewRedactor(sec), Now: func() time.Time { return t0.Add(4 * time.Second) },
	}))
	t.Cleanup(srv.Close)
	return srv
}

func fetch(t *testing.T, u string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func everyStatus() []store.Run {
	var runs []store.Run
	for i, s := range []string{out.OK, out.Failed, out.Skipped, out.Running, out.Queued, out.Cancelled} {
		r := store.Run{ID: int64(i + 1), Workflow: "w", Trigger: "manual", Status: s, Started: t0, Payload: map[string]any{}}
		if s != out.Running && s != out.Queued {
			r.Finished = t0.Add(1500 * time.Millisecond)
		}
		runs = append(runs, r)
	}
	return runs
}

var pillRE = regexp.MustCompile(`<span class="status status--([a-z]*)">([^<]*)</span>`)

// TestStatusWords checks every pill shows its word, the class and the word
// agree, and the words are the CLI's.
func TestStatusWords(t *testing.T) {
	runs := everyStatus()
	srv := fakeSite(t, secrets.Map{}, runs, nil)
	check := func(path string) map[string]bool {
		t.Helper()
		_, body := fetch(t, srv.URL+path)
		body = plain(body)
		pills := pillRE.FindAllStringSubmatch(body, -1)
		if strings.Count(body, `class="status `) != len(pills) {
			t.Errorf("%s: a pill without its word", path)
		}
		seen := map[string]bool{}
		for _, m := range pills {
			if m[1] != m[2] {
				t.Errorf("%s: pill class %q shows %q", path, m[1], m[2])
			}
			seen[m[2]] = true
		}
		return seen
	}
	list := check("/runs")
	for _, run := range runs {
		detail := check(fmt.Sprintf("/runs/%d", run.ID))
		if !list[run.Status] || !detail[run.Status] {
			t.Errorf("missing %q pill: list %v, detail %v", run.Status, list, detail)
		}
	}
	if len(list) != len(runs) {
		t.Errorf("unexpected status words: %v", list)
	}
}

func TestRunningRun(t *testing.T) {
	srv := fakeSite(t, secrets.Map{}, everyStatus(), nil)
	_, body := fetch(t, srv.URL+"/runs/4")
	for _, w := range []string{`<meta http-equiv="refresh" content="5">`, "running for 4.00s"} {
		if !strings.Contains(body, w) {
			t.Errorf("running run page lacks %q", w)
		}
	}
	_, body = fetch(t, srv.URL+"/runs/1")
	if strings.Contains(body, "refresh") || !strings.Contains(body, "1.50s") {
		t.Errorf("a finished run reloads or lacks its duration")
	}
}

func TestRunsPaging(t *testing.T) {
	var runs []store.Run
	for i := 1; i <= 120; i++ {
		s := out.OK
		if i%2 == 0 {
			s = out.Failed
		}
		runs = append(runs, store.Run{ID: int64(i), Workflow: "w", Trigger: "manual", Status: s, Started: t0, Finished: t0, Payload: map[string]any{}})
	}
	srv := fakeSite(t, secrets.Map{}, runs, nil)
	linkRE := regexp.MustCompile(`<a href="([^"]*)">Older runs</a>`)
	ids := regexp.MustCompile(`href="/runs/(\d+)"`)
	path, pages, total := "/runs?status=failed", 0, 0
	for path != "" {
		_, body := fetch(t, srv.URL+strings.ReplaceAll(path, "&amp;", "&"))
		pages++
		for _, m := range ids.FindAllStringSubmatch(body, -1) {
			n, _ := strconv.Atoi(m[1])
			if n%2 != 0 {
				t.Errorf("page %d shows ok run %d under the failed filter", pages, n)
			}
			total++
		}
		if pages > 1 && !strings.Contains(body, "Newest runs") {
			t.Error("a later page has no way back to the newest")
		}
		path = ""
		if m := linkRE.FindStringSubmatch(body); m != nil {
			path = m[1]
		}
	}
	if pages != 2 || total != 60 {
		t.Errorf("%d pages, %d runs; want 2 and 60", pages, total)
	}
}

// TestNoOutsideRequests fetches every page and every static file, and
// fails if any URL in them points at another host, or a response lacks
// the security headers.
func TestNoOutsideRequests(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, nil)
	s.fire(t, "retry-fails", "{}")
	s.fire(t, "early-stop", "{}")
	attrRE := regexp.MustCompile(`(?i)\b(?:href|src|action|formaction|srcset|poster|data|content)\s*=\s*"([^"]*)"`)
	cssURLRE := regexp.MustCompile(`url\(\s*['"]?([^'")]*)`)
	pages := []string{"/", "/new", "/runs", "/runs/1", "/runs/2", "/runs/99", "/settings", "/nope", "/runs?status=bad"}
	for _, f := range []string{"command-fails", "early-stop", "retry-fails", "poll-skip", "schedule-command"} {
		pages = append(pages, "/workflows/"+f, "/workflows/"+f+"/edit", "/workflows/"+f+"/delete")
	}
	fs.WalkDir(staticFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			pages = append(pages, assetURL(p))
		}
		return err
	})
	var refs []string
	for _, p := range pages {
		resp, body := fetch(t, s.URL+p)
		h := resp.Header
		if h.Get("Content-Security-Policy") != CSP || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Referrer-Policy") == "" || h.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: security headers missing: %v", p, h)
		}
		for _, m := range attrRE.FindAllStringSubmatch(body, -1) {
			refs = append(refs, p+" "+m[1])
		}
		if strings.HasSuffix(p, ".css") {
			for _, m := range cssURLRE.FindAllStringSubmatch(body, -1) {
				refs = append(refs, p+" "+m[1])
			}
			if strings.Contains(body, "@import") {
				t.Errorf("%s imports another stylesheet", p)
			}
		}
		if strings.Contains(strings.ToLower(body), "<script") {
			t.Errorf("%s has a script", p)
		}
	}
	for _, ref := range refs {
		page, raw, _ := strings.Cut(ref, " ")
		if _, err := strconv.Atoi(raw); err == nil {
			continue // a meta refresh's seconds
		}
		if raw == config.DefaultDocsURL || raw == config.DefaultDocsURL+"FORMAT/" {
			continue // the Docs navigation and format links (open in a new tab, never fetched)
		}
		u, err := url.Parse(strings.ReplaceAll(raw, "&amp;", "&"))
		if err != nil || u.Scheme != "" || u.Host != "" || strings.HasPrefix(raw, "//") {
			t.Errorf("%s points outside: %q", page, raw)
		}
	}
	// Every static URL the pages and the stylesheet name is served.
	_, css := fetch(t, s.URL+assetURL("onq.css"))
	for _, m := range cssURLRE.FindAllStringSubmatch(css, -1) {
		if resp, _ := fetch(t, s.URL+assetURL(m[1])); resp.StatusCode != 200 {
			t.Errorf("%s: %d", m[1], resp.StatusCode)
		}
	}
}

func TestStatic(t *testing.T) {
	srv := fakeSite(t, secrets.Map{}, nil, nil)
	cases := []struct {
		path, ctype string
		code        int
	}{
		{assetURL("onq.css"), "text/css", 200},
		{assetURL("fonts/Geist-Variable.woff2"), "font/woff2", 200},
		{assetURL("fonts/GeistMono-Variable.woff2"), "font/woff2", 200},
		{assetURL("fonts/OFL.txt"), "text/plain", 200},
		{"/static/000000000000/onq.css", "", 404},
		{assetURL("nope.css"), "", 404},
		{assetURL("fonts/"), "", 404},
		{assetURL("../web.go"), "", 404},
	}
	for _, c := range cases {
		resp, _ := fetch(t, srv.URL+c.path)
		if resp.StatusCode != c.code {
			t.Errorf("%s: %d, want %d", c.path, resp.StatusCode, c.code)
			continue
		}
		if c.code == 200 && (!strings.HasPrefix(resp.Header.Get("Content-Type"), c.ctype) ||
			resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable") {
			t.Errorf("%s: %s, %s", c.path, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
		}
	}
	_, body := fetch(t, srv.URL+"/")
	if !strings.Contains(body, `href="`+assetURL("onq.css")+`"`) {
		t.Error("the page does not link the versioned stylesheet")
	}
}

// TestSecretNowhereInHTML is the M2 planted-secret test over the HTML of
// every page: a secret from the data folder's secrets, echoed by a command,
// sent in a URL, a header and a JSON body, and pasted into a payload.
func TestSecretNowhereInHTML(t *testing.T) {
	skipWithoutShell(t)
	const value = "file-secret-Q7v9x"
	sec := secrets.Map{"planted": value}
	for k, v := range fixtureSecrets {
		sec[k] = v
	}
	leak := `name: Leak
on: {webhook: {path: /hooks/leak}}
steps:
  - name: echo
    command:
      shell: echo "out $V"; echo "err $V" >&2
      env: {V: "${secrets.planted}"}
  - name: call
    timeout: 2s
    http:
      method: POST
      url: http://127.0.0.1:1/x?key=${secrets.planted}
      headers: {Authorization: "Bearer ${secrets.planted}"}
      json: {token: "${secrets.planted}"}
`
	careless := "name: Pasted " + value + "\non: {webhook: {path: /hooks/c}}\nsteps:\n  - name: s\n    stop: \"" + value + "\"\n"
	s := newSite(t, sec, map[string]string{"leak.yaml": leak, "careless.yaml": careless})
	s.fire(t, "leak", `{"note": "`+value+`"}`)
	s.fire(t, "careless", "{}")
	tok := s.token(t, "/workflows/leak")
	_, _, badForm := s.post(t, "/workflows/leak/run", url.Values{"csrf": {tok}, "payload": {`{"x": "` + value + `"`}}, nil)
	all := badForm
	for _, p := range []string{"/", "/runs", "/runs/1", "/runs/2", "/settings", "/workflows/leak", "/workflows/careless", "/runs?workflow=" + value, "/" + value} {
		_, body, _ := s.get(t, p)
		all += body
	}
	if strings.Contains(all, value) {
		t.Error("a page shows the secret")
	}
	if !strings.Contains(all, "•••• ${secrets.planted}") {
		t.Error("no redaction mark on any page")
	}
}

// TestPagesRedactOnTheirOwn feeds the pages history that was never
// redacted, and checks no page shows the secret anyway.
func TestPagesRedactOnTheirOwn(t *testing.T) {
	const value = "raw-secret-8d1e2f"
	sec := secrets.Map{"raw": value}
	run := store.Run{
		ID: 1, Workflow: "w", Trigger: "manual", Status: out.Failed, Started: t0, Finished: t0.Add(time.Second),
		Payload: map[string]any{"k": value, value: []any{value}}, Error: "step \"a\": " + value,
		Steps: []store.Attempt{
			{Name: "a", Kind: "command", Status: out.Failed, Attempt: 1, Attempts: 2, Input: map[string]any{"argv": []any{value}}, Output: map[string]any{"stdout": value}, Error: value},
			{Name: "a", Kind: "command", Status: out.Failed, Attempt: 2, Attempts: 2, Input: map[string]any{"argv": []any{value}}, Output: url.QueryEscape(value + "?"), Error: "x " + value},
		},
	}
	file := File{Path: "/data/workflows/w.yaml", Source: []byte("name: " + value), Workflow: &workflow.Workflow{Slug: "w", Name: value}, Active: true}
	bad := File{Path: "/data/workflows/v.yaml", Workflow: &workflow.Workflow{Slug: "v"}, Errors: []string{"v.yaml: " + value}}
	srv := fakeSite(t, sec, []store.Run{run}, []File{bad, file})
	var all strings.Builder
	for _, p := range []string{"/", "/runs", "/runs/1", "/workflows/w", "/workflows/v"} {
		_, body := fetch(t, srv.URL+p)
		all.WriteString(body)
	}
	if strings.Contains(all.String(), value) || strings.Contains(all.String(), url.QueryEscape(value)) {
		t.Error("a page shows the secret")
	}
	if n := strings.Count(all.String(), "•••• ${secrets.raw}"); n < 8 {
		t.Errorf("only %d redaction marks", n)
	}
}

// cssTokens reads the custom properties of the light :root block and both
// dark blocks (:root[data-theme="dark"] and the prefers-color-scheme media
// query), failing if the two dark copies differ.
func cssTokens(t *testing.T) (light, dark map[string]string) {
	t.Helper()
	b, err := fs.ReadFile(staticFS, "onq.css")
	if err != nil {
		t.Fatal(err)
	}
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(b), "")
	decl := regexp.MustCompile(`--([a-z0-9-]+)\s*:\s*([^;]+);`)
	block := func(s string) map[string]string {
		m := map[string]string{}
		for _, d := range decl.FindAllStringSubmatch(s, -1) {
			m[d[1]] = strings.TrimSpace(d[2])
		}
		return m
	}
	extract := func(re *regexp.Regexp, label string) map[string]string {
		m := re.FindStringSubmatch(css)
		if m == nil {
			t.Fatalf("onq.css lacks %s", label)
		}
		return block(m[1])
	}
	light = extract(regexp.MustCompile(`(?s):root\s*\{([^}]*)\}`), ":root light block")
	darkAttr := extract(regexp.MustCompile(`(?s):root\[data-theme="dark"\]\s*\{([^}]*)\}`), `:root[data-theme="dark"] block`)
	darkMedia := extract(regexp.MustCompile(`(?s)@media\s*\(prefers-color-scheme:\s*dark\)\s*\{\s*:root:not\(\[data-theme\]\)\s*\{([^}]*)\}`), "@media (prefers-color-scheme: dark) :root:not([data-theme]) block")
	if len(darkAttr) == 0 || len(darkAttr) != len(darkMedia) {
		t.Fatalf("dark token blocks differ in size: attr=%d media=%d", len(darkAttr), len(darkMedia))
	}
	for k, v := range darkAttr {
		if darkMedia[k] != v {
			t.Errorf("dark token --%s differs: data-theme=%q media=%q", k, v, darkMedia[k])
		}
	}
	if !regexp.MustCompile(`(?s):root\[data-theme="light"\]\s*\{[^}]*color-scheme:\s*light;`).MatchString(css) {
		t.Error(`onq.css lacks :root[data-theme="light"] forcing light color-scheme`)
	}
	dark = make(map[string]string, len(light))
	for k, v := range light {
		dark[k] = v
	}
	for k, v := range darkAttr {
		dark[k] = v
	}
	return light, dark
}

// resolve follows var() references to a hex color.
func resolve(t *testing.T, tokens map[string]string, name string) string {
	t.Helper()
	v := tokens[name]
	for i := 0; strings.HasPrefix(v, "var(--") && i < 5; i++ {
		v = tokens[strings.TrimSuffix(strings.TrimPrefix(v, "var(--"), ")")]
	}
	if !regexp.MustCompile(`^#[0-9a-fA-F]{6}$`).MatchString(v) {
		t.Fatalf("--%s is %q, not a #rrggbb color", name, v)
	}
	return v
}

// luminance is the WCAG 2 relative luminance of #rrggbb.
func luminance(hex string) float64 {
	var c [3]float64
	for i := range c {
		n, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		s := float64(n) / 255
		if s <= 0.04045 {
			c[i] = s / 12.92
		} else {
			c[i] = math.Pow((s+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
}

func contrast(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

// TestContrast checks every text token on every surface, in both themes,
// from the values in onq.css.
func TestContrast(t *testing.T) {
	light, dark := cssTokens(t)
	text := []string{"ink", "ink-muted", "cue-text", "running", "ok", "failed", "skipped"}
	surfaces := []string{"surface-100", "surface-panel", "surface-200", "surface-300"}
	statusSurfaces := map[string]string{
		"running": "running-surface",
		"ok":      "ok-surface",
		"failed":  "failed-surface",
		"skipped": "skipped-surface",
	}
	for theme, tokens := range map[string]map[string]string{"light": light, "dark": dark} {
		for _, fg := range text {
			for _, bg := range surfaces {
				if r := contrast(resolve(t, tokens, fg), resolve(t, tokens, bg)); r < 4.5 {
					t.Errorf("%s: --%s on --%s is %.2f:1, under 4.5:1", theme, fg, bg, r)
				}
			}
		}
		for fg, bg := range statusSurfaces {
			if r := contrast(resolve(t, tokens, fg), resolve(t, tokens, bg)); r < 4.5 {
				t.Errorf("%s: --%s on --%s is %.2f:1, under 4.5:1", theme, fg, bg, r)
			}
		}
		if r := contrast(resolve(t, tokens, "ink"), resolve(t, tokens, "failed-surface")); r < 4.5 {
			t.Errorf("%s: --ink on --failed-surface is %.2f:1, under 4.5:1", theme, r)
		}
		if r := contrast(resolve(t, tokens, "on-cue"), resolve(t, tokens, "cue")); r < 4.5 {
			t.Errorf("%s: --on-cue on --cue is %.2f:1", theme, r)
		}
		// The primary button's edge must show on the page (3:1 for a control's boundary).
		if r := contrast(resolve(t, tokens, "cue-text"), resolve(t, tokens, "surface-100")); r < 3 {
			t.Errorf("%s: the cue button's edge is %.2f:1", theme, r)
		}
		// Input and button borders (--line-strong) must meet WCAG 3:1 non-text contrast.
		for _, bg := range []string{"surface-100", "surface-panel", "surface-200"} {
			if r := contrast(resolve(t, tokens, "line-strong"), resolve(t, tokens, bg)); r < 3 {
				t.Errorf("%s: --line-strong on --%s is %.2f:1, under 3.0:1", theme, bg, r)
			}
		}
	}
	if light["ink"] == dark["ink"] {
		t.Error("the dark block does not change the ink")
	}
}

// TestFocusRing checks every focusable control gets the ring and nothing
// takes it away.
func TestFocusRing(t *testing.T) {
	b, _ := fs.ReadFile(staticFS, "onq.css")
	css := string(b)
	ring := regexp.MustCompile(`(?m)^:focus-visible \{\s*outline: 2px solid var\(--cue-text\);`)
	if !ring.MatchString(css) {
		t.Error("onq.css lacks the universal :focus-visible ring")
	}
	if regexp.MustCompile(`outline(-width|-style)?\s*:\s*(none|0)\b`).MatchString(css) {
		t.Error("onq.css removes an outline")
	}
	if regexp.MustCompile(`:focus(-visible)?[^{]*\{[^}]*outline-color`).MatchString(css) {
		t.Error("onq.css recolors the focus ring")
	}
}

// TestFontFaces checks each @font-face names a font that is embedded.
func TestFontFaces(t *testing.T) {
	b, _ := fs.ReadFile(staticFS, "onq.css")
	re := regexp.MustCompile(`@font-face \{[^}]*url\("([^"]+)"\)`)
	faces := re.FindAllStringSubmatch(string(b), -1)
	if len(faces) != 2 {
		t.Fatalf("%d font faces, want Geist and Geist Mono", len(faces))
	}
	for _, f := range faces {
		if _, err := fs.Stat(staticFS, f[1]); err != nil {
			t.Errorf("%s: %v", f[1], err)
		}
	}
	if _, err := fs.Stat(staticFS, "fonts/OFL.txt"); err != nil {
		t.Error("the font licence is not beside the fonts")
	}
}

// TestTimesAndDurationsAreTheCLIs checks the pages use the shared formats.
func TestTimesAndDurationsAreTheCLIs(t *testing.T) {
	srv := fakeSite(t, secrets.Map{}, everyStatus(), nil)
	_, body := fetch(t, srv.URL+"/runs/1")
	for _, w := range []string{out.Time(t0), out.Duration(1500 * time.Millisecond), fmt.Sprintf(`datetime="%s"`, t0.Format(time.RFC3339))} {
		if !strings.Contains(body, w) {
			t.Errorf("run page lacks %q", w)
		}
	}
}

// TestIcons checks every icon a template names exists, and every embedded
// SVG is well-formed and holds no script, event handler, style attribute or
// outside URL.
func TestIcons(t *testing.T) {
	names, _ := fs.Glob(templateFiles, "templates/*.html")
	for _, n := range names {
		b, _ := fs.ReadFile(templateFiles, n)
		for _, m := range iconCall.FindAllStringSubmatch(string(b), -1) {
			if _, ok := icons[m[1]]; !ok {
				t.Errorf("%s names icon %q, which has no file", n, m[1])
			}
		}
	}
	for _, m := range []map[string]string{triggerIcons, kindIcons, statusIcons} {
		for k, n := range m {
			if _, ok := icons[n]; !ok {
				t.Errorf("%s uses icon %q, which has no file", k, n)
			}
		}
	}
	files := map[string][]byte{}
	svgs, _ := fs.Glob(staticFS, "icons/*.svg")
	svgs = append(svgs, "icon.svg")
	for _, n := range svgs {
		files[n], _ = fs.ReadFile(staticFS, n)
	}
	files["templates/onq-mark.svg"], _ = templateFiles.ReadFile("templates/onq-mark.svg")
	if len(files) < 20 {
		t.Fatalf("only %d SVG files", len(files))
	}
	for n, b := range files {
		dec := xml.NewDecoder(strings.NewReader(string(b)))
		root := ""
		for {
			tok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("%s: not well-formed: %v", n, err)
				break
			}
			el, ok := tok.(xml.StartElement)
			if !ok {
				continue
			}
			if root == "" {
				root = el.Name.Local
			}
			if el.Name.Local == "script" || el.Name.Local == "foreignObject" {
				t.Errorf("%s: <%s>", n, el.Name.Local)
			}
			for _, a := range el.Attr {
				name := strings.ToLower(a.Name.Local)
				if strings.HasPrefix(name, "on") || name == "style" || name == "href" ||
					(strings.Contains(a.Value, "://") && a.Name.Local != "xmlns") || strings.Contains(a.Value, "url(") {
					t.Errorf("%s: attribute %s=%q", n, a.Name.Local, a.Value)
				}
			}
		}
		if root != "svg" {
			t.Errorf("%s: root element %q", n, root)
		}
	}
}

// TestPagesHaveNoInlineStyle checks no page needs 'unsafe-inline' styles:
// no style attribute and no <style> element, icons included.
func TestPagesHaveNoInlineStyle(t *testing.T) {
	srv := fakeSite(t, secrets.Map{}, everyStatus(), nil)
	for _, p := range []string{"/", "/runs", "/runs/1", "/runs/4", "/settings", "/nope"} {
		_, body := fetch(t, srv.URL+p)
		if regexp.MustCompile(`(?i)\sstyle\s*=|<style`).MatchString(body) {
			t.Errorf("%s has an inline style", p)
		}
		if p != "/" && !strings.Contains(body, `<svg class="icon" aria-hidden="true"`) {
			t.Errorf("%s has no inline icon", p)
		}
	}
}

// TestNoColorOutsideTokens checks onq.css names a hex color only in the
// :root token blocks, so every color is a token.
func TestNoColorOutsideTokens(t *testing.T) {
	b, _ := fs.ReadFile(staticFS, "onq.css")
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(b), "")
	css = regexp.MustCompile(`(?s):root(?:\[data-theme="dark"\]|:not\(\[data-theme\]\))?\s*\{[^}]*\}`).ReplaceAllString(css, "")
	if m := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`).FindAllString(css, -1); len(m) > 0 {
		t.Errorf("hex colors outside :root: %v", m)
	}
	if m := regexp.MustCompile(`\b(rgba?|hsla?)\(`).FindAllString(css, -1); len(m) > 0 {
		t.Errorf("colors outside :root: %v", m)
	}
}

func TestFavicon(t *testing.T) {
	srv := fakeSite(t, secrets.Map{}, nil, nil)
	resp, body := fetch(t, srv.URL+assetURL("icon.svg"))
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/svg+xml" || !strings.HasPrefix(body, "<svg") {
		t.Errorf("favicon: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	_, page := fetch(t, srv.URL+"/")
	if !strings.Contains(page, `<link rel="icon" type="image/svg+xml" href="`+assetURL("icon.svg")+`">`) {
		t.Error("the page does not link the favicon")
	}
}

func TestSegments(t *testing.T) {
	got := segments("{\n  \"a\": \"x •••• ${secrets.tok} y\",\n  \"n\": 42,\n  \"ok\": true\n}")
	want := []seg{
		{"", "{"}, {"", "\n"},
		{"", "  "}, {"k", `"a"`}, {"", ": "}, {"s", `"x `}, {"redacted", "•••• ${secrets.tok}"}, {"s", ` y"`}, {"", ","}, {"", "\n"},
		{"", "  "}, {"k", `"n"`}, {"", ": "}, {"n", "42"}, {"", ","}, {"", "\n"},
		{"", "  "}, {"k", `"ok"`}, {"", ": "}, {"b", "true"}, {"", "\n"},
		{"", "}"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("segments:\n%v\nwant\n%v", got, want)
	}
	// YAML keys and comments also highlight while keeping redactions intact.
	yamlGot := segments("# header\nname: Demo\nurl: •••• ${secrets.tok}\n")
	yamlWant := []seg{
		{"c", "# header"}, {"", "\n"},
		{"k", "name"}, {"", ": "}, {"", "Demo"}, {"", "\n"},
		{"k", "url"}, {"", ": "}, {"redacted", "•••• ${secrets.tok}"}, {"", "\n"},
	}
	if fmt.Sprint(yamlGot) != fmt.Sprint(yamlWant) {
		t.Errorf("yaml segments:\n%v\nwant\n%v", yamlGot, yamlWant)
	}
}
