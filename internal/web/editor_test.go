package web

import (
	"context"
	"io/fs"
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

func TestEditorCreateAndSlugNew(t *testing.T) {
	s := newSite(t, fixtureSecrets, nil)

	// Workflows list links to /new.
	code, body, _ := s.get(t, "/")
	if code != 200 || !strings.Contains(body, `href="/new"`) {
		t.Fatalf("GET /: %d, missing /new link", code)
	}

	// GET /new renders the form with the sample, textarea attributes and format docs link.
	code, body, _ = s.get(t, "/new")
	if code != 200 {
		t.Fatalf("GET /new: %d", code)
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
			t.Errorf("GET /new lacks %q", want)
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

	// Bad name is refused with 422, keeps text, and writes nothing.
	for _, bad := range []string{"", "Bad.Name", "../escape"} {
		code, _, body = s.post(t, "/workflows", url.Values{
			"csrf": {tok}, "slug": {bad}, "text": {validYAML}, "action": {"save"},
		}, nil)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, `id="slug-error"`) || !strings.Contains(body, "name: Demo") {
			t.Errorf("bad slug %q: status %d, missing slug-error or lost text", bad, code)
		}
	}

	// Invalid text is refused with 422, shows line errors, keeps text, and writes nothing.
	code, _, body = s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {"bad-yaml"}, "text": {invalidYAML}, "action": {"save"},
	}, nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, `class="problem"`) || !strings.Contains(body, "line ") || !strings.Contains(body, "name: Broken") {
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

	// A workflow literally named "new" is allowed, opens at /workflows/new, edits, and deletes.
	code, loc, _ = s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {"new"}, "text": {validYAML}, "action": {"save"},
	}, nil)
	if code != http.StatusSeeOther || loc != "/workflows/new" {
		t.Fatalf("create slug new: %d %q", code, loc)
	}
	code, body, _ = s.get(t, "/workflows/new")
	if code != 200 || !strings.Contains(body, `<h1>Demo</h1>`) || !strings.Contains(body, `href="/workflows/new/edit"`) {
		t.Fatalf("GET /workflows/new did not open workflow new: %d\n%s", code, body)
	}
	code, body, _ = s.get(t, "/workflows/new/edit")
	if code != 200 || !strings.Contains(body, `<h1>Edit new</h1>`) {
		t.Fatalf("GET /workflows/new/edit: %d", code)
	}
	code, loc, _ = s.post(t, "/workflows/new/delete", url.Values{"csrf": {tok}}, nil)
	if code != http.StatusSeeOther || loc != "/" {
		t.Fatalf("delete slug new: %d %q", code, loc)
	}
}

