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
)

// DefaultMaxBody caps incoming POST /mcp request bodies at 1 MiB.
const DefaultMaxBody int64 = 1 << 20

// HTTPOptions configures the streamable HTTP MCP handler for `POST /mcp`.
type HTTPOptions struct {
	// Token is the bearer secret (`mcp_token`). When empty, every request gets 404.
	Token string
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
// streamable HTTP with JSON responses when opts.Token is non-empty; otherwise
// it answers 404. Only POST is allowed; wrong bearer tokens are slowed by
// client address using the same lockout policy as the web UI login.
func NewHTTPHandler(b Backend, opts HTTPOptions) http.Handler {
	if opts.Token == "" {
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
	wantSum := sha256.Sum256([]byte(opts.Token))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		wait, finish := lim.Reserve(addr, now)
		if wait > 0 {
			secs := max(int(wait.Round(time.Second)/time.Second), 1)
			w.Header().Set("Retry-After", fmt.Sprint(secs))
			http.Error(w, fmt.Sprintf("too many wrong tokens from this address; try again in %ds", secs), http.StatusTooManyRequests)
			return
		}
		scheme, tok, ok := strings.Cut(auth, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			finish(false)
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		gotSum := sha256.Sum256([]byte(tok))
		if subtle.ConstantTimeCompare(gotSum[:], wantSum[:]) != 1 {
			finish(false)
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		finish(true)
		mcpHandler.ServeHTTP(w, r)
	})
}
