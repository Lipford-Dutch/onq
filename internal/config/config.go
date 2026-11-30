// Package config loads config.yaml from the data folder. Unknown keys are
// errors, so a typo is never silently ignored.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	yaml "go.yaml.in/yaml/v4"
)

// FileName is the config file inside the data folder.
const FileName = "config.yaml"

// Config is config.yaml. Later milestones add sections.
type Config struct {
	MCPServers map[string]MCPServer `yaml:"mcp_servers"` // M4: the MCP servers steps may call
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
	return c, nil
}
