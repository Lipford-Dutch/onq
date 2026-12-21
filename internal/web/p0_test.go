package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

type fakeCanceller struct {
	noRunner
	cancelled []int64
}

func (f *fakeCanceller) Cancel(id int64, _ string) bool {
	f.cancelled = append(f.cancelled, id)
	return true
}

func TestNewStartsDisabledAndToggleWorks(t *testing.T) {
	s := newSite(t, fixtureSecrets, nil)
	_, body := fetch(t, s.URL+"/new")
	if !strings.Contains(body, "enabled: false") {
		t.Errorf("/new starter YAML does not contain enabled: false")
	}
	if strings.Contains(body, `action="/theme"`) {
		t.Errorf("/new should hide header theme toggle so a click cannot discard unsaved YAML")
	}

	// Toggle a workflow off and back on
	c := newClient(s.URL)
	_, wfBody := c.do(t, "GET", "/workflows/early-stop", nil, nil)
	tok := tokenRE.FindStringSubmatch(wfBody)[1]
	resp, _ := c.do(t, "POST", "/workflows/early-stop/toggle", url.Values{"csrf": {tok}, "enabled": {"false"}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/workflows/early-stop" {
		t.Fatalf("toggle pause: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, wfBody = c.do(t, "GET", "/workflows/early-stop", nil, nil)
	if !strings.Contains(wfBody, "Paused") || !strings.Contains(wfBody, "Resume") {
		t.Errorf("paused workflow page missing Paused badge or Resume button")
	}

	resp, _ = c.do(t, "POST", "/workflows/early-stop/toggle", url.Values{"csrf": {tok}, "enabled": {"true"}}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("toggle resume: %d", resp.StatusCode)
	}
	_, wfBody = c.do(t, "GET", "/workflows/early-stop", nil, nil)
	if strings.Contains(wfBody, `status--paused`) {
		t.Errorf("resumed workflow page still shows Paused badge")
	}
}

func TestCancelRunAndLiveRefreshPause(t *testing.T) {
	runs := []store.Run{
		{
			ID: 7, Workflow: "w", Trigger: "manual", Status: out.Running, Started: t0,
			Payload: map[string]any{"k": "v"},
			Steps: []store.Attempt{
				{Name: "step_one", Kind: "command", Status: out.Running, Attempt: 1, Attempts: 1, Started: t0, Input: map[string]any{"argv": []any{"sleep", "10"}}},
			},
		},
	}
	fc := &fakeCanceller{}
	srv := httptest.NewServer(New(Options{
		History: &fakeHistory{runs: runs}, Workflows: fakeWorkflows{}, Runner: fc,
		Redactor: secrets.NewRedactor(secrets.Map{}), Now: func() time.Time { return t0.Add(3 * time.Second) },
	}))
	defer srv.Close()

	// Default running page: 5s refresh, Cancel button, demoted Re-run, unique Input summary
	c := newClient(srv.URL)
	_, body := c.do(t, "GET", "/runs/7", nil, nil)
	if !strings.Contains(body, `content="5"`) {
		t.Errorf("expected 5s meta refresh on running run")
	}
	if !strings.Contains(body, `action="/runs/7/cancel"`) {
		t.Errorf("missing cancel run form")
	}
	if !strings.Contains(body, `/runs/7?live=0`) {
		t.Errorf("missing pause auto-refresh link")
	}
	if strings.Contains(body, `button--primary" type="submit">`) && strings.Contains(body, `Re-run`) {
		// Verify Re-run is NOT primary while running
		if strings.Contains(body, `class="button button--primary" type="submit"><svg`) && strings.Contains(body, `Re-run`) {
			t.Errorf("Re-run should be demoted while running")
		}
	}
	if !strings.Contains(body, `for step_one`) {
		t.Errorf("expected unique step name in summary label")
	}
	if !strings.Contains(body, `href="#main"`) || !strings.Contains(body, `id="main"`) {
		t.Errorf("missing skip link or main landmark id")
	}

	// ?live=0 disables meta refresh
	_, pausedBody := c.do(t, "GET", "/runs/7?live=0", nil, nil)
	if strings.Contains(pausedBody, `http-equiv="refresh"`) {
		t.Errorf("?live=0 should disable meta refresh")
	}

	// POST /runs/7/cancel invokes Canceller
	tok := tokenRE.FindStringSubmatch(body)[1]
	resp, _ := c.do(t, "POST", "/runs/7/cancel", url.Values{"csrf": {tok}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/runs/7" {
		t.Fatalf("cancel: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if len(fc.cancelled) != 1 || fc.cancelled[0] != 7 {
		t.Fatalf("cancelled = %v, want [7]", fc.cancelled)
	}
}

func TestSafeThemeReturnAndExpiredEditorPreservation(t *testing.T) {
	// safeReturnPath maps POST-only paths back to GET pages
	cases := map[string]string{
		"/workflows":          "/new",
		"/workflows/foo/run":  "/workflows/foo",
		"/profile/password":   "/profile",
		"/users/alice/role":   "/users",
		"/runs/5/cancel":      "/runs/5",
		"/runs?status=failed": "/runs?status=failed",
	}
	for in, want := range cases {
		if got := safeReturnPath(in); got != want {
			t.Errorf("safeReturnPath(%q) = %q, want %q", in, got, want)
		}
	}

	// Expired session on POST /workflows preserves typed YAML in 401 login page
	srv := httptest.NewServer(New(Options{
		History:   &fakeHistory{},
		Workflows: fakeWorkflows{},
		Runner:    noRunner{},
		Redactor:  secrets.NewRedactor(secrets.Map{}),
		Password:  "correct-horse-battery",
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	_, loginBody := c.do(t, "GET", "/login", nil, nil)
	tok := tokenRE.FindStringSubmatch(loginBody)[1]
	draft := "name: Unsaved Draft\non:\n  webhook: {path: /hooks/draft}\nsteps:\n  - name: s\n    stop: ok\n"
	resp, body := c.do(t, "POST", "/workflows", url.Values{"csrf": {tok}, "slug": {"draft"}, "text": {draft}}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired editor POST status = %d, want 401", resp.StatusCode)
	}
	if !strings.Contains(body, "Unsaved Draft") {
		t.Errorf("expired editor POST did not preserve typed YAML in response")
	}
}

func TestWebhookUXAndPollErrorVisibility(t *testing.T) {
	wfHook := &workflow.Workflow{
		Slug: "hook", Name: "Hook flow",
		Trigger: workflow.Trigger{Kind: workflow.Webhook, Path: "/hooks/hook", Secret: "tok"},
	}
	wfPoll := &workflow.Workflow{
		Slug: "poller", Name: "Poll flow",
		Trigger: workflow.Trigger{Kind: workflow.Poll, Every: time.Minute},
	}
	files := []File{
		{Path: "/data/workflows/hook.yaml", Workflow: wfHook, Active: true},
		{
			Path: "/data/workflows/poller.yaml", Workflow: wfPoll, Active: true,
			Health: triggers.TriggerHealth{LastPoll: t0, LastPollErr: "connection refused"},
		},
	}
	runs := []store.Run{
		{ID: 1, Workflow: "hook", Trigger: "webhook", Status: out.OK, Started: t0, Finished: t0, Payload: map[string]any{"body": map[string]any{"email": "ada@example.com"}}},
	}
	srv := httptest.NewServer(New(Options{
		History: &fakeHistory{runs: runs}, Workflows: fakeWorkflows{files}, Runner: noRunner{},
		Redactor: secrets.NewRedactor(secrets.Map{}), TrustProxy: true, Password: "test-password-123",
	}))
	defer srv.Close()

	c := newClient(srv.URL)
	_, loginBody := c.do(t, "GET", "/login", nil, nil)
	tok := tokenRE.FindStringSubmatch(loginBody)[1]
	c.do(t, "POST", "/login", url.Values{"csrf": {tok}, "password": {"test-password-123"}}, nil)

	// Workflows list shows poll error instead of "no runs yet"
	_, listBody := c.do(t, "GET", "/", nil, nil)
	if !strings.Contains(listBody, "poll error") {
		t.Errorf("workflows page should show poll error for failing poll")
	}

	// Webhook page shows full https URL (via X-Forwarded-Proto), curl example, and prefilled payload
	_, hookBody := c.do(t, "GET", "/workflows/hook", nil, map[string]string{"X-Forwarded-Proto": "https"})
	if !strings.Contains(hookBody, "https://") || !strings.Contains(hookBody, "/hooks/hook") {
		t.Errorf("webhook page missing full https webhook URL")
	}
	if !strings.Contains(hookBody, "curl -X POST") {
		t.Errorf("webhook page missing curl example")
	}
	if !strings.Contains(hookBody, "ada@example.com") {
		t.Errorf("webhook page did not prefill payload from last run")
	}
}