func TestEditorEditCheckSaveAndStaleHashRedactsDiskPre(t *testing.T) {
	const diskSecret = "disk-only-secret-value-7712"
	sec := secrets.Map{"disk_tok": diskSecret}
	for k, v := range fixtureSecrets {
		sec[k] = v
	}
	s := newSite(t, sec, map[string]string{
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

	// Stale hash: change file on disk behind the editor's back, planting a literal secret.
	diskEdit := strings.Replace(validYAML, "echo, hi", "echo, from-disk-"+diskSecret, 1)
	if err := os.WriteFile(filepath.Join(s.folder.Dir(), "demo.yaml"), []byte(diskEdit), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, body = s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {updated}, "action": {"save"},
	}, nil)
	if code != http.StatusConflict {
		t.Fatalf("stale Save: %d, want 409", code)
	}
	if !strings.Contains(body, "changed on disk") || !strings.Contains(body, "echo, hello") {
		t.Errorf("stale Save response missing conflict details:\n%s", body)
	}
	// The read-only <pre> showing the disk file MUST redact the literal secret.
	_, preSection, hasPre := strings.Cut(body, "<pre ")
	if !hasPre {
		t.Fatalf("stale Save missing read-only <pre>:\n%s", body)
	}
	if strings.Contains(preSection, diskSecret) {
		t.Errorf("stale Save <pre> leaked literal secret %q", diskSecret)
	}
	if !strings.Contains(preSection, "•••• ${secrets.disk_tok}") {
		t.Errorf("stale Save <pre> missing redaction mark:\n%s", preSection)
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

func TestEditorHashRequiredAndRemovedUnderneathPreservesText(t *testing.T) {
	s := newSite(t, fixtureSecrets, map[string]string{
		"demo.yaml":    validYAML,
		"My.Flow.yaml": validYAML,
	})
	code, body, _ := s.get(t, "/workflows/demo/edit")
	if code != 200 {
		t.Fatalf("GET /workflows/demo/edit: %d", code)
	}
	tok := tokenRE.FindStringSubmatch(body)[1]
	hash := hashRE.FindStringSubmatch(body)[1]
	typed := strings.Replace(validYAML, "echo, hi", "echo, my-precious-edit", 1)

	// Missing/empty hash on existing file is refused (409), writes nothing, keeps text.
	code, _, body = s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "text": {typed}, "action": {"save"},
	}, nil)
	if code != http.StatusConflict || !strings.Contains(body, "my-precious-edit") || !strings.Contains(body, "hash") {
		t.Fatalf("missing hash on existing file: %d\n%s", code, body)
	}
	onDisk, _ := os.ReadFile(filepath.Join(s.folder.Dir(), "demo.yaml"))
	if string(onDisk) != validYAML {
		t.Fatal("missing hash overwrote existing file")
	}

	// Explicit recreate=1 is ignored when the file still exists on disk.
	code, _, body = s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "recreate": {"1"}, "text": {typed}, "action": {"save"},
	}, nil)
	if code != http.StatusConflict || !strings.Contains(body, "my-precious-edit") {
		t.Fatalf("recreate=1 on existing file: %d", code)
	}
	onDisk, _ = os.ReadFile(filepath.Join(s.folder.Dir(), "demo.yaml"))
	if string(onDisk) != validYAML {
		t.Fatal("recreate=1 overwrote existing file")
	}

	// Missing/empty hash on nonexistent file is refused (409), does not create it, does not offer recreate=1.
	code, _, body = s.post(t, "/workflows/ghost/edit", url.Values{
		"csrf": {tok}, "text": {typed}, "action": {"save"},
	}, nil)
	if code != http.StatusConflict || !strings.Contains(body, "my-precious-edit") || strings.Contains(body, `name="recreate"`) {
		t.Fatalf("missing hash on nonexistent file: %d\n%s", code, body)
	}
	if _, err := os.Stat(filepath.Join(s.folder.Dir(), "ghost.yaml")); !os.IsNotExist(err) {
		t.Fatal("missing hash created ghost.yaml")
	}

	// Remove demo.yaml underneath: Check keeps text and reports removal (not 404).
	if err := os.Remove(filepath.Join(s.folder.Dir(), "demo.yaml")); err != nil {
		t.Fatal(err)
	}
	code, _, body = s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {typed}, "action": {"check"},
	}, nil)
	if code != http.StatusConflict || !strings.Contains(body, "my-precious-edit") || !strings.Contains(body, "removed on disk") {
		t.Fatalf("Check after removal: %d\n%s", code, body)
	}

	// First Save after removal with old hash writes nothing, preserves text, and sets recreate=1.
	code, _, body = s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {typed}, "action": {"save"},
	}, nil)
	if code != http.StatusConflict || !strings.Contains(body, "my-precious-edit") || !strings.Contains(body, `name="recreate" value="1"`) {
		t.Fatalf("Save after removal: %d\n%s", code, body)
	}
	if _, err := os.Stat(filepath.Join(s.folder.Dir(), "demo.yaml")); !os.IsNotExist(err) {
		t.Fatal("first Save after removal wrote demo.yaml")
	}

	// Second Save with recreate=1 writes demo.yaml back.
	code, loc, _ := s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "recreate": {"1"}, "text": {typed}, "action": {"save"},
	}, nil)
	if code != http.StatusSeeOther || loc != "/workflows/demo" {
		t.Fatalf("recreate Save: %d %q", code, loc)
	}
	onDisk, _ = os.ReadFile(filepath.Join(s.folder.Dir(), "demo.yaml"))
	if string(onDisk) != typed {
		t.Errorf("recreated file = %q, want %q", string(onDisk), typed)
	}

	// Remove My.Flow.yaml (strict-invalid slug) underneath: both Check and Save keep text
	// and plainly state it cannot be created again under that name (never 404).
	_, editBody, _ := s.get(t, "/workflows/My.Flow/edit")
	myHash := hashRE.FindStringSubmatch(editBody)[1]
	if err := os.Remove(filepath.Join(s.folder.Dir(), "My.Flow.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, act := range []string{"check", "save"} {
		code, _, body = s.post(t, "/workflows/My.Flow/edit", url.Values{
			"csrf": {tok}, "hash": {myHash}, "text": {typed}, "action": {act},
		}, nil)
		if code == http.StatusNotFound {
			t.Fatalf("My.Flow %s after removal returned 404 and lost text", act)
		}
		if !strings.Contains(body, "my-precious-edit") || !strings.Contains(body, "cannot be created again") || strings.Contains(body, `name="recreate"`) {
			t.Errorf("My.Flow %s after removal missing explanation or lost text:\n%s", act, body)
		}
	}
}

