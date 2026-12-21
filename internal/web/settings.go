package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/lockout"
	"github.com/Lipford-Dutch/onq/internal/out"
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

type secretRow struct {
	Name   string
	Source string
	InFile bool
	InEnv  bool
	UsedBy []secretUse
}

type missingSecretRow struct {
	Name   string
	UsedBy []secretUse
}

// secretUse is one thing that reads a secret: a workflow (Href set) or a
// part of config.yaml or serve itself, in plain words.
type secretUse struct {
	Label, Href string
}

type notificationRow struct {
	Target    string // scheme://host only; path/query secrets are never shown
	SecretRef string
	Events    string
}

type secretDeletePage struct {
	base
	Name          string
	SecretsFile   string
	InEnv         bool
	EnvName       string
	UsedBy        []secretUse
	Notifications bool // a notification signs with it: serve will not start without it
}

type settingsPage struct {
	CanWriteSecrets bool
	base
	Notice          string
	Problem         string
	Version         string
	DataDir         string
	ConfigFile      string
	SecretsFile     string
	Listen          string
	MaxRuns         int
	MaxQueue        int
	ShutdownGrace   string
	TrustProxy      bool
	Access          string
	DocsURL         string
	Retention       string
	Network         string
	GitCommitOnSave bool
	Lockout         string
	Notifications   []notificationRow
	MCPServers      []mcpServerRow
	Agents          []agentRow
	SecretNames     []string
	Secrets         []secretRow
	MissingSecrets  []missingSecretRow
}

var secretRefRE = regexp.MustCompile(`\$\{secrets\.([a-z][a-z0-9_]*)\}`)

func formatRetention(r config.Retention) string {
	var parts []string
	if r.MaxAge != "" {
		parts = append(parts, "max_age "+r.MaxAge)
	}
	if r.MaxRuns > 0 {
		parts = append(parts, fmt.Sprintf("max_runs_per_workflow %d", r.MaxRuns))
	}
	if len(parts) == 0 {
		return "keep all runs"
	}
	return strings.Join(parts, ", ")
}

func formatNetwork(n config.Network) string {
	allowPrivate := n.AllowPrivate == nil || *n.AllowPrivate
	blockMeta := n.BlockMetadata == nil || *n.BlockMetadata
	var parts []string
	if allowPrivate {
		parts = append(parts, "allow private addresses")
	} else {
		parts = append(parts, "block private addresses")
	}
	if blockMeta {
		parts = append(parts, "block cloud metadata addresses")
	} else {
		parts = append(parts, "allow cloud metadata addresses")
	}
	if len(n.AllowCIDRs) > 0 {
		cidrs := make([]string, len(n.AllowCIDRs))
		for i, c := range n.AllowCIDRs {
			cidrs[i] = c.String()
		}
		parts = append(parts, "allow "+strings.Join(cidrs, ", "))
	}
	if len(n.DenyCIDRs) > 0 {
		cidrs := make([]string, len(n.DenyCIDRs))
		for i, c := range n.DenyCIDRs {
			cidrs[i] = c.String()
		}
		parts = append(parts, "deny "+strings.Join(cidrs, ", "))
	}
	return strings.Join(parts, "; ")
}

func notificationTarget(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "(invalid URL)"
	}
	host := u.Hostname()
	// Some services put the secret in the subdomain: mask the leftmost label.
	if labels := strings.Split(host, "."); len(labels) >= 3 && net.ParseIP(host) == nil {
		host = "••••." + strings.Join(labels[1:], ".")
	}
	if port := u.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host
}

func (s *server) secretWorkflowRefs() map[string][]string {
	refs := map[string]map[string]bool{}
	addRef := func(secret, slug string) {
		if secret == "" || slug == "" {
			return
		}
		if refs[secret] == nil {
			refs[secret] = map[string]bool{}
		}
		refs[secret][slug] = true
	}
	files, err := s.Workflows.Workflows()
	if err != nil {
		return nil
	}
	for _, f := range files {
		slug := ""
		if f.Workflow != nil {
			slug = s.clean(f.Workflow.Slug)
			if f.Workflow.Trigger.Secret != "" {
				addRef(f.Workflow.Trigger.Secret, slug)
			}
		}
		for _, m := range secretRefRE.FindAllStringSubmatch(string(f.Source), -1) {
			addRef(m[1], slug)
		}
		for _, e := range f.Errors {
			if m := missingSecretRE.FindStringSubmatch(e); m != nil {
				addRef(m[1], slug)
			}
		}
	}
	out := make(map[string][]string, len(refs))
	for sec, slugs := range refs {
		list := make([]string, 0, len(slugs))
		for sl := range slugs {
			list = append(list, sl)
		}
		sort.Strings(list)
		out[sec] = list
	}
	return out
}

