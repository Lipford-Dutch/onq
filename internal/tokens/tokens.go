// Package tokens manages scoped API and agent bearer tokens in tokens.yaml
// inside the OnQ data folder. Tokens are shown once on creation and stored as
// sha256:<hex> digests in a mode-0600 file written atomically under flock.
package tokens

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v4"

	"github.com/Lipford-Dutch/onq/internal/fsutil"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

// FileName is the tokens file inside the data folder.
const FileName = "tokens.yaml"

// Prefix is the prefix of every generated OnQ token.
const Prefix = "onq_tk_"

// Scope is one capability granted to a token.
type Scope string

const (
	ScopeRead  Scope = "read"
	ScopeRun   Scope = "run"
	ScopeEdit  Scope = "edit"
	ScopeAdmin Scope = "admin"
)

// AllScopes lists every valid scope in ascending order of privilege.
var AllScopes = []Scope{ScopeRead, ScopeRun, ScopeEdit, ScopeAdmin}

// Valid reports whether s is a known scope.
func (s Scope) Valid() bool {
	return slices.Contains(AllScopes, s)
}

// Sentinel errors returned by token operations.
var (
	ErrNotFound = errors.New("no such token")
	ErrExists   = errors.New("a token with that name already exists")
)

const MaxName = 64

var (
	nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	idRE   = regexp.MustCompile(`^[a-f0-9]{8}$`)
	hashRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

// CheckName validates a token name.
func CheckName(name string) error {
	if name == "" || len(name) > MaxName || !nameRE.MatchString(name) {
		return fmt.Errorf("%q is not a valid token name; use 1 to %d lowercase letters, digits, - and _, starting with a letter or digit", name, MaxName)
	}
	return nil
}

// CheckScopes validates and normalizes a list of scopes.
func CheckScopes(scopes []Scope) ([]Scope, error) {
	if len(scopes) == 0 {
		return nil, errors.New("at least one scope is required (read, run, edit, admin)")
	}
	seen := map[Scope]bool{}
	var out []Scope
	for _, s := range scopes {
		if !s.Valid() {
			return nil, fmt.Errorf("%q is not a valid scope; use read, run, edit or admin", string(s))
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return scopeRank(out[i]) < scopeRank(out[j])
	})
	return out, nil
}

func scopeRank(s Scope) int {
	for i, x := range AllScopes {
		if x == s {
			return i
		}
	}
	return 99
}

// ParseScopes parses a comma-separated list of scopes.
func ParseScopes(raw string) ([]Scope, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("at least one scope is required (read, run, edit, admin)")
	}
	parts := strings.Split(raw, ",")
	scopes := make([]Scope, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(strings.ToLower(p))
		if p == "" {
			continue
		}
		scopes = append(scopes, Scope(p))
	}
	return CheckScopes(scopes)
}

