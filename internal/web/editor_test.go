package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

var hashRE = regexp.MustCompile(`name="hash" value="([^"]*)"`)

const validYAML = "name: Demo\non:\n  webhook:\n    path: /hooks/demo\nsteps:\n  - name: hi\n    command:\n      argv: [echo, hi]\n"
const invalidYAML = "name: Broken\non: {}\nsteps: []\n"

func TestEditorCreate(t *testing.T) {
	s := newSite(t, fixtureSecrets, nil)

	// Workflows list has the New workflow button.
	code, body, _ := s.get(t, "/")
	if code != 200 || !strings.Contains(body, `href="/workflows/new"`) {
		t.Fatalf("GET /: %d, missing New workflow link", code)
	}

	// GET /workflows/new renders the form with the sample, textarea attributes and format docs link.
	code, body, _ = s.get(t, "/workflows/new")
	if code != 200 {
		t.Fatalf("GET /workflows/new: %d", code)
	}
	for _, want := range []string{
		`<h1>New workflow</h1>`,
		`name="slug"`,
		`name="text"`,
		`spellcheck="false"`,
		`autocapitalize="off"`,
		`autocomplete="off"`,
		`wrap="off"`,
		`Hello from OnQ`,
		`spaces`,
		config.DefaultDocsURL + "FORMAT/",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /workflows/new lacks %q", want)
		}
	}
	tok := tokenRE.FindStringSubmatch(body)[1]

	// Check on create never writes to disk.
	code, _, body = s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {"checked-only"}, "text": {validYAML}, "action": {"check"},
	}, nil)
	if code != 200 || !strings.Contains(body, "Valid: checked-only.yaml has no errors.") {
		t.Fatalf("POST /workflows check: %d\n%s", code, body)
	}
	if _, err := os.Stat(filepath.Join(s.folder.Dir(), "checked-only.yaml")); !os.IsNotExist(err) {
		t.Fatal("check on create wrote a file")
	}

	// Bad name is refused with 422 and nothing written.
	for _, bad := range []string{"", "Bad.Name", "../escape", "new"} {
		code, _, body = s.post(t, "/workflows", url.Values{
			"csrf": {tok}, "slug": {bad}, "text": {validYAML}, "action": {"save"},
		}, nil)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, `id="slug-error"`) {
			t.Errorf("bad slug %q: status %d, missing slug-error", bad, code)
		}
	}

	// Invalid text is refused with 422, shows line errors, keeps text, and writes nothing.
	code, _, body = s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {"bad-yaml"}, "text": {invalidYAML}, "action": {"save"},
	}, nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, `class="problem"`) || !strings.Contains(body, "line ") {
		t.Fatalf("invalid create: %d\n%s", code, body)
	}
	if _, err := os.Stat(filepath.Join(s.folder.Dir(), "bad-yaml.yaml")); !os.IsNotExist(err) {
		t.Fatal("invalid create wrote a file")
	}

	// Happy path: CRLF from browser is normalized to LF and written byte for byte.
	crlf := strings.ReplaceAll(validYAML, "\n", "\r\n")
	code, loc, _ := s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {"my-flow"}, "text": {crlf}, "action": {"save"},
	}, nil)
	if code != http.StatusSeeOther || loc != "/workflows/my-flow" {
		t.Fatalf("create happy path: %d %q", code, loc)
	}
	gotBytes, err := os.ReadFile(filepath.Join(s.folder.Dir(), "my-flow.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != validYAML {
		t.Errorf("written file = %q, want %q", string(gotBytes), validYAML)
	}

	// Taken name is refused with 422 on the name field and leaves existing file untouched.
	code, _, body = s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {"my-flow"}, "text": {invalidYAML}, "action": {"save"},
	}, nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, `id="slug-error"`) || !strings.Contains(body, "already exists") {
		t.Fatalf("taken name: %d\n%s", code, body)
	}
	after, _ := os.ReadFile(filepath.Join(s.folder.Dir(), "my-flow.yaml"))
	if string(after) != validYAML {
		t.Error("taken name overwrote existing file")
	}
}

