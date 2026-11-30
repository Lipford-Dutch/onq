// Package secrets holds named secrets and the redaction of their values.
// Secrets come from the environment and from a file in the data folder,
// behind one Store interface.
package secrets

import (
	"sort"
	"strings"
)

// Store gives the value of a secret by name. A secret with an empty value
// is not defined: Get reports false and Names leaves it out.
type Store interface {
	Get(name string) (string, bool)
	Names() []string // every defined secret, sorted
}

// EnvPrefix starts the variable a secret comes from: ONQ_SECRET_CHAT_WEBHOOK
// is the secret chat_webhook.
const EnvPrefix = "ONQ_SECRET_"

// MinLength is the shortest secret OnQ accepts. Hiding a shorter value
// would hide ordinary text wherever it happens to appear.
const MinLength = 8

// Map is a Store held in memory.
type Map map[string]string

// FromEnv returns the secrets in environ, a list of KEY=value entries such
// as os.Environ gives.
func FromEnv(environ []string) Map {
	s := Map{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(k, EnvPrefix) || len(k) == len(EnvPrefix) || v == "" {
			continue
		}
		s[strings.ToLower(k[len(EnvPrefix):])] = v
	}
	return s
}

// EnvName is the variable that holds the secret name.
func EnvName(name string) string { return EnvPrefix + strings.ToUpper(name) }

// Get returns the value of a defined secret.
func (s Map) Get(name string) (string, bool) {
	v, ok := s[name]
	return v, ok && v != ""
}

// Names returns every defined secret, sorted.
func (s Map) Names() []string {
	names := make([]string, 0, len(s))
	for n, v := range s {
		if v != "" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// ValidName reports whether name can name a secret: lowercase letters,
// digits and _, starting with a letter.
func ValidName(name string) bool {
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, r := range name {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// Load returns the secrets from the environment and from the secrets file
// at path; the environment wins when both define a name. Secrets shorter
// than MinLength are left out, and a warning says so for each.
func Load(path string, environ []string) (Store, []string, error) {
	f, err := OpenFile(path)
	if err != nil {
		return nil, nil, err
	}
	merged := Map{}
	for _, n := range f.Names() {
		merged[n], _ = f.Get(n)
	}
	for n, v := range FromEnv(environ) {
		merged[n] = v
	}
	var warnings []string
	for _, n := range merged.Names() {
		if len(merged[n]) < MinLength {
			warnings = append(warnings, "secret "+n+" is shorter than 8 characters and is ignored; set a longer value")
			delete(merged, n)
		}
	}
	return merged, warnings, nil
}