// CheckWorkflows validates an optional workflow allow-list.
func CheckWorkflows(slugs []string) ([]string, error) {
	if len(slugs) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range slugs {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if err := wfiles.SafeSlug(s); err != nil {
			return nil, fmt.Errorf("workflows: %v", err)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out, nil
}

// ErrAdminWorkflows refuses a workflow list on an admin token.
var ErrAdminWorkflows = errors.New("an admin token is never limited to workflows, since it can make new tokens; leave workflows empty, or give the token read, run or edit")

// checkAdminWorkflows refuses a workflow list on a token with the admin scope.
func checkAdminWorkflows(scopes []Scope, wfs []string) error {
	if len(wfs) > 0 && slices.Contains(scopes, ScopeAdmin) {
		return ErrAdminWorkflows
	}
	return nil
}

// Token is one stored token record in tokens.yaml. Hash is sha256:<hex>;
// the plaintext secret is never stored.
type Token struct {
	ID        string     `yaml:"id" json:"id"`
	Name      string     `yaml:"name" json:"name"`
	Hash      string     `yaml:"hash" json:"-"`
	Scopes    []Scope    `yaml:"scopes" json:"scopes"`
	Workflows []string   `yaml:"workflows,omitempty" json:"workflows,omitempty"`
	CreatedAt time.Time  `yaml:"created_at" json:"created_at"`
	ExpiresAt *time.Time `yaml:"expires_at,omitempty" json:"expires_at,omitempty"`
	CreatedBy string     `yaml:"created_by,omitempty" json:"created_by,omitempty"`
}

// Expired reports whether t is expired at now.
func (t Token) Expired(now time.Time) bool {
	return t.ExpiresAt != nil && !now.Before(*t.ExpiresAt)
}

// Principal is the authenticated caller resolved from a token (or local open access).
type Principal struct {
	ID        string
	Name      string
	Scopes    []Scope
	Workflows []string
	Legacy    bool
	Open      bool // true for unauthenticated open-loopback or stdio mcp serve
}

// AdminPrincipal returns a full-access principal for trusted local callers
// (stdio `onq mcp serve` or open-loopback HTTP).
func AdminPrincipal(name string) Principal {
	return Principal{
		Name:   name,
		Scopes: []Scope{ScopeRead, ScopeRun, ScopeEdit, ScopeAdmin},
		Open:   true,
	}
}

// FiredBy returns the attribution string stored in store.Meta.FiredBy.
func (p Principal) FiredBy() string {
	if p.Open {
		return ""
	}
	if p.Name == "" {
		return ""
	}
	return "token:" + p.Name
}

// HasScope reports whether p satisfies the required scope.
// admin satisfies all scopes; edit and run also satisfy read.
func (p Principal) HasScope(need Scope) bool {
	for _, s := range p.Scopes {
		if s == ScopeAdmin || s == need {
			return true
		}
		if need == ScopeRead && (s == ScopeEdit || s == ScopeRun) {
			return true
		}
	}
	return false
}

// AllowsWorkflow reports whether p is permitted to access workflow slug.
// An empty Workflows list allows all workflows; admin also allows all.
func (p Principal) AllowsWorkflow(slug string) bool {
	if slug == "" || len(p.Workflows) == 0 || p.HasScope(ScopeAdmin) {
		return true
	}
	return slices.Contains(p.Workflows, slug)
}

// WorkflowFilter is the list of workflows p may see, for a query to keep
// to, or nil when p may see all of them.
func (p Principal) WorkflowFilter() []string {
	if len(p.Workflows) == 0 || p.HasScope(ScopeAdmin) {
		return nil
	}
	return append([]string(nil), p.Workflows...)
}

// Allows reports whether p has scope need and access to workflow slug (if non-empty).
func (p Principal) Allows(need Scope, slug string) bool {
	return p.HasScope(need) && p.AllowsWorkflow(slug)
}

type principalKey struct{}

// WithPrincipal attaches p to ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom extracts the Principal from ctx.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// HashToken returns "sha256:<hex>" for a plaintext token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Generate creates a new random token ID, plaintext string, and sha256 hash.
// Format: onq_tk_<8-char-hex-id>_<32-byte-base64url>
func Generate() (id, plaintext, hash string, err error) {
	var idBytes [4]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "", "", "", err
	}
	var secretBytes [32]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		return "", "", "", err
	}
	id = hex.EncodeToString(idBytes[:])
	plaintext = Prefix + id + "_" + base64.RawURLEncoding.EncodeToString(secretBytes[:])
	hash = HashToken(plaintext)
	return id, plaintext, hash, nil
}

// CreateOptions specifies parameters for creating a new token.
type CreateOptions struct {
	Name      string
	Scopes    []Scope
	Workflows []string
	ExpiresAt *time.Time
	CreatedBy string
	Now       time.Time
}

// Set is an immutable snapshot of tokens loaded from tokens.yaml.
type Set struct {
	tokens     []Token  // sorted by CreatedAt, then Name
	adminLists []string // admin tokens whose stored workflow list was dropped
}

// AdminWithWorkflows names the admin tokens that tokens.yaml gives a
// workflow list. The list never limited them and is not kept: they are
// listed as allowed all workflows.
func (s *Set) AdminWithWorkflows() []string {
	if s == nil {
		return nil
	}
	return append([]string(nil), s.adminLists...)
}

// Len returns the number of tokens in the set.
func (s *Set) Len() int {
	if s == nil {
		return 0
	}
	return len(s.tokens)
}

// List returns a copy of all tokens in the set.
func (s *Set) List() []Token {
	if s == nil {
		return nil
	}
	out := make([]Token, len(s.tokens))
	for i, t := range s.tokens {
		t.Scopes = append([]Scope(nil), t.Scopes...)
		t.Workflows = append([]string(nil), t.Workflows...)
		out[i] = t
	}
	return out
}

