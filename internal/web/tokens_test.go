package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

func TestTokensPageCreateRevealAndRevoke(t *testing.T) {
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
	tokLive, err := tokens.OpenLive(filepath.Join(dir, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{
		History:   db,
		Workflows: &Folder{DB: db, Data: dir, Secrets: secrets.Map{}},
		Runner:    &recordingRunner{},
		Redactor:  secrets.NewRedactor(secrets.Map{}),
		Tokens:    tokLive,
	})

	// GET /tokens renders form with strict CSP
	req := httptest.NewRequest("GET", "http://127.0.0.1/tokens", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /tokens: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("missing strict CSP on /tokens")
	}
	csrf := extractCSRF(t, rr.Body.String())
	cookies := rr.Result().Cookies()

	// POST /tokens creates token and renders one-time reveal + snippets
	form := url.Values{
		"csrf":      {csrf},
		"name":      {"claude-bot"},
		"scopes":    {"read", "run"},
		"workflows": {"hello"},
		"expires":   {"30d"},
	}
	postReq := httptest.NewRequest("POST", "http://127.0.0.1/tokens", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Origin", "http://127.0.0.1")
	for _, c := range cookies {
		postReq.AddCookie(c)
	}
	postRR := httptest.NewRecorder()
	h.ServeHTTP(postRR, postReq)
	if postRR.Code != http.StatusCreated {
		t.Fatalf("POST /tokens: status=%d body=%s", postRR.Code, postRR.Body.String())
	}
	body := postRR.Body.String()
	for _, want := range []string{"onq_tk_", "claude mcp add", "mcpServers", "ONQ_TOKEN", "/api/v1/workflows"} {
		if !strings.Contains(body, want) {
			t.Errorf("POST /tokens response missing %q", want)
		}
	}
	list := tokLive.Current().List()
	if len(list) != 1 || list[0].Name != "claude-bot" {
		t.Fatalf("expected 1 token, got %+v", list)
	}
	// The stored token is limited as the form asked.
	got := list[0]
	if !slices.Equal(got.Scopes, []tokens.Scope{tokens.ScopeRead, tokens.ScopeRun}) {
		t.Errorf("stored scopes %v, want read and run", got.Scopes)
	}
	if !slices.Equal(got.Workflows, []string{"hello"}) {
		t.Errorf("stored workflows %v, want [hello]", got.Workflows)
	}
	// The page reads the clock once for the expiry and again for the token.
	if got.ExpiresAt == nil || got.ExpiresAt.Sub(got.CreatedAt.Add(30*24*time.Hour)).Abs() > time.Minute {
		t.Errorf("stored expiry %v, want 30 days after %v", got.ExpiresAt, got.CreatedAt)
	}

	// POST /tokens/{id}/revoke removes it
	revForm := url.Values{"csrf": {csrf}}
	revReq := httptest.NewRequest("POST", "http://127.0.0.1/tokens/"+list[0].ID+"/revoke", strings.NewReader(revForm.Encode()))
	revReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	revReq.Header.Set("Origin", "http://127.0.0.1")
	for _, c := range cookies {
		revReq.AddCookie(c)
	}
	revRR := httptest.NewRecorder()
	h.ServeHTTP(revRR, revReq)
	if revRR.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/{id}/revoke: status=%d", revRR.Code)
	}
	if tokLive.Current().Len() != 0 {
		t.Fatalf("expected 0 tokens after revoke")
	}
}

func TestTokensPagePolishU1U11(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tokLive, err := tokens.OpenLive(filepath.Join(dir, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{
		History:   db,
		Workflows: &Folder{DB: db, Data: dir, Secrets: secrets.Map{}},
		Runner:    &recordingRunner{},
		Redactor:  secrets.NewRedactor(secrets.Map{}),
		Tokens:    tokLive,
	})

	req := httptest.NewRequest("GET", "http://127.0.0.1/tokens", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	body := rr.Body.String()
	for _, want := range []string{
		"<h1>API and agent tokens</h1>",
		`class="scopes"`,
		`class="button button--primary"`,
		`class="empty"`,
		"Limits what <code>read</code> and <code>run</code> can see and start.",
		"Not allowed with <code>admin</code>.",
		"includes <code>read</code>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /tokens missing %q", want)
		}
	}

	csrf := extractCSRF(t, body)
	cookies := rr.Result().Cookies()
	form := url.Values{"csrf": {csrf}, "name": {"bot"}, "scopes": {"read"}}
	postReq := httptest.NewRequest("POST", "http://127.0.0.1/tokens", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Origin", "http://127.0.0.1")
	for _, c := range cookies {
		postReq.AddCookie(c)
	}
	postRR := httptest.NewRecorder()
	h.ServeHTTP(postRR, postReq)
	createdBody := postRR.Body.String()
	for _, want := range []string{
		`class="payload payload--wrap"`,
		`class="payload__label">Claude Code`,
		`class="payload__label">Codex / OpenCode / MCP JSON`,
		`class="payload__label">Remote OnQ CLI`,
		`class="payload__label">curl (REST API v1)`,
	} {
		if !strings.Contains(createdBody, want) {
			t.Errorf("POST /tokens missing %q", want)
		}
	}
}

func extractCSRF(t *testing.T, html string) string {
	t.Helper()
	const marker = `name="csrf" value="`
	i := strings.Index(html, marker)
	if i < 0 {
		t.Fatalf("no csrf input in html")
	}
	rest := html[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		t.Fatalf("unterminated csrf value")
	}
	return rest[:j]
}

func TestTokenExpiryInput(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	if got, err := parseExpiryInput("30d", now); err != nil || !got.Equal(now.AddDate(0, 0, 30)) {
		t.Errorf("30d: %v, %v", got, err)
	}
	for _, raw := range []string{"1.5d", "7xd", "1h30d", "200000d", "0d", "-1d", "d", "soon"} {
		if got, err := parseExpiryInput(raw, now); err == nil {
			t.Errorf("%s is taken as %v", raw, got)
		}
	}
}
