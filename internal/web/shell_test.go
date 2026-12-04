package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func TestThemeCookieAndPost(t *testing.T) {
	srv := fakeSite(t, secrets.Map{}, everyStatus(), nil)
	c := newClient(srv.URL)

	// No cookie -> no data-theme attribute; next choice is light.
	resp, body := c.do(t, "GET", "/", nil, nil)
	if resp.StatusCode != 200 || strings.Contains(body, "data-theme=") {
		t.Fatalf("no cookie: status %d, has data-theme", resp.StatusCode)
	}
	if !strings.Contains(body, `name="theme" value="light"`) {
		t.Error("default theme form does not offer light next")
	}

	// Bad cookie value -> no data-theme attribute.
	resp, body = c.do(t, "GET", "/", nil, map[string]string{"Cookie": themeCookie + "=sepia"})
	if resp.StatusCode != 200 || strings.Contains(body, "data-theme=") {
		t.Errorf("bad cookie value set data-theme: %s", body)
	}

	// POST /theme without CSRF token is refused.
	resp, _ = c.do(t, "POST", "/theme", url.Values{"theme": {"dark"}, "return": {"/runs"}}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /theme without csrf: %d, want 403", resp.StatusCode)
	}

	// Valid POST /theme sets onq_theme cookie with Lax, HttpOnly, 1 year, and returns to same-origin path.
	_, page := c.do(t, "GET", "/runs", nil, nil)
	tok := tokenRE.FindStringSubmatch(page)[1]
	resp, _ = c.do(t, "POST", "/theme", url.Values{"csrf": {tok}, "theme": {"dark"}, "return": {"/runs?status=failed"}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/runs?status=failed" {
		t.Fatalf("POST /theme dark: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	var ck *http.Cookie
	for _, item := range resp.Cookies() {
		if item.Name == themeCookie {
			ck = item
		}
	}
	if ck == nil || ck.Value != "dark" || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Secure || ck.MaxAge != int(themeLife/time.Second) {
		t.Errorf("theme cookie = %+v", ck)
	}

	// Subsequent GET reflects data-theme="dark" and offers system next.
	_, body = c.do(t, "GET", "/", nil, nil)
	if !strings.Contains(body, `<html lang="en" data-theme="dark">`) {
		t.Error("page lacks data-theme=dark")
	}
	if !strings.Contains(body, `name="theme" value="system"`) {
		t.Error("dark theme form does not offer system next")
	}

	// Switch to light.
	resp, _ = c.do(t, "POST", "/theme", url.Values{"csrf": {tok}, "theme": {"light"}, "return": {"/settings"}}, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/settings" {
		t.Fatalf("POST /theme light: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, body = c.do(t, "GET", "/settings", nil, nil)
	if !strings.Contains(body, `<html lang="en" data-theme="light">`) {
		t.Error("settings page lacks data-theme=light")
	}

	// Switch back to system clears the cookie.
	resp, _ = c.do(t, "POST", "/theme", url.Values{"csrf": {tok}, "theme": {"system"}, "return": {"/"}}, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /theme system: %d", resp.StatusCode)
	}
	_, body = c.do(t, "GET", "/", nil, nil)
	if strings.Contains(body, "data-theme=") {
		t.Error("system theme still sets data-theme")
	}

	// Off-site and scheme-relative return paths land on /.
	for _, bad := range []string{"https://evil.example/x", "//evil.example/x", `/\evil.example`, "runs"} {
		resp, _ = c.do(t, "POST", "/theme", url.Values{"csrf": {tok}, "theme": {"dark"}, "return": {bad}}, nil)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
			t.Errorf("return %q -> %d %q, want 303 /", bad, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

func TestThemeCookieSecureAndLoginPage(t *testing.T) {
	srv, _ := loginSite(t, true)
	c := newClient(srv.URL)

	// Login page honors the onq_theme cookie.
	resp, body := c.do(t, "GET", "/login", nil, map[string]string{"Cookie": themeCookie + "=dark"})
	if resp.StatusCode != 200 || !strings.Contains(body, `<html lang="en" data-theme="dark">`) {
		t.Errorf("login page did not honor theme cookie: %d", resp.StatusCode)
	}

	// Under trust_proxy + X-Forwarded-Proto: https, the theme cookie is Secure.
	https := map[string]string{"X-Forwarded-Proto": "https"}
	c.logIn(t, testPassword, https)
	_, page := c.do(t, "GET", "/", nil, https)
	tok := tokenRE.FindStringSubmatch(page)[1]
	resp, _ = c.do(t, "POST", "/theme", url.Values{"csrf": {tok}, "theme": {"light"}, "return": {"/"}}, https)
	var ck *http.Cookie
	for _, item := range resp.Cookies() {
		if item.Name == themeCookie {
			ck = item
		}
	}
	if ck == nil || !ck.Secure {
		t.Errorf("theme cookie under https proxy: %+v", ck)
	}
}

func TestSettingsPageAndDocsNav(t *testing.T) {
	const planted = "super-secret-value-9942a"
	sec := secrets.Map{
		"api_token":   planted,
		"mcp_api_key": "another-secret-value-8811b",
	}
	srv := httptest.NewServer(New(Options{
		History:   &fakeHistory{},
		Workflows: fakeWorkflows{},
		Runner:    noRunner{},
		Redactor:  secrets.NewRedactor(sec),
		Settings: Settings{
			Version:       "0.2.0-test",
			DataDir:       "/srv/onq-data",
			Listen:        "127.0.0.1:8377",
			MaxRuns:       12,
			MaxQueue:      250,
			ShutdownGrace: 45 * time.Second,
			TrustProxy:    true,
			Access:        "password (web_password)",
			DocsURL:       "https://docs.example.com/onq/",
			MCPServers: map[string]config.MCPServer{
				"local":  {Command: []string{"npx", "-y", "my-mcp", "--key=${secrets.mcp_api_key}"}},
				"remote": {URL: "https://mcp.example.com/v1?k=${secrets.api_token}"},
			},
			Agents: map[string]config.Agent{
				"cli": {Command: []string{"claude", "-p"}},
				"api": {URL: "https://api.example.com/v1", Model: "gpt-4o-mini", APIKey: "api_token"},
			},
			SecretNames: sec.Names,
		},
	}))
	defer srv.Close()

	resp, body := fetch(t, srv.URL+"/settings")
	body = plain(body)
	if resp.StatusCode != 200 {
		t.Fatalf("/settings: %d", resp.StatusCode)
	}
	for _, want := range []string{
		`<h1>Settings</h1>`,
		`href="/settings" aria-current="page">Settings</a>`,
		`href="https://docs.example.com/onq/" target="_blank" rel="noopener noreferrer">Docs</a>`,
		"0.2.0-test",
		"/srv/onq-data",
		"127.0.0.1:8377",
		"12",
		"250",
		"45s",
		"true",
		"password (web_password)",
		"https://docs.example.com/onq/",
		"/srv/onq-data/config.yaml",
		"/srv/onq-data/secrets",
		"local",
		"stdio",
		"npx -y my-mcp --key=${secrets.mcp_api_key}",
		"remote",
		"http",
		"https://mcp.example.com/v1?k=${secrets.api_token}",
		"cli",
		"command",
		"claude -p",
		"api",
		"url",
		"https://api.example.com/v1",
		"gpt-4o-mini",
		"api_token",
		"mcp_api_key",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/settings lacks %q", want)
		}
	}
	for _, forbidden := range []string{planted, "another-secret-value-8811b"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("/settings leaked secret value %q", forbidden)
		}
	}
	// Header no longer shows the data folder.
	if strings.Contains(body, `class="app-header__data"`) {
		t.Error("header still contains app-header__data")
	}
}
