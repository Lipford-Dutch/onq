package tokens

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestGenerateAndVerify(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	exp := now.Add(24 * time.Hour)

	var plain string
	var created Token
	set, err := Update(path, func(s *Set) error {
		var err error
		created, plain, err = s.Add(CreateOptions{
			Name:      "ci-bot",
			Scopes:    []Scope{ScopeRun, ScopeRead},
			Workflows: []string{"deploy", "build"},
			ExpiresAt: &exp,
			CreatedBy: "admin",
			Now:       now,
		})
		return err
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !strings.HasPrefix(plain, Prefix+created.ID+"_") {
		t.Fatalf("unexpected token format: %q", plain)
	}
	// Verify 0600 mode and no plaintext on disk.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", fi.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), plain) {
		t.Fatal("plaintext token written to tokens.yaml")
	}
	if !strings.Contains(string(raw), "sha256:") {
		t.Fatal("expected sha256 hash in tokens.yaml")
	}

	// Verify valid token.
	p, ok := set.Verify(plain, now.Add(time.Hour))
	if !ok {
		t.Fatal("Verify failed for valid token")
	}
	if p.Name != "ci-bot" || p.FiredBy() != "token:ci-bot" {
		t.Fatalf("unexpected principal: %+v", p)
	}
	if !p.HasScope(ScopeRead) || !p.HasScope(ScopeRun) || !p.AllowsWorkflow("deploy") || !p.AllowsWorkflow("build") {
		t.Fatalf("expected read/run on allowed workflows")
	}
	if p.HasScope(ScopeEdit) {
		t.Fatalf("should not allow edit")
	}
	if p.AllowsWorkflow("other") {
		t.Fatalf("should not allow workflow outside allow-list")
	}

	// Expired token must fail.
	if _, ok := set.Verify(plain, exp); ok {
		t.Fatal("expired token should not verify")
	}
	if _, ok := set.Verify(plain+"x", now); ok {
		t.Fatal("modified token should not verify")
	}

	// Reload from disk and revoke.
	live, err := OpenLive(path)
	if err != nil {
		t.Fatalf("OpenLive: %v", err)
	}
	if live.Current().Len() != 1 {
		t.Fatalf("len = %d, want 1", live.Current().Len())
	}
	if _, err := live.Update(func(s *Set) error {
		_, err := s.Revoke("ci-bot")
		return err
	}); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, ok := live.Current().Verify(plain, now); ok {
		t.Fatal("revoked token should not verify")
	}
}

func TestAuthenticatorLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	live, err := OpenLive(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("OpenLive: %v", err)
	}
	legacy := "legacy-secret-123"
	auth := &Authenticator{
		Live:        live,
		LegacyToken: func() string { return legacy },
	}
	if !auth.Enabled() {
		t.Fatal("expected Enabled with legacy token")
	}
	p, ok := auth.Authenticate(legacy, time.Now())
	if !ok || !p.Legacy || !p.HasScope(ScopeAdmin) || p.FiredBy() != "token:mcp_token" {
		t.Fatalf("unexpected legacy principal: %+v, ok=%v", p, ok)
	}
	// Live-rotated legacy token takes effect immediately.
	legacy = "rotated-secret-456"
	if _, ok := auth.Authenticate("legacy-secret-123", time.Now()); ok {
		t.Fatal("old legacy token should fail after rotation")
	}
	if _, ok := auth.Authenticate("rotated-secret-456", time.Now()); !ok {
		t.Fatal("new legacy token should verify after rotation")
	}
}

// TestAdminWorkflows checks that an admin token cannot be given a workflow
// list, that an edit token can, and that a tokens.yaml written before the
// rule still loads, with the admin token's list dropped and named.
func TestAdminWorkflows(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	_, err := Update(path, func(s *Set) error {
		_, _, err := s.Add(CreateOptions{Name: "adm", Scopes: []Scope{ScopeAdmin}, Workflows: []string{"a"}})
		return err
	})
	if err != ErrAdminWorkflows {
		t.Fatalf("admin with workflows: err %v, want ErrAdminWorkflows", err)
	}
	if _, err := Update(path, func(s *Set) error {
		_, _, err := s.Add(CreateOptions{Name: "ed", Scopes: []Scope{ScopeEdit}, Workflows: []string{"a"}})
		return err
	}); err != nil {
		t.Fatalf("edit with workflows: %v", err)
	}

	old := `tokens:
  - id: 087e080c
    name: adma
    hash: sha256:` + strings.Repeat("ab", 32) + `
    scopes: [admin]
    workflows: [a]
    created_at: 2026-12-15T10:00:00Z
`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := Load(path)
	if err != nil {
		t.Fatalf("an old admin token with workflows does not load: %v", err)
	}
	tok, ok := set.Get("adma")
	if !ok || len(tok.Workflows) != 0 {
		t.Fatalf("adma: %+v, want no workflows", tok)
	}
	if got := set.AdminWithWorkflows(); len(got) != 1 || got[0] != "adma" {
		t.Fatalf("AdminWithWorkflows = %v, want [adma]", got)
	}
}
