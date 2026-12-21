package mcpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/lockout"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

// DefaultMaxBody caps incoming POST /mcp request bodies at 1 MiB.
const DefaultMaxBody int64 = 1 << 20

// HTTPOptions configures the streamable HTTP MCP handler for `POST /mcp`.
type HTTPOptions struct {
	// Token is a static bearer secret (legacy `mcp_token` or tests).
	// Prefer Auth for live-reloaded scoped tokens + legacy fallback.
	Token string
	// Auth authenticates scoped tokens and optional live legacy mcp_token.
	Auth *tokens.Authenticator
	// TrustProxy honors the last X-Forwarded-For entry for rate limiting and
	// allows proxied Host headers.
	TrustProxy bool
	// Now returns the current time for lockout calculations. Nil uses time.Now.
	Now func() time.Time
	// MaxBody caps request body size in bytes. <= 0 uses DefaultMaxBody.
	MaxBody int64
	// Version is reported in the MCP server implementation info.
	Version string
}

// NewHTTPHandler returns an http.Handler for `/mcp`. It serves stateless
// streamable HTTP with JSON responses when at least one token is configured;
// otherwise it answers 404. Only POST is allowed; wrong bearer tokens are
// slowed by client address, while valid authenticated concurrent bursts never
// trigger lockout.
func NewHTTPHandler(b Backend, opts HTTPOptions) http.Handler {
	if opts.Auth == nil && opts.Token == "" {
		return http.NotFoundHandler()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	maxBody := opts.MaxBody
	if maxBody <= 0 {
		maxBody = DefaultMaxBody
	}
	srv := NewServer(b, opts.Version)
	mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, &sdk.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		MaxRequestBodyBytes:        maxBody,
		DisableLocalhostProtection: opts.TrustProxy,
	})
	lim := lockout.New()
	var wantSum [32]byte
	if opts.Token != "" {
		wantSum = sha256.Sum256([]byte(opts.Token))
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.Auth != nil && !opts.Auth.Enabled() && opts.Token == "" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		auth := r.Header.Get("Authorization")
		if auth == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		addr, now := lockout.ClientAddr(r, opts.TrustProxy), opts.Now()
		// A right scoped token gets in without the wrong-token brake, so
		// other clients' wrong tokens from this address never slow it.
		if scheme, tok, ok := strings.Cut(auth, " "); ok && strings.EqualFold(scheme, "Bearer") {
			if p, valid := opts.Auth.AuthenticateScoped(strings.TrimSpace(tok), now); valid {
				mcpHandler.ServeHTTP(w, r.WithContext(tokens.WithPrincipal(r.Context(), p)))
				return
			}
		}
		if wait := lim.Wait(addr, now); wait > 0 {
			secs := max(int(wait.Round(time.Second)/time.Second), 1)
			w.Header().Set("Retry-After", fmt.Sprint(secs))
			http.Error(w, fmt.Sprintf("too many wrong tokens from this address; try again in %ds", secs), http.StatusTooManyRequests)
			return
		}
		scheme, tok, ok := strings.Cut(auth, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(tok) == "" {
			lim.Fail(addr, now)
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		tok = strings.TrimSpace(tok)
		var principal tokens.Principal
		var authed bool
		if opts.Auth != nil {
			principal, authed = opts.Auth.Authenticate(tok, now)
		}
		if !authed && opts.Token != "" {
			gotSum := sha256.Sum256([]byte(tok))
			if subtle.ConstantTimeCompare(gotSum[:], wantSum[:]) == 1 {
				principal = tokens.Principal{
					ID:     "legacy",
					Name:   "mcp_token",
					Scopes: []tokens.Scope{tokens.ScopeRead, tokens.ScopeRun, tokens.ScopeEdit, tokens.ScopeAdmin},
					Legacy: true,
				}
				authed = true
			}
		}
		if !authed {
			lim.Fail(addr, now)
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r.WithContext(tokens.WithPrincipal(r.Context(), principal)))
	})
}
