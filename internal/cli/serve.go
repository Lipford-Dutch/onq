package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/mcpserver"
	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/users"
	"github.com/Lipford-Dutch/onq/internal/web"
)

func init() { Register("serve", runServe) }

// runServe runs the triggers and the HTTP server until SIGINT or SIGTERM.
func runServe(c *Context) int {
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	return c.serve(sigs)
}

// serve is runServe with the signals passed in, so tests can stop it. The
// first signal stops it cleanly; a second exits at once.
func (c *Context) serve(sigs <-chan os.Signal) int {
	var listen string
	var stopOnEOF bool
	args, err := c.Parse("serve", func(fs *flag.FlagSet) {
		fs.BoolVar(&stopOnEOF, "stop-on-stdin-eof", false, "shut down gracefully when stdin closes")
		fs.StringVar(&listen, "listen", "", "the address to listen on (default: listen in config.yaml, else "+config.DefaultListen+")")
	})
	if err != nil || len(args) > 0 {
		return usage(c, "serve [--listen <addr>] [--stop-on-stdin-eof]")
	}
	dir := c.DataDir()
	if _, code := c.workflowFiles(); code != exit.OK {
		return code
	}
	cfg, err := config.Load(dir)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Invalid
	}
	if listen == "" {
		listen = cfg.ListenAddr()
	}
	unlock, err := lockDataDir(dir)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	defer unlock()
	sec, code := c.Secrets()
	if code != exit.OK {
		return code
	}
	db, code := c.openHistory()
	if code != exit.OK {
		return code
	}
	defer db.Close()
	if err := db.ReapOwn(); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	// An Idempotency-Key whose request died before firing its run (a crash)
	// would hold the key; none of this serve's requests is going yet.
	if err := db.DropUnstartedIdempotency(); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	base, err := notify.With(context.Background(), cfg, sec)
	if err != nil {
		fmt.Fprintln(c.Env.Stderr, err)
		return exit.Invalid
	}
	defer notify.Wait(base)
	m := mcp.NewManager(cfg.MCPServers, sec)
	defer m.Close()
	log := triggers.NewLogger(c.Env.Stderr, secrets.NewRedactor(sec))
	svc := triggers.New(triggers.Options{
		Dir: filepath.Join(dir, workflowsDir), DB: db, MCP: m, Log: log,
		Base:    steps.WithAgents(steps.WithUploadDir(base, filepath.Join(dir, "uploads")), cfg.Agents),
		Secrets: sec, SecretsFile: c.secretsPath(), LoadSecrets: c.loadSecrets,
		EngineClock: c.clock(), MaxRuns: cfg.Runs(), MaxQueue: cfg.Queue(),
	})
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	accounts, err := users.OpenLive(filepath.Join(dir, users.FileName))
	if err != nil {
		ln.Close()
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	accounts.OnReload = func(err error) {
		if err != nil {
			log.Log("users-invalid", "error", err.Error())
			return
		}
		log.Log("users-reloaded")
	}
	tokLive, err := tokens.OpenLive(filepath.Join(dir, tokens.FileName))
	if err != nil {
		ln.Close()
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	for _, name := range tokLive.Current().AdminWithWorkflows() {
		log.Log("token-workflows-ignored", "token", name, "note", "an admin token is never limited to workflows, so its workflows list is not used; it is allowed all of them")
	}
	tokLive.OnReload = func(err error) {
		if err != nil {
			log.Log("tokens-invalid", "error", err.Error())
			return
		}
		log.Log("tokens-reloaded")
	}
	tokAuth := &tokens.Authenticator{
		Live: tokLive,
		LegacyToken: func() string {
			v, _ := svc.Secrets().Get(mcpToken)
			return v
		},
	}
	password, _ := sec.Get(webPassword)
	mode, problem := webAccess(ln.Addr(), password, cfg.TrustProxy, accounts.Current().Len(), accounts.Retired())
	if problem != "" {
		ln.Close()
		fmt.Fprint(c.Env.Stderr, problem)
		return exit.Error
	}
	if accounts.Retired() && accounts.Current().Len() == 0 {
		log.Log("users-empty", "note", "users.yaml has no accounts and web_password is retired; add an account with: onq users add <name>")
	}
	servedBackend := mcpserver.NewServedBackend(db, svc, cfg.MCPServers, func(ctx context.Context, _ secrets.Store) (context.Context, func(), error) {
		return steps.WithAgents(cfg.WithNetwork(ctx), cfg.Agents), nil, nil
	})
	servedBackend.SetMCP(m)
	servedBackend.SetAgents(cfg.Agents)
	servedBackend.SetDocsURL(cfg.Docs())
	if cfg.GitCommitOnSave {
		servedBackend.Files().EnableGit(c.Env.Stderr)
		if warn := servedBackend.Files().GitSecretsWarning(context.Background()); warn != "" {
			log.Log("git-warning", "note", warn)
		}
	}
	// Every writer (the browser editor, /api/v1, /mcp) refuses a webhook
	// path another workflow listens on, before anything is written.
	servedBackend.Files().SetWebhookConflict(svc.WebhookConflict)
	fromServe := &web.Served{DB: db, Service: svc, Files: servedBackend.Files()}
	ui := web.New(web.Options{
		History: fromServe, Workflows: fromServe, Editor: fromServe, Runner: fromServe, Redactor: fromServe,
		Users: accounts, Tokens: tokLive, Password: password, TrustProxy: cfg.TrustProxy,
		NeedLogin: !isLoopback(ln.Addr()) || cfg.TrustProxy,
		Settings: web.Settings{
			SecretPath:        c.secretsPath(),
			AfterSecretChange: svc.Scan,
			Version:           c.Env.Version,
			DataDir:           dir,
			Listen:            ln.Addr().String(),
			MaxRuns:           cfg.Runs(),
			MaxQueue:          cfg.Queue(),
			ShutdownGrace:     cfg.Grace(),
			TrustProxy:        cfg.TrustProxy,
			Access:            webAccessLabel(mode),
			DocsURL:           cfg.Docs(),
			MCPServers:        cfg.MCPServers,
			Agents:            cfg.Agents,
			Retention:         cfg.Retention,
			Network:           cfg.Network,
			Notifications:     cfg.Notifications,
			GitCommitOnSave:   cfg.GitCommitOnSave,
			SecretNames:       func() []string { return svc.Secrets().Names() },
		},
	})
	apiHandler := api.New(api.Options{
		Version:      c.Env.Version,
		DocsURL:      cfg.Docs(),
		DB:           db,
		Service:      svc,
		Files:        servedBackend.Files(),
		MCP:          m,
		MCPServers:   cfg.MCPServers,
		Agents:       cfg.Agents,
		Tokens:       tokLive,
		Auth:         tokAuth,
		OpenLoopback: mode == webOpen,
		TrustProxy:   cfg.TrustProxy,
	})
	mcpMode := "off"
	if tokAuth.Enabled() {
		mcpMode = "on"
	}
	mcpHandler := mcpserver.NewHTTPHandler(
		servedBackend,
		mcpserver.HTTPOptions{
			Auth: tokAuth, TrustProxy: cfg.TrustProxy, Version: c.Env.Version,
		},
	)
	srv := newHTTPServer(newMux(svc, c.Env.Version, ui, mcpHandler, apiHandler))
	svc.Start()
	pruneCtx, stopPruning := context.WithCancel(context.Background())
	pruned := make(chan struct{})
	go func() {
		defer close(pruned)
		keepPruned(pruneCtx, db, cfg.Retention, log)
	}()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	h := svc.Health()
	log.Log("listening", "addr", ln.Addr(), "version", c.Env.Version, "workflows", h.Workflows, "invalid", h.Invalid, "web", mode, "mcp", mcpMode)

	code = exit.OK
	var eof chan struct{}
	if stopOnEOF {
		eof = make(chan struct{})
		go func() { _, _ = io.Copy(io.Discard, c.Env.Stdin); close(eof) }()
	}
	select {
	case <-eof:
		log.Log("stopping", "signal", "stdin-eof", "grace", cfg.Grace())
	case sig := <-sigs:
		log.Log("stopping", "signal", sig, "grace", cfg.Grace())
	case err := <-served:
		log.Log("server-failed", "error", err)
		code = exit.Error
	}
	go func() {
		if sig, ok := <-sigs; ok {
			log.Log("killed", "signal", sig)
			// Cancelled runs kill their programs and the MCP servers are
			// stopped before the exit, so nothing is left running behind.
			svc.Runner().Kill()
			killed := make(chan struct{})
			go func() {
				svc.Runner().Wait()
				m.Close()
				close(killed)
			}()
			select {
			case <-killed:
			case <-time.After(killGrace):
			}
			os.Exit(exit.Error)
		}
	}()
	stopPruning()
	// Open event streams end and run waits answer now, so they do not hold
	// up the HTTP shutdown; the runs are stopped alongside it, so the whole
	// stop takes shutdown_grace, not that plus the HTTP wait.
	apiHandler.Stop()
	httpDone := make(chan struct{})
	go func() {
		defer close(httpDone)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(ctx) // no new webhooks; those being read finish
	}()
	svc.Stop(cfg.Grace())
	<-httpDone
	<-pruned
	m.Close()
	log.Log("stopped")
	return code
}

// killGrace is how long a second signal waits for the cancelled runs'
// programs and the MCP servers to be killed before serve exits.
const killGrace = 3 * time.Second

// loadSecrets reads the secrets again, for serve when the file changes.
func (c *Context) loadSecrets() (secrets.Store, error) {
	var environ []string
	if c.Env.Environ != nil {
		environ = c.Env.Environ()
	}
	s, _, err := secrets.Load(c.secretsPath(), environ)
	return s, err
}

// webPassword is the secret that holds the web UI's password.
const webPassword = "web_password"

// mcpToken is the secret that enables POST /mcp with Bearer auth.
const mcpToken = "mcp_token"

// Web access modes, as the listening log line names them.
const (
	webAccounts   = "accounts"      // every page asks for an account's name and password
	webPassworded = "password"      // every page asks for the password
	webOpen       = "open-loopback" // no login: only this machine can reach it
)

// webAccess decides who may open the web UI. Accounts, once there is one,
// protect every page whatever the address, and so does a password when
// there is no account, since a tunnel or a proxy on this machine reaches a
// loopback address for the whole internet. With neither the UI is open
// only when serve listens on loopback and no proxy is trusted (and the UI
// then refuses requests that did not come straight from this machine, as
// web.New does for any open UI); otherwise problem is the message that stops serve from starting.
func webAccess(addr net.Addr, password string, trustProxy bool, accounts int, retired bool) (mode, problem string) {
	if accounts > 0 || retired {
		return webAccounts, ""
	}
	if password != "" {
		return webPassworded, ""
	}
	set := fmt.Sprintf("Add an account with: onq users add <name>, or set a shared password with: onq secrets set %s (or the variable %s)", webPassword, secrets.EnvName(webPassword))
	if !isLoopback(addr) {
		return "", fmt.Sprintf("onq: serve listens on %s, beyond this machine, so the web UI needs a password or an account and has neither.\n%s; or listen on 127.0.0.1.\n", addr, set)
	}
	if trustProxy {
		return "", fmt.Sprintf("onq: trust_proxy is set, so requests arrive through a proxy from elsewhere and the web UI needs a password or an account; it has neither.\n%s; or remove trust_proxy from config.yaml.\n", set)
	}
	return webOpen, ""
}

// webAccessLabel turns the log mode into the text shown on /settings.
func webAccessLabel(mode string) string {
	switch mode {
	case webAccounts:
		return "accounts (users.yaml)"
	case webPassworded:
		return "password (web_password)"
	}
	return "open on loopback only"
}

// isLoopback reports whether a listener's address reaches this machine only.
func isLoopback(a net.Addr) bool {
	t, ok := a.(*net.TCPAddr)
	return ok && t.IP.IsLoopback()
}

// newHTTPServer is serve's HTTP server, with limits on how long a slow or
// idle client may hold a connection.
func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// newMux is serve's one router: the webhooks, /api/v1, discovery endpoints,
// /mcp and /healthz, outside the login and form checks, and the web UI at / for everything else.
func newMux(svc *triggers.Service, version string, ui, mcpHandler http.Handler, apiHandler *api.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	if ui != nil {
		mux.Handle("/", ui)
	}
	mux.Handle("/hooks/", svc.Hooks())
	if apiHandler != nil {
		mux.Handle("/api/v1/", apiHandler)
		mux.Handle("GET /metrics", apiHandler.Metrics())
		mux.HandleFunc("GET /llms.txt", apiHandler.HandleLLMsTxt)
		mux.HandleFunc("GET /.well-known/onq.json", apiHandler.HandleWellKnown)
	}
	if mcpHandler != nil {
		mux.Handle("/mcp", mcpHandler)
	} else {
		mux.HandleFunc("/mcp", http.NotFound)
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		h := svc.Health()
		status := "ok"
		if h.Invalid > 0 || h.PollErrors > 0 {
			status = "degraded"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"ok":          true,
			"status":      status,
			"version":     version,
			"workflows":   h.Workflows,
			"paused":      h.Paused,
			"invalid":     h.Invalid,
			"poll_errors": h.PollErrors,
		})
	})
	return mux
}