func TestEditorSizeLimits(t *testing.T) {
	// ~850 KiB YAML whose URL-encoded form body exceeds 1 MiB (due to \r\n and spaces)
	// must save cleanly through POST /workflows and POST /workflows/{slug}/edit.
	commentLine := "# " + strings.Repeat("a b ", 25) + "\n" // 103 bytes, expands ~1.3x URL-encoded
	bigValid := validYAML + strings.Repeat(commentLine, 8200)
	if len(bigValid) <= 800*1024 || len(bigValid) >= maxWorkflowText {
		t.Fatalf("unexpected bigValid size: %d", len(bigValid))
	}

	// File > 1 MiB on disk opens read-only.
	overDisk := validYAML + strings.Repeat("# x\n", (maxWorkflowText/4)+100)
	s := newSite(t, fixtureSecrets, map[string]string{
		"demo.yaml": validYAML,
		"huge.yaml": overDisk,
	})

	tok := s.token(t, "/new")
	code, loc, body := s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {"large-ok"}, "text": {strings.ReplaceAll(bigValid, "\n", "\r\n")}, "action": {"save"},
	}, nil)
	if code != http.StatusSeeOther || loc != "/workflows/large-ok" {
		t.Fatalf("850 KiB create failed: %d %q\n%s", code, loc, body[:min(len(body), 500)])
	}

	// Decoded text > 1 MiB on create and edit returns 422, keeps text, writes nothing.
	overTyped := validYAML + strings.Repeat("x", maxWorkflowText)
	code, _, body = s.post(t, "/workflows", url.Values{
		"csrf": {tok}, "slug": {"too-big"}, "text": {overTyped}, "action": {"save"},
	}, nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "1 MiB") || !strings.Contains(body, "name: Demo") {
		t.Fatalf("over-1MiB create: %d", code)
	}
	if _, err := os.Stat(filepath.Join(s.folder.Dir(), "too-big.yaml")); !os.IsNotExist(err) {
		t.Fatal("over-1MiB create wrote file")
	}

	_, editPage, _ := s.get(t, "/workflows/demo/edit")
	hash := hashRE.FindStringSubmatch(editPage)[1]
	code, _, body = s.post(t, "/workflows/demo/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {overTyped}, "action": {"save"},
	}, nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "1 MiB") || !strings.Contains(body, "name: Demo") {
		t.Fatalf("over-1MiB edit: %d", code)
	}

	// Non-editor POST still enforces the 1 MiB body limit (413).
	code, _, body = s.post(t, "/workflows/demo/run", url.Values{
		"csrf": {tok}, "payload": {strings.Repeat("a", maxPayload+8192)},
	}, nil)
	if code != http.StatusRequestEntityTooLarge || !strings.Contains(body, "1 MiB") {
		t.Fatalf("non-editor >1MiB POST: %d", code)
	}

	// File on disk > 1 MiB opens read-only with explanation and no edit form.
	code, body, _ = s.get(t, "/workflows/huge/edit")
	if code != 200 || !strings.Contains(body, "too large to edit here") || strings.Contains(body, `class="editor-form"`) {
		t.Fatalf("GET /workflows/huge/edit: %d (has form=%v)", code, strings.Contains(body, `class="editor-form"`))
	}
}

