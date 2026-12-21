// Package api implements OnQ's REST/JSON HTTP API (/api/v1) and public
// zero-PII discovery endpoints (/llms.txt, /.well-known/onq.json).
package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/lockout"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

// DefaultMaxBody caps JSON request bodies at 2 MiB.
const DefaultMaxBody int64 = 2 << 20

// TriggerAPI is the trigger label stored on runs started through /api/v1.
const TriggerAPI = "api"

// Options wires the REST API to serve's live components.
type Options struct {
	Version      string
	DocsURL      string // where the full docs are; empty: config.DefaultDocsURL
	DB           *store.DB
	Service      *triggers.Service
	Files        *wfiles.Store
	MCP          *mcp.Manager
	MCPServers   map[string]config.MCPServer
	Agents       map[string]config.Agent
	Tokens       *tokens.Live
	Auth         *tokens.Authenticator
	OpenLoopback bool // true when serve runs in open-loopback mode (no login, loopback, no trust_proxy)
	TrustProxy   bool
	Now          func() time.Time
	MaxBody      int64
}

// Handler serves /api/v1/* and provides public discovery handlers.
type Handler struct {
	opts    Options
	mux     *http.ServeMux
	lim     *lockout.Limiter
	maxBody int64

	stopping chan struct{} // closed by Stop
	stopOnce sync.Once
}

// Stop tells open event streams and callers waiting on a run that serve is
// stopping: a stream ends at once and a wait answers that the run is still
// going. Call it before shutting the HTTP server down.
func (h *Handler) Stop() {
	h.stopOnce.Do(func() { close(h.stopping) })
}

// New constructs an API Handler with all /api/v1 routes registered.
func New(opts Options) *Handler {
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	maxBody := opts.MaxBody
	if maxBody <= 0 {
		maxBody = DefaultMaxBody
	}
	h := &Handler{
		opts:     opts,
		mux:      http.NewServeMux(),
		lim:      lockout.New(),
		maxBody:  maxBody,
		stopping: make(chan struct{}),
	}
	h.registerRoutes()
	return h
}

func (h *Handler) registerRoutes() {
	// OpenAPI spec is static, zero-PII, and safe to read without auth (or with any token).
	h.mux.HandleFunc("GET /api/v1/openapi.json", h.handleOpenAPI)

	// Authenticated routes.
	h.mux.Handle("GET /api/v1/health", h.require(tokens.ScopeRead, h.handleHealth))
	h.mux.Handle("GET /api/v1/skill.md", h.require(tokens.ScopeRead, h.handleSkillMD))

	h.mux.Handle("GET /api/v1/workflows", h.require(tokens.ScopeRead, h.handleListWorkflows))
	h.mux.Handle("POST /api/v1/workflows", h.require(tokens.ScopeEdit, h.handleCreateWorkflow))
	h.mux.Handle("POST /api/v1/workflows/validate", h.require(tokens.ScopeRead, h.handleValidateWorkflow))
	h.mux.Handle("GET /api/v1/workflows/{slug}", h.require(tokens.ScopeRead, h.handleGetWorkflow))
	h.mux.Handle("PUT /api/v1/workflows/{slug}", h.require(tokens.ScopeEdit, h.handlePutWorkflow))
	h.mux.Handle("DELETE /api/v1/workflows/{slug}", h.require(tokens.ScopeEdit, h.handleDeleteWorkflow))
	h.mux.Handle("POST /api/v1/workflows/{slug}/validate", h.require(tokens.ScopeRead, h.handleValidateWorkflow))
	h.mux.Handle("POST /api/v1/workflows/{slug}/dry-run", h.require(tokens.ScopeRead, h.handleDryRunWorkflow))
	h.mux.Handle("POST /api/v1/workflows/{slug}/run", h.require(tokens.ScopeRun, h.handleRunWorkflow))
	h.mux.Handle("POST /api/v1/workflows/{slug}/runs", h.require(tokens.ScopeRun, h.handleRunWorkflow))
	h.mux.Handle("POST /api/v1/workflows/{slug}/pause", h.require(tokens.ScopeEdit, h.handlePauseWorkflow))
	h.mux.Handle("POST /api/v1/workflows/{slug}/resume", h.require(tokens.ScopeEdit, h.handleResumeWorkflow))

	h.mux.Handle("GET /api/v1/runs", h.require(tokens.ScopeRead, h.handleListRuns))
	h.mux.Handle("GET /api/v1/runs/{id}", h.require(tokens.ScopeRead, h.handleGetRun))
	h.mux.Handle("POST /api/v1/runs/{id}/rerun", h.require(tokens.ScopeRun, h.handleRerun))
	h.mux.Handle("POST /api/v1/runs/{id}/cancel", h.require(tokens.ScopeRun, h.handleCancelRun))

	h.mux.Handle("GET /api/v1/events", h.require(tokens.ScopeRead, h.handleEvents))

	h.mux.Handle("GET /api/v1/secrets", h.require(tokens.ScopeRead, h.handleListSecrets))
	h.mux.Handle("GET /api/v1/mcp-servers", h.require(tokens.ScopeRead, h.handleListMCPServers))
	h.mux.Handle("GET /api/v1/mcp-servers/{name}/tools", h.require(OnlineScope, h.handleListMCPTools)) // it starts the server
	h.mux.Handle("GET /api/v1/agents", h.require(tokens.ScopeRead, h.handleListAgents))

	h.mux.Handle("GET /api/v1/tokens", h.require(tokens.ScopeAdmin, h.handleListTokens))
	h.mux.Handle("POST /api/v1/tokens", h.require(tokens.ScopeAdmin, h.handleCreateToken))
	h.mux.Handle("DELETE /api/v1/tokens/{id}", h.require(tokens.ScopeAdmin, h.handleRevokeToken))

	// Fallback for unknown /api/v1/* paths returns RFC 9457 404.
	h.mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, http.StatusNotFound, "NOT_FOUND", "Not found", fmt.Sprintf("no endpoint %s %s", r.Method, r.URL.Path), nil)
	})
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	h.mux.ServeHTTP(w, r)
}

