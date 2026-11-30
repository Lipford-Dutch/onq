package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/triggers"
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
	args, err := c.Parse("serve", func(fs *flag.FlagSet) {
		fs.StringVar(&listen, "listen", "", "the address to listen on (default: listen in config.yaml, else "+config.DefaultListen+")")
	})
	if err != nil || len(args) > 0 {
		return usage(c, "serve [--listen <addr>]")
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
	m := mcp.NewManager(cfg.MCPServers, sec)
	defer m.Close()
	log := triggers.NewLogger(c.Env.Stderr, secrets.NewRedactor(sec))
	svc := triggers.New(triggers.Options{
		Dir: filepath.Join(dir, workflowsDir), DB: db, MCP: m, Log: log,
		Secrets: sec, SecretsFile: c.secretsPath(), LoadSecrets: c.loadSecrets,
		EngineClock: c.clock(), MaxRuns: cfg.Runs(), MaxQueue: cfg.Queue(),
	})
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	srv := &http.Server{Handler: newMux(svc, c.Env.Version), ReadHeaderTimeout: 10 * time.Second}
	svc.Start()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	h := svc.Health()
	log.Log("listening", "addr", ln.Addr(), "version", c.Env.Version, "workflows", h.Workflows, "invalid", h.Invalid)

	code = exit.OK
	select {
	case sig := <-sigs:
		log.Log("stopping", "signal", sig, "grace", cfg.Grace())
	case err := <-served:
		log.Log("server-failed", "error", err)
		code = exit.Error
	}
	go func() {
		if sig, ok := <-sigs; ok {
			log.Log("killed", "signal", sig)
			svc.Runner().Kill()
			os.Exit(exit.Error)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	srv.Shutdown(ctx) // no new webhooks; those being read finish
	cancel()
	svc.Stop(cfg.Grace())
	m.Close()
	log.Log("stopped")
	return code
}

// loadSecrets reads the secrets again, for serve when the file changes.
func (c *Context) loadSecrets() (secrets.Store, error) {
	var environ []string
	if c.Env.Environ != nil {
		environ = c.Env.Environ()
	}
	s, _, err := secrets.Load(c.secretsPath(), environ)
	return s, err
}

// newMux is serve's one router. It holds the webhooks and /healthz; the
// web UI adds its routes here.
func newMux(svc *triggers.Service, version string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/hooks/", svc.Hooks())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		h := svc.Health()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "version": version, "workflows": h.Workflows, "invalid": h.Invalid})
	})
	return mux
}
