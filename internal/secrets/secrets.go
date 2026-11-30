// Package secrets holds named secrets and the redaction of their values.
// In M1 secrets come from the environment only; M2 adds a file store behind
// the same Store interface.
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

// envStore is a Store read from environment entries.
type envStore map[string]string

// FromEnv returns the secrets in environ, a list of KEY=value entries such
// as os.Environ gives.
func FromEnv(environ []string) Store {
	s := envStore{}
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

func (s envStore) Get(name string) (string, bool) {
	v, ok := s[name]
	return v, ok
}

func (s envStore) Names() []string {
	names := make([]string, 0, len(s))
	for n := range s {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Mask is what a secret's value is replaced with, before its name.
const Mask = "••••"

// Redactor replaces every known secret value with the mask and its name.
type Redactor struct {
	r *strings.Replacer
}

// NewRedactor returns a Redactor for every secret in s. Longer values are
// replaced first, so a value that contains another is hidden whole.
func NewRedactor(s Store) *Redactor {
	type pair struct{ name, value string }
	var pairs []pair
	for _, n := range s.Names() {
		if v, _ := s.Get(n); v != "" {
			pairs = append(pairs, pair{n, v})
		}
	}
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i].value) > len(pairs[j].value) })
	var args []string
	for _, p := range pairs {
		args = append(args, p.value, Mask+" ${secrets."+p.name+"}")
	}
	return &Redactor{r: strings.NewReplacer(args...)}
}

// String redacts one string.
func (r *Redactor) String(s string) string { return r.r.Replace(s) }

// Value returns a copy of v, a tree of maps, lists and scalars, with every
// string (keys included) redacted.
func (r *Redactor) Value(v any) any {
	switch t := v.(type) {
	case string:
		return r.String(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[r.String(k)] = r.Value(e)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = r.Value(e)
		}
		return out
	}
	return v
}