func TestEditorEditCheckSaveAndStaleHash(t *testing.T) {
	s := newSite(t, fixtureSecrets, map[string]string{
		"demo.yaml":   validYAML,
		"broken.yaml": invalidYAML,
	})

	// Workflow page has Edit and Delete entry points.
	code, body, _ := s.get(t, "/workflows/demo")
	if code != 200 || !strings.Contains(body, `href="/workflows/demo/edit"`) || !strings.Contains(body, `href="/workflows/demo/delete"`) {
		t.Fatalf("GET /workflows/demo: %d, missing Edit/Delete links", code)
	}

	// An invalid file on disk opens for editing and shows its errors.
	code, body, _ = s.get(t, "/workflows/broken/edit")
	if code != 200 || !strings.Contains(body, "name: Broken") || !strings.Contains(body, `class="problem"`) {
		t.Fatalf("GET /workflows/broken/edit: %d\n%s", code, body)
	}

	// Open demo for editing.
	code, body, _ = s.get(t, "/workflows/demo/edit")
	if code != 200 {
		t.Fatalf("GET /workflows/demo/edit: %d", code)
	}
	tok := tokenRE.FindStringSubmatch(body)[1]
	hash := hashRE.FindStringSubmatch(body)[1]
	if hash == "" {
		t.Fatal("edit form missing hash")
	}

	// Check never writes, even when valid.
	updated := strings.Replace(validYAML, "echo, hi", "echo, hello", 1)
	code, _, body = s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {updated}, "action": {"check"},
	}, nil)
	if code != 200 || !strings.Contains(body, "Valid: demo.yaml has no errors.") {
		t.Fatalf("Check valid: %d\n%s", code, body)
	}
	onDisk, _ := os.ReadFile(filepath.Join(s.folder.Dir(), "demo.yaml"))
	if string(onDisk) != validYAML {
		t.Fatal("Check modified file on disk")
	}

	// Save with invalid YAML writes nothing and returns 422 with line errors.
	code, _, body = s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {invalidYAML}, "action": {"save"},
	}, nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, `class="problem"`) {
		t.Fatalf("Save invalid: %d\n%s", code, body)
	}
	onDisk, _ = os.ReadFile(filepath.Join(s.folder.Dir(), "demo.yaml"))
	if string(onDisk) != validYAML {
		t.Fatal("invalid Save modified file on disk")
	}

	// Stale hash: change file on disk behind the editor's back.
	diskEdit := strings.Replace(validYAML, "echo, hi", "echo, from-disk", 1)
	if err := os.WriteFile(filepath.Join(s.folder.Dir(), "demo.yaml"), []byte(diskEdit), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, body = s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {updated}, "action": {"save"},
	}, nil)
	if code != http.StatusConflict {
		t.Fatalf("stale Save: %d, want 409", code)
	}
	if !strings.Contains(body, "changed on disk") || !strings.Contains(body, "echo, from-disk") || !strings.Contains(body, "echo, hello") {
		t.Errorf("stale Save response missing conflict details:\n%s", body)
	}
	// Disk file must be untouched.
	onDisk, _ = os.ReadFile(filepath.Join(s.folder.Dir(), "demo.yaml"))
	if string(onDisk) != diskEdit {
		t.Fatal("stale Save overwrote disk file")
	}

	// Second Save with the new hash from the conflict response overwrites deliberately.
	newHash := hashRE.FindStringSubmatch(body)[1]
	if newHash == "" || newHash == hash {
		t.Fatalf("conflict response did not update hash: old=%q new=%q", hash, newHash)
	}
	code, loc, _ := s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "hash": {newHash}, "text": {strings.ReplaceAll(updated, "\n", "\r\n")}, "action": {"save"},
	}, nil)
	if code != http.StatusSeeOther || loc != "/workflows/demo" {
		t.Fatalf("second Save: %d %q", code, loc)
	}
	onDisk, _ = os.ReadFile(filepath.Join(s.folder.Dir(), "demo.yaml"))
	if string(onDisk) != updated {
		t.Errorf("after overwrite = %q, want %q", string(onDisk), updated)
	}
}

