// Package config loads config.yaml from the data folder. Unknown keys are
// errors, so a typo is never silently ignored.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v4"
)

// FileName is the config file inside the data folder.
const FileName = "config.yaml"

// Notification identifies an outbound webhook and the name of its signing secret.
type Notification struct {
	URL       string   `yaml:"url"`
	SecretRef string   `yaml:"secret_ref"`
	Events    []string `yaml:"events"`
}

type Config struct {
	GitCommitOnSave bool                 `yaml:"git_commit_on_save"`
	Notifications   []Notification       `yaml:"notifications"`
	Network         Network              `yaml:"network"`
	MCPServers      map[string]MCPServer `yaml:"mcp_servers"` // M4: the MCP servers steps may call
	Agents          map[string]Agent     `yaml:"agents"`      // the agents agent steps may ask

	// M3: serve. Zero values mean the defaults below.
	Listen        string `yaml:"listen"`         // the address serve listens on
	MaxRuns       int    `yaml:"max_runs"`       // how many runs execute at once
	MaxQueue      int    `yaml:"max_queue"`      // how many firings of one workflow may wait
	ShutdownGrace string `yaml:"shutdown_grace"` // how long running steps get to finish on stop

	Retention Retention `yaml:"retention"` // which runs serve deletes from the history

	// M5: the web UI. Set only when a reverse proxy in front of serve sets
	// X-Forwarded-Proto and X-Forwarded-For; serve then trusts them.
	TrustProxy bool   `yaml:"trust_proxy"`
	DocsURL    string `yaml:"docs_url"` // M7: where Docs in the web UI opens
}

// Retention is how much run history to keep. Zero values keep every run.
type Retention struct {
	MaxAge  string `yaml:"max_age"`               // runs that started longer ago are deleted
	MaxRuns int    `yaml:"max_runs_per_workflow"` // of each workflow, only this many of the newest are kept
}

// Age is max_age; 0 when it is not set.
func (r Retention) Age() time.Duration {
	d, _ := ParseAge(r.MaxAge)
	return d
}

// On reports whether any run is to be deleted.
func (r Retention) On() bool { return r.Age() > 0 || r.MaxRuns > 0 }

// ParseAge reads how old a run may be: days like 30d, or a duration like
// 12h or 90m.
func ParseAge(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days < 1 || days > 36500 {
			return 0, fmt.Errorf("%q is not a number of days; write it like 30d", s)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%q is not an age; write it like 30d or 12h", s)
	}
	return d, nil
}

// ParseExpiry accepts a positive duration or an absolute token expiry.
func ParseExpiry(raw string, now time.Time) (time.Time, error) {
	if d, err := ParseAge(raw); err == nil {
		return now.Add(d), nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	return t.UTC(), err
}

// Load reads dir/config.yaml. A missing file is the default config.
func Load(dir string) (Config, error) {
	var c Config
	b, err := os.ReadFile(filepath.Join(dir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return c, fmt.Errorf("%s: %v", FileName, err)
	}
	for i, t := range c.Notifications {
		u, err := url.Parse(t.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") || strings.TrimSpace(t.SecretRef) == "" {
			return c, fmt.Errorf("config.yaml: notifications[%d] requires an HTTP(S) URL without credentials and a secret_ref", i)
		}
		for _, event := range t.Events {
			switch event {
			case "run.started", "run.failed", "run.succeeded", "run.cancelled":
			default:
				return c, fmt.Errorf("config.yaml: notifications[%d] has an unknown event", i)
			}
		}
	}
	if err := c.Network.validate(); err != nil {
		return c, fmt.Errorf("%s: %v", FileName, err)
	}
	if err := checkMCPServers(c.MCPServers); err != nil {
		return c, fmt.Errorf("%s: %v", FileName, err)
	}
	if len(c.MCPServers) > 0 {
		tr := c.Network.client().Transport
		for name, s := range c.MCPServers {
			if s.URL != "" {
				s.transport = tr
				c.MCPServers[name] = s
			}
		}
	}
	if err := checkAgents(c.Agents); err != nil {
		return c, fmt.Errorf("%s: %v", FileName, err)
	}
	if err := c.checkServe(); err != nil {
		return c, fmt.Errorf("%s: %v", FileName, err)
	}
	return c, nil
}

// Defaults for serve (M3).
const (
	DefaultListen        = "127.0.0.1:8377"
	DefaultMaxRuns       = 8
	DefaultMaxQueue      = 100
	DefaultShutdownGrace = 30 * time.Second
	DefaultDocsURL       = "https://lipfordutch.com/onq/docs/"
)

func (c *Config) checkServe() error {
	if c.MaxRuns < 0 {
		return fmt.Errorf("max_runs: must be 1 or more")
	}
	if c.MaxQueue < 0 {
		return fmt.Errorf("max_queue: must be 1 or more")
	}
	if c.ShutdownGrace != "" {
		if d, err := time.ParseDuration(c.ShutdownGrace); err != nil || d < 0 {
			return fmt.Errorf("shutdown_grace: %q is not a duration; write it like 30s or 2m", c.ShutdownGrace)
		}
	}
	if c.Retention.MaxAge != "" {
		if _, err := ParseAge(c.Retention.MaxAge); err != nil {
			return fmt.Errorf("retention.max_age: %v", err)
		}
	}
	if c.Retention.MaxRuns < 0 {
		return fmt.Errorf("retention.max_runs_per_workflow: must be 1 or more")
	}
	if c.DocsURL != "" {
		u, err := url.Parse(c.DocsURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("docs_url: %q is not an http or https URL", c.DocsURL)
		}
	}
	return nil
}

// ListenAddr is listen, or DefaultListen.
func (c Config) ListenAddr() string {
	if c.Listen == "" {
		return DefaultListen
	}
	return c.Listen
}

// Runs is max_runs, or DefaultMaxRuns.
func (c Config) Runs() int {
	if c.MaxRuns == 0 {
		return DefaultMaxRuns
	}
	return c.MaxRuns
}

// Queue is max_queue, or DefaultMaxQueue.
func (c Config) Queue() int {
	if c.MaxQueue == 0 {
		return DefaultMaxQueue
	}
	return c.MaxQueue
}

// Grace is shutdown_grace, or DefaultShutdownGrace.
func (c Config) Grace() time.Duration {
	d, err := time.ParseDuration(c.ShutdownGrace)
	if err != nil {
		return DefaultShutdownGrace
	}
	return d
}

// Docs is docs_url, or DefaultDocsURL.
func (c Config) Docs() string {
	if c.DocsURL == "" {
		return DefaultDocsURL
	}
	return c.DocsURL
}
