package config

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
)

// Agent is one entry under agents: a program that reads a prompt on its
// standard input and prints the answer (Command), or an OpenAI-compatible
// chat completions API (URL and Model). Command, Env and Headers values may
// refer to a secret as ${secrets.<name>}; APIKey is a secret's name.
type Agent struct {
	Command  []string          `yaml:"command"`  // the program and its arguments
	Env      map[string]string `yaml:"env"`      // command: added to the environment
	URL      string            `yaml:"url"`      // the API's base address
	Protocol string            `yaml:"protocol"` // url: openai (default), anthropic, or responses
	Model    string            `yaml:"model"`    // url: the model to ask
	APIKey   string            `yaml:"api_key"`  // url: the name of the secret sent as auth
	Headers  map[string]string `yaml:"headers"`  // url: sent with the request
}

// Kind names how OnQ reaches the agent: command or url.
func (a Agent) Kind() string {
	if a.URL != "" {
		return "url"
	}
	return "command"
}

// checkAgents returns the first problem in the agents section.
func checkAgents(agents map[string]Agent) error {
	names := make([]string, 0, len(agents))
	for n := range agents {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := checkAgent(n, agents[n]); err != nil {
			return err
		}
	}
	return nil
}

func checkAgent(name string, a Agent) error {
	at := "agents." + name
	if !serverName.MatchString(name) {
		return fmt.Errorf("%s: %q must be lowercase letters, digits and _, starting with a letter", at, name)
	}
	isCommand, isURL := len(a.Command) > 0, a.URL != ""
	switch {
	case isCommand && isURL:
		return fmt.Errorf("%s: an agent has command or url, not both", at)
	case !isCommand && !isURL:
		return fmt.Errorf("%s: needs command (a program that reads the prompt on standard input, like [claude, -p]) or url (an OpenAI-compatible API)", at)
	case isCommand && a.Command[0] == "":
		return fmt.Errorf("%s.command[0]: must name a program to run", at)
	case isCommand && (a.Model != "" || a.APIKey != "" || len(a.Headers) > 0):
		return fmt.Errorf("%s: model, api_key and headers are for a url; a command agent takes env", at)
	case isCommand && a.Protocol != "":
		return fmt.Errorf("%s.protocol: protocol is for a url; a command agent takes env", at)
	case isURL && len(a.Env) > 0:
		return fmt.Errorf("%s: env is for a command; a url agent takes model, api_key and headers", at)
	case isURL && strings.TrimSpace(a.Model) == "":
		return fmt.Errorf("%s.model: is required with url; name the model to ask, like llama3.2", at)
	case isURL && a.Protocol != "" && a.Protocol != "openai" && a.Protocol != "anthropic" && a.Protocol != "responses":
		return fmt.Errorf("%s.protocol: %q is not supported; use openai, anthropic or responses", at, a.Protocol)
	}
	var fields, values []string
	add := func(field, v string) { fields, values = append(fields, field), append(values, v) }
	for i, arg := range a.Command {
		add(fmt.Sprintf("%s.command[%d]", at, i), arg)
	}
	for _, k := range slices.Sorted(maps.Keys(a.Env)) {
		if !envName.MatchString(k) {
			return fmt.Errorf("%s.env.%s: %q is not a variable name; use letters, digits and _", at, k, k)
		}
		add(at+".env."+k, a.Env[k])
	}
	add(at+".url", a.URL)
	for _, k := range slices.Sorted(maps.Keys(a.Headers)) {
		if a.APIKey != "" && strings.EqualFold(k, "Authorization") {
			return fmt.Errorf("%s.headers.%s: api_key sends the Authorization header; use api_key or the header, not both", at, k)
		}
		add(at+".headers."+k, a.Headers[k])
	}
	for i, v := range values {
		if _, err := SecretNames(v); err != nil {
			return fmt.Errorf("%s: %v", fields[i], err)
		}
	}
	if isURL && !strings.Contains(a.URL, "${") {
		u, err := url.Parse(a.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%s.url: %q is not an http or https URL", at, a.URL)
		}
	}
	if a.APIKey != "" && !secretRef.MatchString(a.APIKey) {
		if name, ok := strings.CutPrefix(a.APIKey, "${secrets."); ok && strings.HasSuffix(name, "}") {
			return fmt.Errorf("%s.api_key: names a secret; write %s, not %s", at, strings.TrimSuffix(name, "}"), a.APIKey)
		}
		return fmt.Errorf("%s.api_key: must be the name of a secret (lowercase letters, digits and _), not the key itself; store the key with onq secrets set <name>", at)
	}
	return nil
}
