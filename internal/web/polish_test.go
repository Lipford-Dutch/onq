package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/filelock"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func TestRunPageOnFailureRerunElapsedForEachAndSnapshot(t *testing.T) {
	wfYAML := `name: Nightly backup
on:
  webhook:
    path: /hooks/backup
steps:
  - name: dump
    command: {argv: [echo, dump]}
  - name: upload
    command: {argv: [echo, upload]}
  - name: verify
    command: {argv: [echo, verify]}
  - name: announce
    command: {argv: [echo, announce]}
on_failure:
  - name: page
    command: {argv: [echo, page]}
`
	wf, errs := workflow.Parse("backup.yaml", []byte(wfYAML), secrets.Map{})
	if len(errs) > 0 {
		t.Fatalf("parse: %v", errs)
	}
	runs := []store.Run{
		{
			ID: 1, Workflow: "backup", Trigger: "webhook", Status: out.Failed,
			Started: t0, Finished: t0.Add(3 * time.Second),
			WorkflowHash: "abcdef1234567890abcdef", WorkflowYAML: wfYAML,
			Payload: map[string]any{"headers": map[string]any{"x-api-key": "•••• (not stored)"}},
			Error:   `step "upload": exit code 7`,
			Steps: []store.Attempt{
				{Name: "dump", Kind: "command", Status: out.OK, Attempt: 1, Attempts: 1, Started: t0, Duration: time.Second, Output: map[string]any{"stdout": "ok"}},
				{Name: "upload", Kind: "command", Status: out.Failed, Attempt: 1, Attempts: 1, Started: t0.Add(time.Second), Duration: time.Second, Error: "exit code 7"},
				{Name: "page", Kind: "command", Status: out.OK, Attempt: 1, Attempts: 1, Started: t0.Add(2 * time.Second), Duration: time.Second, Output: map[string]any{"stdout": "paged"}},
			},
		},
		{
			ID: 2, Workflow: "slow", Trigger: "manual", Status: out.Running,
			Started: t0,
			Payload: map[string]any{},
			Steps: []store.Attempt{
				{Name: "gather", Kind: "command", Status: out.Running, Attempt: 1, Attempts: 1, Started: t0.Add(time.Second), Duration: 0},
			},
		},
		{
			ID: 3, Workflow: "fan", Trigger: "manual", Status: out.Failed,
			Started: t0, Finished: t0.Add(2 * time.Second),
			Payload: map[string]any{},
			Error:   `step "notify": item 1: boom`,
			Steps: []store.Attempt{
				{
					Name: "notify", Kind: "http", Status: out.Failed, Attempt: 1, Attempts: 1, Started: t0, Duration: 2 * time.Second,
					Error: "item 1: boom",
					Output: map[string]any{
						"count":        float64(3),
						"failed_index": float64(1),
						"results":      []any{map[string]any{"status": float64(200)}, nil, nil},
						"statuses":     []any{"ok", "failed", "not reached"},
						"attempts":     []any{float64(1), float64(2), float64(0)},
					},
				},
			},
		},
	}
	files := []File{
		{Path: "/data/workflows/backup.yaml", Workflow: wf, Active: true, Source: []byte(wfYAML)},
	}
	// Now is t0 + 4s (from fakeSite), so running step started at t0+1s has elapsed 3.00s.
	srv := fakeSite(t, secrets.Map{}, runs, files)

	// U2, U3, U15, ended time, PR #81 redacted header on /runs/1
	_, body := fetch(t, srv.URL+"/runs/1")
	for _, want := range []string{
		`id="step-verify"`,
		`id="step-announce"`,
		"not reached",
		"on_failure",
		"Re-run from upload",
		"Re-run all steps",
		"Edit trigger payload before re-running",
		"workflow file at run time",
		`href="#workflow-snapshot"`,
		`id="workflow-snapshot"`,
		"Ended",
		out.Time(t0.Add(3 * time.Second)),
		`<span class="redacted">•••• (not stored)</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/runs/1 missing %q", want)
		}
	}
	// verify and announce must appear before page in the step list
	if strings.Index(body, `id="step-verify"`) > strings.Index(body, `id="step-page"`) {
		t.Errorf("/runs/1: expected not-reached step verify before on_failure step page")
	}

	// U4: running step shows elapsed time (3.00s), not 0.00s
	_, body2 := fetch(t, srv.URL+"/runs/2")
	if !strings.Contains(body2, "3.00s") {
		t.Errorf("/runs/2 running step should show elapsed 3.00s")
	}
	if strings.Contains(body2, "0.00s") {
		t.Errorf("/runs/2 running step still shows 0.00s")
	}

	// Enhancement 13: for_each per-item table on /runs/3
	_, body3 := fetch(t, srv.URL+"/runs/3")
	for _, want := range []string{
		`class="table foreach-table"`,
		"not reached",
		"item 1: boom",
		"200",
	} {
		if !strings.Contains(body3, want) {
			t.Errorf("/runs/3 for_each missing %q", want)
		}
	}

	// U15: small chain on /runs shows not-reached markers for backup run 1
	_, runsBody := fetch(t, srv.URL+"/runs")
	if !strings.Contains(runsBody, `aria-label="verify: not reached"`) {
		t.Errorf("/runs small chain missing not-reached marker for verify")
	}
}

func TestWorkflowsTableDropFileAndSortByName(t *testing.T) {
	files := []File{
		{Path: "/data/workflows/nightly.yaml", Workflow: &workflow.Workflow{Slug: "nightly", Name: "Nightly backup"}, Active: true},
		{Path: "/data/workflows/paused-sync.yaml", Workflow: &workflow.Workflow{Slug: "paused-sync", Name: "CRM sync"}, Active: true},
		{Path: "/data/workflows/zeta.yaml", Workflow: &workflow.Workflow{Slug: "zeta", Name: "alpha job"}, Active: true},
	}
	srv := fakeSite(t, secrets.Map{}, nil, files)
	_, body := fetch(t, srv.URL+"/")
	if strings.Contains(body, "col-file") || strings.Contains(body, ">File<") {
		t.Error("Workflows table still has File column")
	}
	iAlpha := strings.Index(body, "alpha job")
	iCRM := strings.Index(body, "CRM sync")
	iNightly := strings.Index(body, "Nightly backup")
	if !(iAlpha > 0 && iCRM > iAlpha && iNightly > iCRM) {
		t.Errorf("Workflows not sorted case-insensitively by display name: alpha=%d crm=%d nightly=%d", iAlpha, iCRM, iNightly)
	}
}

func TestWorkflowPageRetryTimeoutPausedAndMissingSecret(t *testing.T) {
	wfYAML := `name: Paused job
enabled: false
on:
  webhook:
    path: /hooks/paused
steps:
  - name: fetch
    timeout: 30s
    retry: {attempts: 3, delay: 1s}
    command: {argv: [echo, hi]}
`
	wf, errs := workflow.Parse("paused.yaml", []byte(wfYAML), secrets.Map{})
	if len(errs) > 0 {
		t.Fatalf("parse: %v", errs)
	}
	badWF := &workflow.Workflow{Slug: "bad", Name: "Bad"}
	files := []File{
		{Path: "/data/workflows/paused.yaml", Workflow: wf, Active: true, Source: []byte(wfYAML)},
		{Path: "/data/workflows/bad.yaml", Workflow: badWF, Active: false, Errors: []string{`bad.yaml: step "alert": http.url: secret "ntfy_topic" is not defined (line 5)`}},
	}
	srv := fakeSite(t, secrets.Map{}, nil, files)

	_, body := fetch(t, srv.URL+"/workflows/paused")
	for _, want := range []string{
		"timeout 30s",
		"retry 3",
		`rows="8"`,
		"webhooks answer 503",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/workflows/paused missing %q", want)
		}
	}

	_, badBody := fetch(t, srv.URL+"/workflows/bad")
	if !strings.Contains(badBody, `href="/settings#secrets"`) {
		t.Errorf("/workflows/bad invalid missing-secret workflow should link to /settings#secrets for admin")
	}
}

func TestDryRunOnFailureSentenceCaseAndRedirect(t *testing.T) {
	wfYAML := `name: Backup
on:
  webhook:
    path: /hooks/b
steps:
  - name: dump
    command: {argv: [echo, hi]}
  - name: skipme
    if: ${false}
    command: {argv: [echo, no]}
  - name: maybe
    if: ${steps.dump.stdout != ""}
    command: {argv: [echo, maybe]}
on_failure:
  - name: page
    command: {argv: [echo, page]}
`
	s := newSite(t, fixtureSecrets, map[string]string{"backup.yaml": wfYAML})
	c := newClient(s.URL)
	_, wfPage := c.do(t, "GET", "/workflows/backup", nil, nil)
	tok := tokenRE.FindStringSubmatch(wfPage)[1]

	// POST /dry-run redirects to GET with payload carried
	resp, _ := c.do(t, "POST", "/workflows/backup/dry-run", map[string][]string{"csrf": {tok}, "payload": {`{"a":1}`}}, nil)
	if resp.StatusCode != 303 {
		t.Fatalf("POST /dry-run status = %d, want 303 See Other", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.Contains(loc, "/workflows/backup?") || !strings.Contains(loc, "dry_run=1") {
		t.Fatalf("POST /dry-run Location = %q", loc)
	}

	// GET the redirected address shows the preview with sentence-case pills and on_failure text
	_, body := c.do(t, "GET", loc, nil, nil)
	for _, want := range []string{
		"Would run",
		"Would skip",
		"Maybe",
		"Runs only if a step fails",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET %s missing %q", loc, want)
		}
	}
}

func TestRunsFilterLabelsAndNewerPaging(t *testing.T) {
	var runs []store.Run
	for i := 1; i <= 120; i++ {
		runs = append(runs, store.Run{ID: int64(i), Workflow: "w", Trigger: "manual", Status: out.OK, Started: t0, Finished: t0, Payload: map[string]any{}})
	}
	srv := fakeSite(t, secrets.Map{}, runs, nil)

	_, p1 := fetch(t, srv.URL+"/runs")
	for _, want := range []string{
		`<label for="from">From</label>`,
		`<label for="to">To</label>`,
		`placeholder="Search workflow, error, payload"`,
	} {
		if !strings.Contains(p1, want) {
			t.Errorf("/runs missing %q", want)
		}
	}
	if strings.Contains(p1, "Newer runs") {
		t.Error("page 1 should not show Newer runs")
	}

	// Walk to page 2 then page 3 via Older runs
	olderRE := func(body string) string {
		const prefix = `<a href="`
		const suffix = `">Older runs</a>`
		idx := strings.Index(body, suffix)
		if idx < 0 {
			return ""
		}
		start := strings.LastIndex(body[:idx], prefix)
		if start < 0 {
			return ""
		}
		return strings.ReplaceAll(body[start+len(prefix):idx], "&amp;", "&")
	}
	newerRE := func(body string) string {
		const prefix = `<a href="`
		const suffix = `">Newer runs</a>`
		idx := strings.Index(body, suffix)
		if idx < 0 {
			return ""
		}
		start := strings.LastIndex(body[:idx], prefix)
		if start < 0 {
			return ""
		}
		return strings.ReplaceAll(body[start+len(prefix):idx], "&amp;", "&")
	}

	p2URL := olderRE(p1)
	if p2URL == "" {
		t.Fatal("page 1 missing Older runs link")
	}
	_, p2 := fetch(t, srv.URL+p2URL)
	if !strings.Contains(p2, "Newest runs") || !strings.Contains(p2, "Newer runs") || !strings.Contains(p2, "Older runs") {
		t.Errorf("page 2 should have Newest, Newer, and Older runs")
	}

	p3URL := olderRE(p2)
	if p3URL == "" {
		t.Fatal("page 2 missing Older runs link")
	}
	_, p3 := fetch(t, srv.URL+p3URL)
	if !strings.Contains(p3, "Newest runs") || !strings.Contains(p3, "Newer runs") {
		t.Errorf("page 3 should have Newest and Newer runs")
	}
	backURL := newerRE(p3)
	if backURL == "" || backURL == "/runs" {
		t.Fatalf("page 3 Newer runs link = %q, want page 2 URL", backURL)
	}
	_, backToP2 := fetch(t, srv.URL+backURL)
	if !strings.Contains(backToP2, `href="/runs/70"`) || strings.Contains(backToP2, `href="/runs/120"`) {
		t.Errorf("Newer runs from page 3 did not land on page 2")
	}
}