// Names serve reads from the secrets itself.
var serveSecretUses = map[string]string{"web_password": "web login (web_password)", "mcp_token": "MCP token (mcp_token)"}

// secretUses names, per secret, the workflows and the parts of the loaded
// config.yaml (notifications, MCP servers, agents) and of serve that read it.
func (s *server) secretUses() map[string][]secretUse {
	out := map[string][]secretUse{}
	add := func(secret string, u secretUse) {
		if secret == "" || slices.Contains(out[secret], u) {
			return
		}
		out[secret] = append(out[secret], u)
	}
	for sec, slugs := range s.secretWorkflowRefs() {
		for _, slug := range slugs {
			add(sec, secretUse{Label: slug, Href: "/workflows/" + slug})
		}
	}
	st := s.Settings
	for _, n := range st.Notifications {
		add(n.SecretRef, secretUse{Label: "notifications"})
	}
	refs := func(v any) []string {
		b, _ := json.Marshal(v)
		var names []string
		for _, m := range secretRefRE.FindAllStringSubmatch(string(b), -1) {
			names = append(names, m[1])
		}
		return names
	}
	for _, name := range slices.Sorted(maps.Keys(st.MCPServers)) {
		for _, sec := range refs(st.MCPServers[name]) {
			add(sec, secretUse{Label: s.clean("MCP server " + name)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(st.Agents)) {
		for _, sec := range refs(st.Agents[name]) {
			add(sec, secretUse{Label: s.clean("agent " + name)})
		}
	}
	// web_password and mcp_token are optional: only a set one is in use.
	if st.SecretNames != nil {
		for _, sec := range st.SecretNames() {
			if label, ok := serveSecretUses[sec]; ok {
				add(sec, secretUse{Label: label})
			}
		}
	}
	return out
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

	var notifications []notificationRow
	for _, n := range st.Notifications {
		ev := "run.failed (the default)"
		if len(n.Events) > 0 {
			ev = strings.Join(n.Events, ", ")
		}
		notifications = append(notifications, notificationRow{
			Target:    s.clean(notificationTarget(n.URL)),
			SecretRef: s.clean(n.SecretRef),
			Events:    s.clean(ev),
		})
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

	fileSet := map[string]bool{}
	envSet := map[string]bool{}
	if st.SecretPath != "" {
		if sf, err := secrets.OpenFile(st.SecretPath); err == nil {
			for _, n := range sf.Names() {
				fileSet[n] = true
			}
		}
		for _, n := range secrets.FromEnv(os.Environ()).Names() {
			envSet[n] = true
		}
	}
	definedSet := map[string]bool{}
	var secretNames []string
	if st.SecretNames != nil {
		raw := st.SecretNames()
		secretNames = make([]string, len(raw))
		for i, n := range raw {
			secretNames[i] = s.clean(n)
			definedSet[n] = true
		}
		sort.Strings(secretNames)
	}
	for n := range fileSet {
		if !definedSet[n] {
			definedSet[n] = true
			secretNames = append(secretNames, s.clean(n))
		}
	}
	for n := range envSet {
		if !definedSet[n] {
			definedSet[n] = true
			secretNames = append(secretNames, s.clean(n))
		}
	}
	sort.Strings(secretNames)

	uses := s.secretUses()
	var secretRows []secretRow
	for _, n := range secretNames {
		inFile, inEnv := fileSet[n], envSet[n]
		src := "configured"
		switch {
		case inFile && inEnv:
			src = "file and environment (environment wins)"
		case inEnv:
			src = "environment"
		case inFile:
			src = "file"
		}
		secretRows = append(secretRows, secretRow{
			Name:   n,
			Source: src,
			InFile: inFile,
			InEnv:  inEnv,
			UsedBy: uses[n],
		})
	}
	var missing []missingSecretRow
	for name, u := range uses {
		if !definedSet[name] {
			missing = append(missing, missingSecretRow{Name: s.clean(name), UsedBy: u})
		}
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].Name < missing[j].Name })

	var notice, problem string
	switch r.URL.Query().Get("secret") {
	case "added":
		notice = "Secret saved to the secrets file."
	case "replaced":
		notice = "Secret replaced in the secrets file."
	case "replaced_env":
		notice = "Secret saved to the secrets file, but an ONQ_SECRET_* environment variable overrides the file value."
	case "deleted":
		notice = "Secret removed from the secrets file."
	case "absent":
		if name := r.URL.Query().Get("name"); secrets.ValidName(name) {
			notice = "Nothing to remove: " + name + " is not in the secrets file."
		}
	case "busy":
		problem = "Nothing was changed: another onq is changing the secrets file. Try again."
	}

	p := settingsPage{
		CanWriteSecrets: st.SecretPath != "",
		base:            s.base(w, r, "settings"),
		Notice:          notice,
		Problem:         problem,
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
		Retention:       formatRetention(st.Retention),
		Network:         formatNetwork(st.Network),
		GitCommitOnSave: st.GitCommitOnSave,
		Lockout:         fmt.Sprintf("after %d wrong passwords for one account from one address, or %d for any accounts, each try waits %s, doubling up to %s", lockout.FreeTries, lockout.AddressTries, out.Interval(lockout.FirstWait), out.Interval(lockout.LongestWait)),
		Notifications:   notifications,
		MCPServers:      servers,
		Agents:          agents,
		SecretNames:     secretNames,
		Secrets:         secretRows,
		MissingSecrets:  missing,
	}
	s.page(w, http.StatusOK, "settings", p)
}

// deleteSecretAsk is GET /settings/secrets/{name}/delete: ask before removing a file entry.
func (s *server) deleteSecretAsk(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !secrets.ValidName(name) || s.Settings.SecretPath == "" {
		s.notFound(w, r)
		return
	}
	file, err := secrets.OpenFile(s.Settings.SecretPath)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if _, ok := file.Get(name); !ok {
		s.notFound(w, r)
		return
	}
	_, inEnv := secrets.FromEnv(os.Environ()).Get(name)
	p := secretDeletePage{
		base:        s.base(w, r, "settings"),
		Name:        name,
		SecretsFile: s.clean(filepath.Join(s.dataDir(), secrets.FileName)),
		InEnv:       inEnv,
		EnvName:     secrets.EnvName(name),
		UsedBy:      s.secretUses()[name],
	}
	for _, u := range p.UsedBy {
		p.Notifications = p.Notifications || u.Label == "notifications"
	}
	s.page(w, http.StatusOK, "secret-delete", p)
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
	outcome := "deleted"
	var err error
	if action == "set" {
		existed := false
		if file, ferr := secrets.OpenFile(s.Settings.SecretPath); ferr == nil {
			_, existed = file.Get(name)
		}
		err = secrets.SetInFile(s.Settings.SecretPath, name, value)
		if _, inEnv := secrets.FromEnv(os.Environ()).Get(name); inEnv {
			outcome = "replaced_env"
		} else if existed {
			outcome = "replaced"
		} else {
			outcome = "added"
		}
	} else {
		var removed bool
		removed, err = secrets.RemoveFromFile(s.Settings.SecretPath, name)
		if err == nil && !removed {
			outcome = "absent&name=" + name
		}
	}
	if errors.Is(err, secrets.ErrBusy) {
		http.Redirect(w, r, "/settings?secret=busy#secrets", http.StatusSeeOther)
		return
	}
	if err != nil {
		http.Error(w, "Could not update the secrets file.", http.StatusInternalServerError)
		return
	}
	if reload := s.Settings.AfterSecretChange; reload != nil {
		reload()
	}
	http.Redirect(w, r, "/settings?secret="+outcome+"#secrets", http.StatusSeeOther)
}
