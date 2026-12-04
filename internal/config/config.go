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
	"time"

	yaml "go.yaml.in/yaml/v4"
)

// FileName is the config file inside the data folder.
const FileName = "config.yaml"

// Config is config.yaml. Later milestones add sections.
type Config struct {
	MCPServers map[string]MCPServer `yaml:"mcp_servers"` // M4: the MCP servers steps may call
	Agents     map[string]Agent     `yaml:"agents"`      // the agents agent steps may ask

	// M3: serve. Zero values mean the defaults below.
	Listen        string `yaml:"listen"`         // the address serve listens on
	MaxRuns       int    `yaml:"max_runs"`       // how many runs execute at once
	MaxQueue      int    `yaml:"max_queue"`      // how many firings of one workflow may wait
	ShutdownGrace string `yaml:"shutdown_grace"` // how long running steps get to finish on stop

	// M5: the web UI. Set only when a reverse proxy in front of serve sets
	// X-Forwarded-Proto and X-Forwarded-For; serve then trusts them.
	TrustProxy bool   `yaml:"trust_proxy"`
	DocsURL    string `yaml:"docs_url"` // M7: where Docs in the web UI opens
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
	if err := checkMCPServers(c.MCPServers); err != nil {
		return c, fmt.Errorf("%s: %v", FileName, err)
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