func TestEditorRedactedTextareaAndSafeSlug(t *testing.T) {
	const literalSecret = "literal-in-file-secret-9921"
	sec := secrets.Map{"mine": literalSecret}
	src := "name: Legacy\non:\n  webhook:\n    path: /hooks/legacy\nsteps:\n  - name: s\n    command:\n      argv: [echo, " + literalSecret + "]\n"
	s := newSite(t, sec, map[string]string{"My.Flow.yaml": src})

	// Existing file with capitals and dots opens, redacts literal secrets in textarea, saves, and deletes.
	code, body, _ := s.get(t, "/workflows/My.Flow/edit")
	if code != 200 {
		t.Fatalf("GET /workflows/My.Flow/edit: %d", code)
	}
	if strings.Contains(body, literalSecret) {
		t.Error("editor textarea leaked literal secret in clear text")
	}
	if !strings.Contains(body, secrets.Mask+" ${secrets.mine}") {
		t.Error("editor textarea did not show the redaction mark")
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

func TestEditorRefusesSymlinkSave(t *testing.T) {
	s := newSite(t, secrets.Map{}, nil)
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte(validYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(s.folder.Dir(), "sym.yaml")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	code, body, _ := s.get(t, "/workflows/sym/edit")
	if code != 200 {
		t.Fatalf("GET /workflows/sym/edit: %d", code)
	}
	tok := tokenRE.FindStringSubmatch(body)[1]
	hash := hashRE.FindStringSubmatch(body)[1]
	updated := strings.Replace(validYAML, "name: Demo", "name: Updated", 1)
	code, _, body = s.post(t, "/workflows/sym/edit", url.Values{
		"csrf": {tok}, "hash": {hash}, "text": {updated}, "action": {"save"},
	}, nil)
	if code != http.StatusConflict || !strings.Contains(body, "symbolic link") {
		t.Fatalf("POST save symlink: %d\n%s", code, body)
	}
	fi, err := os.Lstat(link)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("sym.yaml was replaced: fi=%v err=%v", fi, err)
	}
}

func TestEditorDeleteKeepsRunsAndExplainsInFlight(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{"temp.yaml": validYAML})
	s.fire(t, "temp", "{}")

	// GET /delete asks first, explains running/queued runs still finish, and does not remove the file.
	code, body, _ := s.get(t, "/workflows/temp/delete")
	if code != 200 || !strings.Contains(body, "Delete temp") || !strings.Contains(body, "Runs already running or queued still finish") {
		t.Fatalf("GET /workflows/temp/delete: %d\n%s", code, body)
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

func TestEditorSecurityCSRFLoginEscapingAndCSSWrapping(t *testing.T) {
	s := newSite(t, fixtureSecrets, map[string]string{"demo.yaml": validYAML})

	// Every POST without CSRF token is refused with 403.
	for _, p := range []string{"/workflows", "/workflows/demo/edit", "/workflows/demo/delete"} {
		code, _, _ := s.post(t, p, url.Values{"text": {validYAML}}, nil)
		if code != http.StatusForbidden {
			t.Errorf("POST %s without csrf: %d, want 403", p, code)
		}
	}

	// Escaping: plant </textarea><script> in both text and slug.
	tok := s.token(t, "/new")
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

	// Every editor GET and POST route redirects to /login when a password is set.
	// For POSTs, send a valid CSRF token without a session so checkPost passes
	// and requireLogin is actually exercised.
	srv, _ := loginSite(t, false)
	c := newClient(srv.URL)
	_, loginPage := c.do(t, "GET", "/login", nil, nil)
	loginTok := tokenRE.FindStringSubmatch(loginPage)[1]
	for _, p := range []string{"/new", "/workflows/w/edit", "/workflows/w/delete"} {
		resp, _ := c.do(t, "GET", p, nil, nil)
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
			t.Errorf("GET %s without login: %d %q", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	for _, p := range []string{"/workflows", "/workflows/w/edit", "/workflows/w/delete"} {
		resp, _ := c.do(t, "POST", p, url.Values{"csrf": {loginTok}}, nil)
		if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
			t.Errorf("POST %s without login (valid csrf): %d %q, want 303 /login", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}

	// CSS wraps file paths inside page headings and panels at narrow widths (360px).
	cssBytes, err := fs.ReadFile(staticFS, "onq.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(cssBytes)
	for _, want := range []string{
		".page-heading > div { min-width: 0; max-width: 100%; }",
		".file-path { max-width: 100%; overflow-wrap: anywhere; }",
		".panel p { overflow-wrap: anywhere; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("onq.css missing 360px wrapping rule %q", want)
		}
	}
}

func TestServedEditorReloadsValidatesAgentsAndWebhookConflicts(t *testing.T) {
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
		LinkContext: func(ctx context.Context, _ secrets.Store) (context.Context, func(), error) {
			return steps.WithAgents(ctx, agents), nil, nil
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
	_, page := c.do(t, "GET", "/new", nil, nil)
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
	resp, body = c.do(t, "GET", "/workflows/ask", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "Ask") {
		t.Fatalf("GET /workflows/ask immediately after create: %d", resp.StatusCode)
	}

	// Webhook path already used by ask.yaml: Create Check and Save both refuse it with serve's sentence.
	dupHook := "name: Dup\non:\n  webhook:\n    path: /hooks/ask\nsteps:\n  - name: hi\n    command:\n      argv: [echo, hi]\n"
	for _, act := range []string{"check", "save"} {
		resp, body = c.do(t, "POST", "/workflows", url.Values{
			"csrf": {tok}, "slug": {"dup"}, "text": {dupHook}, "action": {act},
		}, nil)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "on.webhook.path: /hooks/ask is already used by ask.yaml") {
			t.Fatalf("create %s duplicate webhook: %d\n%s", act, resp.StatusCode, body)
		}
		if _, err := os.Stat(filepath.Join(wfDir, "dup.yaml")); !os.IsNotExist(err) {
			t.Fatalf("create %s wrote dup.yaml despite webhook conflict", act)
		}
	}

	// Create another workflow with its own path, then try to edit it onto /hooks/ask.
	otherHook := strings.Replace(dupHook, "/hooks/ask", "/hooks/other", 1)
	resp, _ = c.do(t, "POST", "/workflows", url.Values{
		"csrf": {tok}, "slug": {"other"}, "text": {otherHook}, "action": {"save"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create other: %d", resp.StatusCode)
	}
	_, editPage := c.do(t, "GET", "/workflows/other/edit", nil, nil)
	otherHash := hashRE.FindStringSubmatch(editPage)[1]
	for _, act := range []string{"check", "save"} {
		resp, body = c.do(t, "POST", "/workflows/other/edit", url.Values{
			"csrf": {tok}, "hash": {otherHash}, "text": {dupHook}, "action": {act},
		}, nil)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "on.webhook.path: /hooks/ask is already used by ask.yaml") {
			t.Fatalf("edit %s duplicate webhook: %d\n%s", act, resp.StatusCode, body)
		}
	}
	// other.yaml on disk must remain unchanged.
	gotOther, _ := os.ReadFile(filepath.Join(wfDir, "other.yaml"))
	if string(gotOther) != otherHook {
		t.Fatal("edit Save with duplicate webhook overwrote other.yaml")
	}

	// Editing ask.yaml itself while keeping /hooks/ask succeeds.
	_, askEdit := c.do(t, "GET", "/workflows/ask/edit", nil, nil)
	askHash := hashRE.FindStringSubmatch(askEdit)[1]
	resp, _ = c.do(t, "POST", "/workflows/ask/edit", url.Values{
		"csrf": {tok}, "hash": {askHash}, "text": {strings.Replace(goodAgent, "prompt: hi", "prompt: hello", 1)}, "action": {"save"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/workflows/ask" {
		t.Fatalf("edit ask keeping its own webhook path: %d", resp.StatusCode)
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

func TestEditorShowsGitOutcomeOnSaveAndDelete(t *testing.T) {
	// Missing git on PATH makes every commit fail while the file write still stands.
	t.Setenv("PATH", t.TempDir())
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

	sec := secrets.Map{"api_key": "super-secret-value-99"}
	m := mcp.NewManager(nil, sec)
	defer m.Close()
	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db, MCP: m, Secrets: sec})
	svc.Start()
	defer svc.Stop(0)

	var gitLog strings.Builder
	wfStore := wfiles.New(wfiles.Options{
		Dir:     wfDir,
		Secrets: func() (secrets.Store, error) { return svc.Secrets(), nil },
	})
	wfStore.EnableGit(&gitLog)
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
	_, page := c.do(t, "GET", "/new", nil, nil)
	tok := tokenRE.FindStringSubmatch(page)[1]

	wf1 := "name: Git check\non:\n  schedule:\n    cron: \"0 9 * * *\"\nsteps:\n  - name: s\n    stop: ok\n"
	resp, _ := c.do(t, "POST", "/workflows", url.Values{
		"csrf": {tok}, "slug": {"gitcheck"}, "text": {wf1}, "action": {"save"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/workflows/gitcheck?notice=") {
		t.Fatalf("create redirect = %q, want /workflows/gitcheck?notice=...", loc)
	}
	_, body := c.do(t, "GET", loc, nil, nil)
	if !strings.Contains(body, `class="problem"`) || !strings.Contains(body, "git is not installed") {
		t.Fatalf("workflow page after create missing git problem notice:\n%s", body)
	}
	// Notice is one-time: reloading does not repeat it.
	_, body2 := c.do(t, "GET", loc, nil, nil)
	if strings.Contains(body2, "git is not installed") {
		t.Fatalf("notice should be one-time, still present on reload")
	}

	// Edit save also shows the git problem notice.
	_, editPage := c.do(t, "GET", "/workflows/gitcheck/edit", nil, nil)
	h := hashRE.FindStringSubmatch(editPage)[1]
	wf2 := strings.Replace(wf1, "stop: ok", "stop: updated", 1)
	resp, _ = c.do(t, "POST", "/workflows/gitcheck/edit", url.Values{
		"csrf": {tok}, "hash": {h}, "text": {wf2}, "action": {"save"},
	}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	loc = resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/workflows/gitcheck?notice=") {
		t.Fatalf("save redirect = %q, want /workflows/gitcheck?notice=...", loc)
	}
	_, body = c.do(t, "GET", loc, nil, nil)
	if !strings.Contains(body, `class="problem"`) || !strings.Contains(body, "git is not installed") {
		t.Fatalf("workflow page after save missing git problem notice")
	}

	// Delete shows the git problem notice on /.
	resp, _ = c.do(t, "POST", "/workflows/gitcheck/delete", url.Values{"csrf": {tok}}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	loc = resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/?notice=") {
		t.Fatalf("delete redirect = %q, want /?notice=...", loc)
	}
	_, body = c.do(t, "GET", loc, nil, nil)
	if !strings.Contains(body, `class="problem"`) || !strings.Contains(body, "git is not installed") {
		t.Fatalf("workflows page after delete missing git problem notice")
	}
}
