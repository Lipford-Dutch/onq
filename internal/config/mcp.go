package config

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// MCPServer is one entry under mcp_servers: a program to start and talk to
// over stdio (Command), or a streamable HTTP endpoint (URL). Every value may
// refer to a secret as ${secrets.<name>}.
type MCPServer struct {
	transport    http.RoundTripper
	Command      []string          `yaml:"command"`       // stdio: the program and its arguments
	Env          map[string]string `yaml:"env"`           // stdio: added to the environment
	Dir          string            `yaml:"dir"`           // stdio: working directory
	URL          string            `yaml:"url"`           // streamable HTTP
	Headers      map[string]string `yaml:"headers"`       // streamable HTTP: sent with every request
	StartTimeout string            `yaml:"start_timeout"` // optional startup timeout (e.g. "60s")
}

// StartTimeoutDuration returns the parsed start_timeout, or 0 if unset.
func (s MCPServer) StartTimeoutDuration() time.Duration {
	if s.StartTimeout == "" {
		return 0
	}
	d, _ := time.ParseDuration(s.StartTimeout)
	return d
}

// Transport names how OnQ talks to the server: stdio or http.
func (s MCPServer) Transport() string {
	if s.URL != "" {
		return "http"
	}
	return "stdio"
}

var (
	serverName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	envName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	secretRef  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// checkMCPServers returns the first problem in the mcp_servers section.
func checkMCPServers(servers map[string]MCPServer) error {
	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := checkMCPServer(n, servers[n]); err != nil {
			return err
		}
	}
	return nil
}

func checkMCPServer(name string, s MCPServer) error {
	at := "mcp_servers." + name
	if !serverName.MatchString(name) {
		return fmt.Errorf("%s: %q must be lowercase letters, digits and _, starting with a letter", at, name)
	}
	switch {
	case len(s.Command) > 0 && s.URL != "":
		return fmt.Errorf("%s: a server has command or url, not both", at)
	case len(s.Command) == 0 && s.URL == "":
		return fmt.Errorf("%s: needs command (a program to start, like [npx, my-server]) or url", at)
	case s.URL != "" && (len(s.Env) > 0 || s.Dir != ""):
		return fmt.Errorf("%s: env and dir are for a command; a url server takes headers", at)
	case len(s.Command) > 0 && len(s.Headers) > 0:
		return fmt.Errorf("%s: headers are for a url; a command server takes env and dir", at)
	case len(s.Command) > 0 && s.Command[0] == "":
		return fmt.Errorf("%s.command[0]: must name a program to run", at)
	}
	var fields []string
	var values []string
	add := func(field, v string) { fields, values = append(fields, field), append(values, v) }
	for i, a := range s.Command {
		add(fmt.Sprintf("%s.command[%d]", at, i), a)
	}
	for _, k := range sortedKeys(s.Env) {
		if !envName.MatchString(k) {
			return fmt.Errorf("%s.env.%s: %q is not a variable name; use letters, digits and _", at, k, k)
		}
		add(at+".env."+k, s.Env[k])
	}
	add(at+".dir", s.Dir)
	add(at+".url", s.URL)
	for _, k := range sortedKeys(s.Headers) {
		add(at+".headers."+k, s.Headers[k])
	}
	for i, v := range values {
		if _, err := SecretNames(v); err != nil {
			return fmt.Errorf("%s: %v", fields[i], err)
		}
	}
	if s.URL != "" {
		if _, err := SecretNames(s.URL); err == nil && !strings.Contains(s.URL, "${") {
			u, err := url.Parse(s.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("%s.url: %q is not an http or https URL", at, s.URL)
			}
		}
	}
	if s.StartTimeout != "" {
		d, err := time.ParseDuration(s.StartTimeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("%s.start_timeout: %q is not a positive duration (e.g. 30s, 2m)", at, s.StartTimeout)
		}
	}
	return nil
}

// SecretNames returns the secrets a config value refers to. The only
// expression a config value may hold is ${secrets.<name>}; $${ is a literal ${.
func SecretNames(s string) ([]string, error) {
	var names []string
	_, err := expand(s, func(name string) (string, error) {
		names = append(names, name)
		return "", nil
	})
	return names, err
}

// Expand replaces each ${secrets.<name>} in s with the secret's value. get
// reports false for a secret that is not defined.
func Expand(s string, get func(string) (string, bool)) (string, error) {
	return expand(s, func(name string) (string, error) {
		v, ok := get(name)
		if !ok {
			return "", fmt.Errorf("secret %q is not defined", name)
		}
		return v, nil
	})
}

func expand(s string, value func(string) (string, error)) (string, error) {
	var b strings.Builder
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			b.WriteString(s)
			return b.String(), nil
		}
		if i > 0 && s[i-1] == '$' {
			b.WriteString(s[:i-1] + "${")
			s = s[i+2:]
			continue
		}
		b.WriteString(s[:i])
		end := strings.IndexByte(s[i:], '}')
		if end < 0 {
			return "", fmt.Errorf("%q has ${ with no closing }", s)
		}
		ref := s[i+2 : i+end]
		name, ok := strings.CutPrefix(ref, "secrets.")
		if !ok || !secretRef.MatchString(name) {
			return "", fmt.Errorf("${%s} is not allowed here; config values may only use ${secrets.<name>}", ref)
		}
		v, err := value(name)
		if err != nil {
			return "", err
		}
		b.WriteString(v)
		s = s[i+end+1:]
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
