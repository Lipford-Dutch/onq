package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/out"
)

func init() { Register("healthcheck", runHealthcheck) }

// healthcheckTimeout bounds the whole probe, so a hung serve fails the
// check instead of hanging it.
const healthcheckTimeout = 5 * time.Second

// runHealthcheck asks a running serve for /healthz and exits 0 when it
// answers 200 with "ok": true, else 1. It needs no shell and no curl, so the
// Docker image's HEALTHCHECK can run it on distroless.
func runHealthcheck(c *Context) int {
	var listen string
	args, err := c.Parse("healthcheck", func(fs *flag.FlagSet) {
		fs.StringVar(&listen, "listen", "", "the address serve listens on (default: listen in config.yaml, else "+config.DefaultListen+")")
	})
	if err != nil || len(args) > 0 {
		return usage(c, "healthcheck [--listen <addr> | --url <server-url> | --profile <name>]")
	}
	if listen != "" && (strings.TrimSpace(c.URLFlag) != "" || strings.TrimSpace(c.ProfileFlag) != "") {
		return usage(c, "healthcheck [--listen <addr> | --url <server-url> | --profile <name>]")
	}
	if code, bad := c.checkTargetConflict(nil); bad {
		return code
	}
	targetURL := ""
	if listen == "" {
		rc, isRemote, code := c.remoteClient()
		if code != exit.OK {
			return code
		}
		if isRemote {
			targetURL = strings.TrimSuffix(rc.baseURL, "/") + "/healthz"
		}
	}
	if targetURL == "" {
		if listen == "" {
			cfg, err := config.Load(c.DataDir())
			if err != nil {
				fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
				return exit.Invalid
			}
			listen = cfg.ListenAddr()
		}
		u, err := healthzURL(listen)
		if err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
			return exit.Usage
		}
		targetURL = u
	}
	displayURL := redactURL(targetURL)
	client := &http.Client{Timeout: healthcheckTimeout}
	resp, err := client.Get(targetURL)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: unhealthy: %s\n", redactErrURL(err, targetURL))
		return exit.Error
	}
	defer resp.Body.Close()
	var h struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(c.Env.Stderr, "onq: unhealthy: %s answered %s\n", displayURL, out.Line(resp.Status))
		return exit.Error
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&h); err != nil || !h.OK {
		fmt.Fprintf(c.Env.Stderr, "onq: unhealthy: %s did not answer {\"ok\": true}\n", displayURL)
		return exit.Error
	}
	fmt.Fprintf(c.Env.Stdout, "healthy: onq %s at %s\n", out.Line(h.Version), displayURL)
	return exit.OK
}

// healthzURL is the /healthz address for a serve listening on listen. A
// listener on every address (0.0.0.0, ::, or no host) is asked on loopback.
func healthzURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("listen %q: %v", listen, err)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}