func TestEditorUnredactedTextareaAndSafeSlug(t *testing.T) {
	const literalSecret = "literal-in-file-secret-9921"
	sec := secrets.Map{"mine": literalSecret}
	src := "name: Legacy\non:\n  webhook:\n    path: /hooks/legacy\nsteps:\n  - name: s\n    command:\n      argv: [echo, " + literalSecret + "]\n"
	s := newSite(t, sec, map[string]string{"My.Flow.yaml": src})

	// Existing file with capitals and dots opens, shows unredacted text in textarea, saves, and deletes.
	code, body, _ := s.get(t, "/workflows/My.Flow/edit")
	if code != 200 {
		t.Fatalf("GET /workflows/My.Flow/edit: %d", code)
	}
	if !strings.Contains(body, literalSecret) {
		t.Error("editor textarea redacted the file's text on disk")
	}
	tok := tokenRE.FindStringSubmatch(body)[1]
	hash := hashRE.FindStringSubmatch(body)[1]

	// Saving text containing the redaction mark is refused.
	redacted := strings.Replace(src, literalSecret, secrets.Mask+" ${secrets.mine}", 1)
	code, _, body = s.post(t, "/workflows/My.Flow/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {redacted}, "action": {"save"},
	}, nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, `class="problem"`) {
		t.Fatalf("save with redaction mark: %d\n%s", code, body)
	}

	// Saving the file back works.
	next := strings.Replace(src, literalSecret, `"${secrets.mine}"`, 1)
	code, loc, body := s.post(t, "/workflows/My.Flow/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {next}, "action": {"save"},
	}, nil)
	if code != http.StatusSeeOther || loc != "/workflows/My.Flow" {
		t.Fatalf("save My.Flow: %d %q\n%s", code, loc, body)
	}

	// Deleting My.Flow works.
	code, body, _ = s.get(t, "/workflows/My.Flow/delete")
	if code != 200 || !strings.Contains(body, "My.Flow.yaml") {
		t.Fatalf("GET /workflows/My.Flow/delete: %d", code)
	}
	code, loc, _ = s.post(t, "/workflows/My.Flow/delete", url.Values{"csrf": {tok}}, nil)
	if code != http.StatusSeeOther || loc != "/" {
		t.Fatalf("POST /workflows/My.Flow/delete: %d %q", code, loc)
	}
	if _, err := os.Stat(filepath.Join(s.folder.Dir(), "My.Flow.yaml")); !os.IsNotExist(err) {
		t.Fatal("My.Flow.yaml was not deleted")
	}
}

func TestEditorDeleteKeepsRuns(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{"temp.yaml": validYAML})
	s.fire(t, "temp", "{}")

	// GET /delete asks first and does not remove the file.
	code, body, _ := s.get(t, "/workflows/temp/delete")
	if code != 200 || !strings.Contains(body, "Delete temp") {
		t.Fatalf("GET /workflows/temp/delete: %d", code)
	}
	if _, err := os.Stat(filepath.Join(s.folder.Dir(), "temp.yaml")); err != nil {
		t.Fatal("GET /delete removed the file")
	}
	tok := tokenRE.FindStringSubmatch(body)[1]

	// POST /delete removes the file and redirects to /.
	code, loc, _ := s.post(t, "/workflows/temp/delete", url.Values{"csrf": {tok}}, nil)
	if code != http.StatusSeeOther || loc != "/" {
		t.Fatalf("POST /workflows/temp/delete: %d %q", code, loc)
	}
	if _, err := os.Stat(filepath.Join(s.folder.Dir(), "temp.yaml")); !os.IsNotExist(err) {
		t.Fatal("POST /delete did not remove the file")
	}

	// Runs remain listed on /runs.
	code, body, _ = s.get(t, "/runs")
	if code != 200 || !strings.Contains(body, "temp") {
		t.Fatalf("runs after delete: %d, missing temp", code)
	}
}