// require authenticates the request and enforces the minimum scope.
// Valid authenticated concurrent bursts NEVER hit lockout: only failed
// auth attempts increment the IP lockout counter.
func (h *Handler) require(scope tokens.Scope, next func(http.ResponseWriter, *http.Request, tokens.Principal)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.authenticate(w, r)
		if !ok {
			return
		}
		if !p.HasScope(scope) {
			writeProblem(w, http.StatusForbidden, "FORBIDDEN", "Forbidden",
				fmt.Sprintf("token %q lacks required scope %q", p.Name, scope), nil)
			return
		}
		next(w, r.WithContext(wfiles.WithActor(r.Context(), p.FiredBy())), p)
	})
}

func (h *Handler) authenticate(w http.ResponseWriter, r *http.Request) (tokens.Principal, bool) {
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		if h.opts.OpenLoopback && isLocalRequest(r) {
			return tokens.AdminPrincipal("loopback"), true
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeProblem(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized", "missing Authorization: Bearer token", nil)
		return tokens.Principal{}, false
	}

	addr := lockout.ClientAddr(r, h.opts.TrustProxy)
	now := h.opts.Now()
	scheme, rawTok, ok := strings.Cut(authHeader, " ")
	// A right scoped token gets in without the wrong-token brake, so other
	// clients' wrong tokens from this address never slow it.
	if ok && strings.EqualFold(scheme, "Bearer") {
		if p, valid := h.opts.Auth.AuthenticateScoped(strings.TrimSpace(rawTok), now); valid {
			return p, true
		}
	}
	if wait := h.lim.Wait(addr, now); wait > 0 {
		secs := max(int(wait.Round(time.Second)/time.Second), 1)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeProblem(w, http.StatusTooManyRequests, "RATE_LIMITED", "Too many failed auth attempts",
			fmt.Sprintf("too many wrong tokens from this address; try again in %ds", secs), nil)
		return tokens.Principal{}, false
	}

	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(rawTok) == "" {
		h.lim.Fail(addr, now)
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeProblem(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized", "invalid Authorization header; expected Bearer <token>", nil)
		return tokens.Principal{}, false
	}

	if h.opts.Auth == nil {
		h.lim.Fail(addr, now)
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeProblem(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized", "bearer authentication is not configured", nil)
		return tokens.Principal{}, false
	}

	p, valid := h.opts.Auth.Authenticate(strings.TrimSpace(rawTok), now)
	if !valid {
		h.lim.Fail(addr, now)
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeProblem(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized", "invalid or expired token", nil)
		return tokens.Principal{}, false
	}
	// A right token clears nothing: the wrong ones another client sent from
	// this address still count.
	return p, true
}

func isLocalRequest(r *http.Request) bool {
	if !localHost(r.Host) {
		return false
	}
	for k := range r.Header {
		if k == "Forwarded" || strings.HasPrefix(k, "X-Forwarded-") {
			return false
		}
	}
	return true
}

func localHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
		if strings.HasPrefix(hostport, "[") {
			host = "[" + h + "]"
		}
	}
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "[::1]":
		return true
	}
	return false
}

func (h *Handler) redactor() *secrets.Redactor {
	if h.opts.Service == nil {
		return secrets.NewRedactor(nil)
	}
	return secrets.NewRedactor(h.opts.Service.Secrets())
}

// Problem is an RFC 9457 application/problem+json error response.
type Problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
	Code   string `json:"code,omitempty"`
	Errors any    `json:"errors,omitempty"`
}

func writeProblem(w http.ResponseWriter, status int, code, title, detail string, errs any) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Problem{
		Type:   "https://onq.dev/problems/" + strings.ToLower(strings.ReplaceAll(code, "_", "-")),
		Title:  title,
		Status: status,
		Detail: detail,
		Code:   code,
		Errors: errs,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (h *Handler) decodeBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	lr := io.LimitReader(r.Body, h.maxBody+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return err
	}
	if int64(len(b)) > h.maxBody {
		return fmt.Errorf("request body exceeds %d bytes", h.maxBody)
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	return json.Unmarshal(b, dst)
}

func parseLimit(r *http.Request, def, maxVal int) int {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func parseCursorInt64(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid cursor %q", raw)
	}
	return v, nil
}
