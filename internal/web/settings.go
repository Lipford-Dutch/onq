package web

import (
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

type mcpServerRow struct {
	Name      string
	Transport string
	Target    string // command joined with spaces, or URL; secrets stay as ${secrets.<name>}
}

type agentRow struct {
	Name   string
	Kind   string // "command" or "url"
	Target string // command joined with spaces, or URL; secrets stay as ${secrets.<name>}
	Model  string // model name for url agents; empty for command agents
}

type settingsPage struct {
	CanWriteSecrets bool
	base
	Version       string
	DataDir       string
	ConfigFile    string
	SecretsFile   string
	Listen        string
	MaxRuns       int
	MaxQueue      int
	ShutdownGrace string
	TrustProxy    bool
	Access        string
	DocsURL       string
	MCPServers    []mcpServerRow
	Agents        []agentRow
	SecretNames   []string
}

// settings is GET /settings: server, MCP, and secret-name facts.
func (s *server) settings(w http.ResponseWriter, r *http.Request) {
	st := s.Settings
	dataDir := s.dataDir()
	version := s.clean(st.Version)
	if version == "" {
		version = "dev"
	}
	listen := s.clean(st.Listen)
	if listen == "" {
		listen = config.DefaultListen
	}
	maxRuns := st.MaxRuns
	if maxRuns == 0 {
		maxRuns = config.DefaultMaxRuns
	}
	maxQueue := st.MaxQueue
	if maxQueue == 0 {
		maxQueue = config.DefaultMaxQueue
	}
	grace := st.ShutdownGrace
	if grace == 0 {
		grace = config.DefaultShutdownGrace
	}
	access := s.clean(st.Access)
	if s.accounts().Len() > 0 {
		access = "accounts (users.yaml)"
		if s.Password != "" {
			access += "; the shared password (web_password) is retired"
		}
	} else if access == "" {
		if s.Password != "" {
			access = "password (web_password)"
		} else {
			access = "open on loopback only"
		}
	}

	names := make([]string, 0, len(st.MCPServers))
	for n := range st.MCPServers {
		names = append(names, n)
	}
	sort.Strings(names)
	var servers []mcpServerRow
	for _, n := range names {
		srv := st.MCPServers[n]
		target := srv.URL
		if srv.Transport() == "stdio" {
			target = strings.Join(srv.Command, " ")
		}
		servers = append(servers, mcpServerRow{
			Name:      s.clean(n),
			Transport: srv.Transport(),
			Target:    s.clean(target),
		})
	}

	agentNames := make([]string, 0, len(st.Agents))
	for n := range st.Agents {
		agentNames = append(agentNames, n)
	}
	sort.Strings(agentNames)
	var agents []agentRow
	for _, n := range agentNames {
		ag := st.Agents[n]
		target := ag.URL
		if ag.Kind() == "command" {
			target = strings.Join(ag.Command, " ")
		}
		agents = append(agents, agentRow{
			Name:   s.clean(n),
			Kind:   ag.Kind(),
			Target: s.clean(target),
			Model:  s.clean(ag.Model),
		})
	}

	var secretNames []string
	if st.SecretNames != nil {
		raw := st.SecretNames()
		secretNames = make([]string, len(raw))
		for i, n := range raw {
			secretNames[i] = s.clean(n)
		}
		sort.Strings(secretNames)
	}

	p := settingsPage{
		CanWriteSecrets: st.SecretPath != "",
		base:            s.base(w, r, "settings"),
		Version:         version,
		DataDir:         dataDir,
		ConfigFile:      s.clean(filepath.Join(dataDir, config.FileName)),
		SecretsFile:     s.clean(filepath.Join(dataDir, secrets.FileName)),
		Listen:          listen,
		MaxRuns:         maxRuns,
		MaxQueue:        maxQueue,
		ShutdownGrace:   grace.String(),
		TrustProxy:      st.TrustProxy || s.TrustProxy,
		Access:          access,
		DocsURL:         s.docsURL(),
		MCPServers:      servers,
		Agents:          agents,
		SecretNames:     secretNames,
	}
	s.page(w, http.StatusOK, "settings", p)
}

// changeSecret only accepts form body fields. Never reflect submitted text or file errors.
func (s *server) changeSecret(w http.ResponseWriter, r *http.Request) {
	name, action, value := r.PostFormValue("name"), r.PostFormValue("action"), r.PostFormValue("value")
	if !secrets.ValidName(name) || (action != "delete" && action != "set") || (action == "set" && len(value) < secrets.MinLength) {
		http.Error(w, "Use a lowercase secret name and at least eight bytes for a new value.", http.StatusBadRequest)
		return
	}
	s.secretMu.Lock()
	defer s.secretMu.Unlock()
	if s.Settings.SecretPath == "" {
		http.Error(w, "Secret changes unavailable.", http.StatusServiceUnavailable)
		return
	}
	var err error
	if action == "set" {
		err = secrets.SetInFile(s.Settings.SecretPath, name, value)
	} else {
		_, err = secrets.RemoveFromFile(s.Settings.SecretPath, name)
	}
	if errors.Is(err, secrets.ErrBusy) {
		http.Error(w, "Another onq is changing the secrets file; try again.", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.Error(w, "Could not update the secrets file.", http.StatusInternalServerError)
		return
	}
	if reload := s.Settings.AfterSecretChange; reload != nil {
		reload()
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}