func TestEditorSecurityCSRFLoginEscapingAndBodyLimit(t *testing.T) {
	s := newSite(t, fixtureSecrets, map[string]string{"demo.yaml": validYAML})

	// Every POST without CSRF token is refused with 403.
	for _, p := range []string{"/workflows", "/workflows/demo/edit", "/workflows/demo/delete"} {
		code, _, _ := s.post(t, p, url.Values{"text": {validYAML}}, nil)
		if code != http.StatusForbidden {
			t.Errorf("POST %s without csrf: %d, want 403", p, code)
		}
	}

	// Escaping: plant </textarea><script> in both text and slug.
	tok := s.token(t, "/workflows/new")
	xss := `</textarea><script>alert("xss")</script>`
	code, _, body := s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {xss}, "text": {xss}, "action": {"check"},
	}, nil)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("xss check: %d", code)
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, `</textarea><script>`) {
		t.Errorf("unescaped script/textarea in response:\n%s", body)
	}
	if !strings.Contains(body, "&lt;/textarea&gt;&lt;script&gt;") {
		t.Errorf("expected escaped textarea/script in response:\n%s", body)
	}

	// Body size limit (> 1 MiB) is refused with 413 and a clear message.
	huge := strings.Repeat("a", (1<<20)+8192)
	code, _, body = s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {"big"}, "text": {huge}, "action": {"save"},
	}, nil)
	if code != http.StatusRequestEntityTooLarge || !strings.Contains(body, "1 MiB") {
		t.Errorf("oversized body: %d\n%s", code, body)
	}

	// Every editor route requires login when a password is set.
	srv, _ := loginSite(t, false)
	c := newClient(srv.URL)
	for _, p := range []string{"/workflows/new", "/workflows/w/edit", "/workflows/w/delete"} {
		resp, _ := c.do(t, "GET", p, nil, nil)
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
			t.Errorf("GET %s without login: %d %q", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	for _, p := range []string{"/workflows", "/workflows/w/edit", "/workflows/w/delete"} {
		resp, _ := c.do(t, "POST", p, url.Values{}, nil)
		if resp.StatusCode != http.StatusForbidden && (resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login")) {
			t.Errorf("POST %s without login: %d %q", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

func TestServedEditorReloadsImmediatelyAndValidatesAgents(t *testing.T) {
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sec := secrets.Map{}
	agents := map[string]config.Agent{
		"helper": {Command: []string{"cat"}},
	}
	m := mcp.NewManager(nil, sec)
	defer m.Close()
	svc := triggers.New(triggers.Options{
		Dir:     wfDir,
		DB:      db,
		MCP:     m,
		Base:    steps.WithAgents(context.Background(), agents),
		Secrets: sec,
	})
	svc.Start()
	defer svc.Stop(0)

	wfStore := wfiles.New(wfiles.Options{
		Dir:     wfDir,
		Secrets: func() (secrets.Store, error) { return svc.Secrets(), nil },
		LinkContext: func(ctx context.Context, _ secrets.Store) (context.Context, error) {
			return steps.WithAgents(ctx, agents), nil
		},
	})
	fromServe := &Served{DB: db, Service: svc, Files: wfStore}
	srv := httptest.NewServer(New(Options{
		History:   fromServe,
		Workflows: fromServe,
		Editor:    fromServe,
		Runner:    fromServe,
		Redactor:  fromServe,
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	_, page := c.do(t, "GET", "/workflows/new", nil, nil)
	tok := tokenRE.FindStringSubmatch(page)[1]

	// Unknown agent is refused by validation.
	badAgent := "name: Ask\non:\n  webhook:\n    path: /hooks/ask\nsteps:\n  - name: ask\n    agent:\n      use: nobody\n      prompt: hi\n"
	resp, body := c.do(t, "POST", "/workflows", url.Values{
		"csrf": {tok}, "slug": {"ask"}, "text": {badAgent}, "action": {"save"},
	}, nil)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "nobody") {
		t.Fatalf("unknown agent: %d\n%s", resp.StatusCode, body)
	}

	// Known agent succeeds and serve reloads before the redirect returns.
	goodAgent := strings.Replace(badAgent, "use: nobody", "use: helper", 1)
	resp, _ = c.do(t, "POST", "/workflows", url.Values{
		"csrf": {tok}, "slug": {"ask"}, "text": {goodAgent}, "action": {"save"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/workflows/ask" {
		t.Fatalf("create with agent: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Immediately visible on /workflows/ask (no waiting for reload poll).
	resp, body = c.do(t, "GET", "/workflows/ask", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "Ask") {
		t.Fatalf("GET /workflows/ask immediately after create: %d", resp.StatusCode)
	}

	// Delete reloads immediately too.
	resp, _ = c.do(t, "POST", "/workflows/ask/delete", url.Values{"csrf": {tok}}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete ask: %d", resp.StatusCode)
	}
	resp, _ = c.do(t, "GET", "/workflows/ask", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /workflows/ask immediately after delete: %d, want 404", resp.StatusCode)
	}
}