// Get finds a token by ID or name.
func (s *Set) Get(idOrName string) (Token, bool) {
	if s == nil {
		return Token{}, false
	}
	for _, t := range s.tokens {
		if t.ID == idOrName || t.Name == idOrName {
			return t, true
		}
	}
	return Token{}, false
}

// Add generates and adds a new token, returning the Token record and one-time plaintext.
func (s *Set) Add(opts CreateOptions) (Token, string, error) {
	if err := CheckName(opts.Name); err != nil {
		return Token{}, "", err
	}
	scopes, err := CheckScopes(opts.Scopes)
	if err != nil {
		return Token{}, "", err
	}
	wfs, err := CheckWorkflows(opts.Workflows)
	if err != nil {
		return Token{}, "", err
	}
	if err := checkAdminWorkflows(scopes, wfs); err != nil {
		return Token{}, "", err
	}
	for _, t := range s.tokens {
		if t.Name == opts.Name {
			return Token{}, "", ErrExists
		}
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var exp *time.Time
	if opts.ExpiresAt != nil {
		u := opts.ExpiresAt.UTC()
		exp = &u
	}
	id, plain, hash, err := Generate()
	if err != nil {
		return Token{}, "", err
	}
	tok := Token{
		ID:        id,
		Name:      opts.Name,
		Hash:      hash,
		Scopes:    scopes,
		Workflows: wfs,
		CreatedAt: now.UTC(),
		ExpiresAt: exp,
		CreatedBy: opts.CreatedBy,
	}
	s.tokens = append(s.tokens, tok)
	sortTokens(s.tokens)
	return tok, plain, nil
}

// Revoke removes a token by ID or name.
func (s *Set) Revoke(idOrName string) (Token, error) {
	for i, t := range s.tokens {
		if t.ID == idOrName || t.Name == idOrName {
			s.tokens = append(s.tokens[:i], s.tokens[i+1:]...)
			return t, nil
		}
	}
	return Token{}, ErrNotFound
}

// Verify checks a plaintext token against the set using constant-time hash comparison.
func (s *Set) Verify(raw string, now time.Time) (Principal, bool) {
	if s == nil || raw == "" {
		return Principal{}, false
	}
	gotHash := []byte(HashToken(raw))
	var matched *Token
	for i := range s.tokens {
		wantHash := []byte(s.tokens[i].Hash)
		if len(wantHash) == len(gotHash) && subtle.ConstantTimeCompare(gotHash, wantHash) == 1 {
			matched = &s.tokens[i]
		}
	}
	if matched == nil || matched.Expired(now) {
		return Principal{}, false
	}
	return Principal{
		ID:        matched.ID,
		Name:      matched.Name,
		Scopes:    append([]Scope(nil), matched.Scopes...),
		Workflows: append([]string(nil), matched.Workflows...),
	}, true
}

func sortTokens(ts []Token) {
	sort.Slice(ts, func(i, j int) bool {
		if ts[i].Name != ts[j].Name {
			return ts[i].Name < ts[j].Name
		}
		return ts[i].ID < ts[j].ID
	})
}

type file struct {
	Tokens []Token `yaml:"tokens"`
}

// Load reads tokens.yaml. A missing file returns an empty Set.
// Files with group/other permissions or wrong ownership are refused.
func Load(path string) (*Set, error) {
	fh, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Set{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if err := secrets.CheckAccess(fh, fi); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(fh)
	if err != nil {
		return nil, err
	}
	return parse(path, b)
}

var lineRE = regexp.MustCompile(`line \d+`)

func parse(path string, b []byte) (*Set, error) {
	var f file
	if len(bytes.TrimSpace(b)) > 0 {
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
			where := ""
			if m := lineRE.FindString(err.Error()); m != "" {
				where = " at " + m
			}
			return nil, fmt.Errorf("%s: invalid tokens file%s", path, where)
		}
	}
	s := &Set{}
	seenID := map[string]bool{}
	seenName := map[string]bool{}
	for i, t := range f.Tokens {
		where := fmt.Sprintf("%s: token %d", path, i+1)
		if !idRE.MatchString(t.ID) {
			return nil, fmt.Errorf("%s: invalid token id", where)
		}
		if seenID[t.ID] {
			return nil, fmt.Errorf("%s: duplicate token id %s", where, t.ID)
		}
		seenID[t.ID] = true
		if err := CheckName(t.Name); err != nil {
			return nil, fmt.Errorf("%s: %v", where, err)
		}
		if seenName[t.Name] {
			return nil, fmt.Errorf("%s: duplicate token name %s", where, t.Name)
		}
		seenName[t.Name] = true
		if !hashRE.MatchString(t.Hash) {
			return nil, fmt.Errorf("%s (%s): invalid token hash format", where, t.Name)
		}
		scopes, err := CheckScopes(t.Scopes)
		if err != nil {
			return nil, fmt.Errorf("%s (%s): %v", where, t.Name, err)
		}
		wfs, err := CheckWorkflows(t.Workflows)
		if err != nil {
			return nil, fmt.Errorf("%s (%s): %v", where, t.Name, err)
		}
		t.Scopes = scopes
		t.Workflows = wfs
		if checkAdminWorkflows(scopes, wfs) != nil {
			// Written before admin refused a list: it never limited the
			// token, so it is dropped and serve says so.
			t.Workflows = nil
			s.adminLists = append(s.adminLists, t.Name)
		}
		s.tokens = append(s.tokens, t)
	}
	sortTokens(s.tokens)
	return s, nil
}

func (s *Set) save(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var b bytes.Buffer
	b.WriteString("# OnQ API and agent tokens. Manage with onq tokens or on the /tokens page.\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(file{Tokens: s.tokens}); err != nil {
		return err
	}
	enc.Close()
	tmp, err := os.CreateTemp(dir, ".tokens-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := secrets.PreparePrivate(tmp); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return fsutil.Rename(tmp.Name(), path)
}

// Update reads tokens.yaml under an exclusive lock, applies change, and writes atomically.
func Update(path string, change func(*Set) error) (*Set, error) {
	s, _, err := update(path, change)
	return s, err
}

func update(path string, change func(*Set) error) (*Set, fileStat, error) {
	unlock, err := lock(path)
	if err != nil {
		return nil, fileStat{}, err
	}
	defer unlock()
	s, err := Load(path)
	if err != nil {
		return nil, fileStat{}, err
	}
	if err := change(s); err != nil {
		return nil, fileStat{}, err
	}
	if err := s.save(path); err != nil {
		return nil, fileStat{}, err
	}
	return s, statOf(path), nil
}

// Authenticator resolves a bearer token against live scoped tokens and an
// optional live legacy mcp_token secret.
type Authenticator struct {
	Live        *Live
	LegacyToken func() string // returns current mcp_token secret value, or ""
}

// Enabled reports whether at least one token (scoped or legacy mcp_token) is configured.
func (a *Authenticator) Enabled() bool {
	if a == nil {
		return false
	}
	if a.Live != nil && a.Live.Current().Len() > 0 {
		return true
	}
	if a.LegacyToken != nil && a.LegacyToken() != "" {
		return true
	}
	return false
}

// AuthenticateScoped verifies raw against the scoped tokens of tokens.yaml
// only. A scoped token holds 32 random bytes, so there is nothing to guess:
// a right one needs no wrong-token brake, while the user-chosen legacy
// mcp_token does.
func (a *Authenticator) AuthenticateScoped(raw string, now time.Time) (Principal, bool) {
	if a == nil || a.Live == nil || !strings.HasPrefix(raw, Prefix) {
		return Principal{}, false
	}
	return a.Live.Current().Verify(raw, now)
}

// Authenticate verifies raw against scoped tokens first, then legacy mcp_token.
func (a *Authenticator) Authenticate(raw string, now time.Time) (Principal, bool) {
	if a == nil || raw == "" {
		return Principal{}, false
	}
	if a.Live != nil {
		if p, ok := a.Live.Current().Verify(raw, now); ok {
			return p, true
		}
	}
	if a.LegacyToken != nil {
		if legacy := a.LegacyToken(); legacy != "" {
			gotSum := sha256.Sum256([]byte(raw))
			wantSum := sha256.Sum256([]byte(legacy))
			if subtle.ConstantTimeCompare(gotSum[:], wantSum[:]) == 1 {
				return Principal{
					ID:     "legacy",
					Name:   "mcp_token",
					Scopes: []Scope{ScopeRead, ScopeRun, ScopeEdit, ScopeAdmin},
					Legacy: true,
				}, true
			}
		}
	}
	return Principal{}, false
}