func TestSettingsConfigAndSecretsU10U13(t *testing.T) {
	dir := t.TempDir()
	secretPath := dir + "/secrets"
	sf, err := secrets.OpenFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sf.Set("both_tok", "file-secret-value-1111"); err != nil {
		t.Fatal(err)
	}
	if err := sf.Set("file_only", "file-secret-value-2222"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONQ_SECRET_BOTH_TOK", "env-secret-value-3333")
	t.Setenv("ONQ_SECRET_ENV_ONLY", "env-secret-value-4444")

	// What serve loaded at start. The file on disk has changed since (and
	// is malformed): the page shows what the server runs with.
	allowPrivate := false
	loaded := Settings{
		GitCommitOnSave: true,
		Retention:       config.Retention{MaxAge: "30d", MaxRuns: 200},
		Network:         config.Network{AllowPrivate: &allowPrivate},
		Notifications: []config.Notification{{
			URL: "https://hooks.example.com/secret-path-do-not-show?token=xyz", SecretRef: "hook_sig", Events: []string{"run.failed"},
		}},
	}
	if err := os.WriteFile(dir+"/config.yaml", []byte("retention: {max_age: 1d}\nnetwork: {allow_private: true}\nretention: [oops\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	files := []File{
		{
			Path:     dir + "/workflows/alert.yaml",
			Workflow: &workflow.Workflow{Slug: "alert", Name: "Alert"},
			Source:   []byte("url: https://example.com/${secrets.missing_key}\n"),
			Errors:   []string{`alert.yaml: step "s": http.url: secret "missing_key" is not defined`},
		},
	}
	srv := httptest.NewServer(New(Options{
		History:   &fakeHistory{},
		Workflows: fakeWorkflows{files: files},
		Runner:    noRunner{},
		Redactor:  secrets.NewRedactor(secrets.Map{"both_tok": "env-secret-value-3333", "file_only": "file-secret-value-2222", "env_only": "env-secret-value-4444"}),
		Settings: Settings{
			DataDir:         dir,
			SecretPath:      secretPath,
			SecretNames:     func() []string { return []string{"both_tok", "env_only", "file_only"} },
			GitCommitOnSave: loaded.GitCommitOnSave,
			Retention:       loaded.Retention,
			Network:         loaded.Network,
			Notifications:   loaded.Notifications,
		},
	}))
	defer srv.Close()

	_, body := fetch(t, srv.URL+"/settings")
	// A form token is random and may hold "1d" by chance.
	body = regexp.MustCompile(`name="csrf" value="[^"]*"`).ReplaceAllString(body, "")
	for _, bad := range []string{"1d", "allow private addresses", "keep all runs"} {
		if strings.Contains(body, bad) {
			t.Errorf("/settings shows %q from the file on disk, not what serve loaded", bad)
		}
	}
	for _, want := range []string{
		"block private addresses",
		"30d",
		"200",
		"git_commit_on_save",
		"https://••••.example.com",
		"hook_sig",
		"after 5 wrong passwords for one account from one address, or 20 for any accounts",
		"doubling up to 5m",
		"environment wins",
		"missing_key",
		"alert",
		`href="/settings/secrets/file_only/delete"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/settings missing %q", want)
		}
	}
	// Must never show URL path/query secret from notification URL or any secret value
	for _, forbidden := range []string{"secret-path-do-not-show", "token=xyz", "file-secret-value-1111", "env-secret-value-3333"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("/settings leaked %q", forbidden)
		}
	}
	// Ask-first delete page exists
	resp, delBody := fetch(t, srv.URL+"/settings/secrets/file_only/delete")
	if resp.StatusCode != 200 || !strings.Contains(delBody, "Delete file_only") {
		t.Errorf("GET /settings/secrets/file_only/delete: status=%d", resp.StatusCode)
	}
}

func TestEditorGutterNamesAndSampleU14(t *testing.T) {
	s := newSite(t, secrets.Map{"api_key": "super-secret-value-9999"}, nil)
	_, body := fetch(t, s.URL+"/new")
	for _, want := range []string{
		`class="editor-wrap"`,
		`class="editor-gutter"`,
		`rows="30"`,
		"Names you can use",
		"api_key",
		"onq run &lt;name&gt;",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /new missing %q", want)
		}
	}
	if strings.Contains(body, "super-secret-value-9999") {
		t.Error("GET /new leaked secret value")
	}
	if strings.Contains(body, "onq run hello") {
		t.Error("GET /new sample still hardcodes 'onq run hello'")
	}
}

// A skipped Git commit after a save is a notice; a failed one is a problem.
func TestGitSkippedCommitIsANoticeFailedIsAProblem(t *testing.T) {
	if n := gitNoticeMessage("Saved", wfiles.GitResult{Status: wfiles.GitFailed, Reason: "git is not installed"}); !n.Problem || !strings.Contains(n.Text, "failed") {
		t.Errorf("failed commit = %+v, want a problem", n)
	}
	if n := gitNoticeMessage("Saved", wfiles.GitResult{Status: wfiles.GitSkipped, Reason: "workflows folder is not a Git repository"}); n.Problem || !strings.Contains(n.Text, "skipped") {
		t.Errorf("skipped commit = %+v, want a notice", n)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").CombinedOutput(); err == nil {
		t.Skipf("the temp folder sits in a Git repository: %s", out)
	}
	wfDir := filepath.Join(dir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := mcp.NewManager(nil, secrets.Map{})
	defer m.Close()
	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db, MCP: m, Secrets: secrets.Map{}})
	svc.Start()
	defer svc.Stop(0)
	wfStore := wfiles.New(wfiles.Options{Dir: wfDir, Secrets: func() (secrets.Store, error) { return svc.Secrets(), nil }})
	wfStore.EnableGit(io.Discard)
	served := &Served{DB: db, Service: svc, Files: wfStore}
	srv := httptest.NewServer(New(Options{History: served, Workflows: served, Editor: served, Runner: served, Redactor: served}))
	defer srv.Close()

	c := newClient(srv.URL)
	_, page := c.do(t, "GET", "/new", nil, nil)
	tok := tokenRE.FindStringSubmatch(page)[1]
	text := "name: Git check\non:\n  schedule:\n    cron: \"0 9 * * *\"\nsteps:\n  - name: s\n    stop: ok\n"
	resp, _ := c.do(t, "POST", "/workflows", url.Values{"csrf": {tok}, "slug": {"gitcheck"}, "text": {text}, "action": {"save"}}, nil)
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/workflows/gitcheck?notice=") {
		t.Fatalf("create redirect = %q", loc)
	}
	_, body := c.do(t, "GET", loc, nil, nil)
	if !strings.Contains(body, `<div class="notice" role="status">`) || !strings.Contains(body, "Git commit was skipped: workflows folder is not a Git repository") {
		t.Errorf("a skipped commit should show as a notice:\n%s", body)
	}
	if strings.Contains(body, `class="problem"`) {
		t.Error("a skipped commit shows as a problem")
	}
}

// When another onq holds the secrets file, the form says so as a problem.
func TestSecretFormBusyFileIsAProblem(t *testing.T) {
	dir := t.TempDir()
	secretPath := filepath.Join(dir, "secrets")
	old := filelock.Timeout
	filelock.Timeout = 50 * time.Millisecond
	defer func() { filelock.Timeout = old }()
	srv := httptest.NewServer(New(Options{
		History: &fakeHistory{}, Workflows: fakeWorkflows{}, Runner: noRunner{},
		Redactor: secrets.NewRedactor(secrets.Map{}),
		Settings: Settings{DataDir: dir, SecretPath: secretPath},
	}))
	defer srv.Close()
	c := newClient(srv.URL)
	_, page := c.do(t, "GET", "/settings", nil, nil)
	tok := tokenRE.FindStringSubmatch(page)[1]

	unlock, err := filelock.Lock(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	resp, _ := c.do(t, "POST", "/settings/secrets", url.Values{"csrf": {tok}, "action": {"set"}, "name": {"api_key"}, "value": {"value-long-enough"}}, nil)
	unlock()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || loc != "/settings?secret=busy#secrets" {
		t.Fatalf("busy file: %d %q", resp.StatusCode, loc)
	}
	_, body := c.do(t, "GET", "/settings?secret=busy", nil, nil)
	if !strings.Contains(body, `<div class="problem" role="alert">`) || !strings.Contains(body, "another onq is changing the secrets file") {
		t.Errorf("busy secrets file is not shown as a problem:\n%s", body)
	}

	resp, _ = c.do(t, "POST", "/settings/secrets", url.Values{"csrf": {tok}, "action": {"set"}, "name": {"api_key"}, "value": {"value-long-enough"}}, nil)
	_, body = c.do(t, "GET", resp.Header.Get("Location"), nil, nil)
	if !strings.Contains(body, `<div class="notice" role="status">`) || !strings.Contains(body, "Secret saved to the secrets file.") {
		t.Errorf("a saved secret shows no notice")
	}
}

// The token form says which scope does what, as the remote CLI guide does.
func TestTokenFormScopeWording(t *testing.T) {
	dir := t.TempDir()
	tokLive, err := tokens.OpenLive(filepath.Join(dir, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(Options{
		History: &fakeHistory{}, Workflows: fakeWorkflows{}, Runner: noRunner{},
		Redactor: secrets.NewRedactor(secrets.Map{}), Tokens: tokLive,
	}))
	defer srv.Close()
	_, body := fetch(t, srv.URL+"/tokens")
	for _, want := range []string{
		"<h1>API and agent tokens</h1>",
		`<fieldset class="scopes">`,
		"<code>run</code>: start, re-run and cancel runs, list MCP server tools, validate online (includes <code>read</code>)",
		"<code>edit</code>: create, edit, pause, resume and delete workflows (includes <code>read</code>)",
		"Limits what <code>read</code> and <code>run</code> can see and start.",
		"so the list is not a secrecy boundary for it. Not allowed with <code>admin</code>.",
		`<button class="button button--primary" type="submit">`,
		`<p class="empty">No tokens yet.`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/tokens lacks %q", want)
		}
	}
}

// Every finished run offers the payload editor under its re-run buttons; a
// webhook's example curl wraps inside its frame; notifications without
// events say they send run.failed only.
func TestRerunPayloadCurlWrapAndDefaultEvents(t *testing.T) {
	_, body := fetch(t, fakeSite(t, secrets.Map{}, everyStatus(), nil).URL+"/runs/2")
	if !strings.Contains(body, "Edit trigger payload before re-running") || !strings.Contains(body, `name="all" value="true">`) {
		t.Errorf("an ok run lacks the re-run group with the payload editor")
	}

	wf := &workflow.Workflow{Slug: "hook", Name: "Hook", Trigger: workflow.Trigger{Kind: workflow.Webhook, Path: "/hooks/x"}, Steps: []*workflow.Step{{Name: "s", Kind: "command"}}}
	srv := fakeSite(t, secrets.Map{}, nil, []File{{Path: "/data/workflows/hook.yaml", Workflow: wf, Active: true, Source: []byte("name: Hook\n")}})
	_, body = fetch(t, srv.URL+"/workflows/hook")
	if !strings.Contains(body, `<div class="payload payload--wrap">
        <div class="payload__label">Example curl</div>`) {
		t.Error("the example curl does not wrap inside its frame")
	}

	set := httptest.NewServer(New(Options{
		History: &fakeHistory{}, Workflows: fakeWorkflows{}, Runner: noRunner{},
		Redactor: secrets.NewRedactor(secrets.Map{}),
		Settings: Settings{DataDir: t.TempDir(), Notifications: []config.Notification{{URL: "https://hooks.example.com/x", SecretRef: "hook_sig"}}},
	}))
	defer set.Close()
	_, body = fetch(t, set.URL+"/settings")
	if !strings.Contains(body, "run.failed (the default)") || strings.Contains(body, "all run events") {
		t.Error("notifications without events should say run.failed is the default")
	}
}

// The re-run buttons post no payload: the server reuses the stored one, so a
// run with a large payload can be re-run from its page. The payload editor is
// its own form.
func TestRerunButtonsPostNoPayload(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{"big.yaml": "name: Big\non: {webhook: {path: /hooks/big}}\nsteps:\n  - name: one\n    command: {argv: [echo, hi]}\n"})
	path := s.fire(t, "big", `{"blob":"`+strings.Repeat("a", 400<<10)+`"}`)
	_, page, _ := s.get(t, path)
	start := strings.Index(page, `<div class="rerun-form">`)
	if start < 0 {
		t.Fatal("no re-run group")
	}
	group := page[start:]
	plain := group[:strings.Index(group, "</form>")]
	if strings.Contains(plain, `name="payload"`) {
		t.Fatal("the re-run buttons' form posts a payload")
	}
	editor := group[strings.Index(group, `<details class="rerun-payload">`):]
	editor = editor[:strings.Index(editor, "</details>")]
	if !strings.Contains(editor, `<form method="post"`) || !strings.Contains(editor, `name="payload"`) || !strings.Contains(editor, "Re-run with this payload") {
		t.Fatal("the payload editor is not its own form")
	}
	// Post what the plain Re-run button sends.
	tok := s.token(t, path)
	code, loc, body := s.post(t, path+"/rerun", url.Values{"csrf": {tok}, "all": {"true"}}, nil)
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/runs/") {
		t.Fatalf("re-run of a 400 KB payload: %d %q\n%.300s", code, loc, body)
	}
}

// A dry run with a small payload redirects to a GET address; a larger one is
// previewed from the POST, so the payload never sits in a long URL.
func TestDryRunPayloadCapInURL(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, nil)
	tok := s.token(t, "/workflows/early-stop")
	small := `{"note":"` + strings.Repeat("s", 1000) + `"}`
	code, loc, _ := s.post(t, "/workflows/early-stop/dry-run", url.Values{"csrf": {tok}, "payload": {small}}, nil)
	if code != http.StatusSeeOther || !strings.Contains(loc, "dry_run=1") || !strings.Contains(loc, "payload=") {
		t.Fatalf("small payload: %d %q", code, loc)
	}
	big := `{"note":"` + strings.Repeat("b", dryRunURLMax) + `"}`
	code, loc, body := s.post(t, "/workflows/early-stop/dry-run", url.Values{"csrf": {tok}, "payload": {big}}, nil)
	if code != http.StatusOK || loc != "" || !strings.Contains(body, "Dry-run preview") {
		t.Fatalf("large payload: %d %q, want the preview from the POST", code, loc)
	}
}

// Settings counts a secret config.yaml or serve reads as used; the ask page
// says what stops working; a name not in the file has no ask page, and
// deleting it says nothing was removed.
func TestSecretUsedByConfigAndAbsentDelete(t *testing.T) {
	dir := t.TempDir()
	secretPath := filepath.Join(dir, "secrets")
	sf, err := secrets.OpenFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"sign_key", "gh_token", "web_password"} {
		if err := sf.Set(n, "a-value-long-enough-"+n); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ONQ_SECRET_ENV_ONLY", "env-only-value-1234")
	srv := httptest.NewServer(New(Options{
		History: &fakeHistory{}, Workflows: fakeWorkflows{}, Runner: noRunner{},
		Redactor: secrets.NewRedactor(secrets.Map{}),
		Settings: Settings{
			DataDir: dir, SecretPath: secretPath,
			SecretNames:   func() []string { return []string{"env_only", "gh_token", "sign_key", "web_password"} },
			Notifications: []config.Notification{{URL: "https://abc123secret.m.pipedream.net/x", SecretRef: "sign_key"}},
			MCPServers:    map[string]config.MCPServer{"github": {Command: []string{"gh-mcp"}, Env: map[string]string{"GITHUB_TOKEN": "${secrets.gh_token}"}}},
		},
	}))
	defer srv.Close()
	c := newClient(srv.URL)
	_, body := c.do(t, "GET", "/settings", nil, nil)
	for _, want := range []string{"<th scope=\"col\">Used by</th>", "notifications", "MCP server github", "web login (web_password)", "https://••••.m.pipedream.net"} {
		if !strings.Contains(body, want) {
			t.Errorf("/settings lacks %q", want)
		}
	}
	if strings.Contains(body, "abc123secret") {
		t.Error("/settings shows the notification host's secret label")
	}
	_, ask := c.do(t, "GET", "/settings/secrets/sign_key/delete", nil, nil)
	if !strings.Contains(ask, "notifications") || !strings.Contains(ask, "will not start") {
		t.Errorf("the ask page does not say what stops working:\n%s", ask)
	}
	for _, name := range []string{"nope", "env_only"} {
		if resp, _ := c.do(t, "GET", "/settings/secrets/"+name+"/delete", nil, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("ask page for %s not in the file: %d, want 404", name, resp.StatusCode)
		}
	}
	tok := tokenRE.FindStringSubmatch(body)[1]
	resp, _ := c.do(t, "POST", "/settings/secrets", url.Values{"csrf": {tok}, "action": {"delete"}, "name": {"nope"}}, nil)
	_, body = c.do(t, "GET", resp.Header.Get("Location"), nil, nil)
	if !strings.Contains(body, "Nothing to remove: nope is not in the secrets file.") || strings.Contains(body, "Secret removed") {
		t.Errorf("deleting a name not in the file: wrong notice")
	}
}

func TestNotificationTargetAndSortKey(t *testing.T) {
	for in, want := range map[string]string{
		"https://hooks.example.com/x?t=1":     "https://••••.example.com",
		"https://example.com/x":               "https://example.com",
		"http://10.0.0.5:8080/x":              "http://10.0.0.5:8080",
		"https://a.b.example.com:8443/secret": "https://••••.b.example.com:8443",
	} {
		if got := notificationTarget(in); got != want {
			t.Errorf("notificationTarget(%q) = %q, want %q", in, got, want)
		}
	}
	if !(sortKey("émile") < sortKey("Zeta")) || !(sortKey("Emma") < sortKey("Éric")) {
		t.Error("accented names do not sort with their base letter")
	}
}
