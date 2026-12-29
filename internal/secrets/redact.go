package secrets

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// Mask is what a secret's value is replaced with, before its name.
const Mask = "••••"

// minEncoded is the shortest encoded form searched for; shorter forms would
// match ordinary text.
const minEncoded = 6

// needle is one form of one secret's value (or masked trigger value) to look for.
type needle struct{ text, replacement string }

// Redactor replaces every known secret value with the mask and its name.
// It finds a value as written, URL-escaped, JSON-escaped and inside base64
// (standard and URL alphabets, at any alignment, so an Authorization: Basic
// header that holds it is caught).
type Redactor struct {
	needles []needle
}

// NewRedactor returns a Redactor for every secret in s.
func NewRedactor(s Store) *Redactor {
	r := &Redactor{}
	seen := map[string]bool{}
	for _, n := range s.Names() {
		v, _ := s.Get(n)
		if v == "" {
			continue
		}
		for i, form := range forms(v) {
			if seen[form] || (i > 0 && len(form) < minEncoded) {
				continue
			}
			seen[form] = true
			r.needles = append(r.needles, needle{form, Mask + " ${secrets." + n + "}"})
		}
	}
	// Longer first, so the name shown for overlapping matches is the longest.
	sort.SliceStable(r.needles, func(i, j int) bool { return len(r.needles[i].text) > len(r.needles[j].text) })
	return r
}

// WithValues returns a Redactor that also replaces each value in values with
// "•••• (not stored)". Values shorter than MinLength are ignored so ordinary
// short text is never hidden. Known secrets already in r take precedence.
func (r *Redactor) WithValues(values ...string) *Redactor {
	seen := map[string]bool{}
	var base []needle
	if r != nil {
		base = r.needles
		for _, n := range base {
			seen[n.text] = true
		}
	}
	const repl = Mask + " (not stored)"
	var extra []needle
	for _, v := range values {
		if len(v) < MinLength {
			continue
		}
		for i, form := range forms(v) {
			if seen[form] || (i > 0 && len(form) < minEncoded) {
				continue
			}
			seen[form] = true
			extra = append(extra, needle{form, repl})
		}
	}
	if len(extra) == 0 {
		return r
	}
	out := &Redactor{needles: make([]needle, 0, len(base)+len(extra))}
	out.needles = append(out.needles, base...)
	out.needles = append(out.needles, extra...)
	sort.SliceStable(out.needles, func(i, j int) bool { return len(out.needles[i].text) > len(out.needles[j].text) })
	return out
}

// forms returns v as written first, then its encoded forms.
func forms(v string) []string {
	out := []string{v, url.QueryEscape(v), url.PathEscape(v)}
	for _, html := range []bool{true, false} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(html)
		if enc.Encode(v) == nil {
			out = append(out, strings.TrimSuffix(strings.TrimSuffix(b.String(), "\n"), `"`)[1:])
		}
	}
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		out = append(out, base64Cores(enc, v)...)
	}
	return out
}

// base64Cores returns, for each of the three byte alignments v can have
// inside a longer base64 text, the characters that depend on v alone.
func base64Cores(enc *base64.Encoding, v string) []string {
	var cores []string
	for k := 0; k < 3; k++ {
		s := enc.EncodeToString(append(make([]byte, k), v...))
		first := (8*k + 5) / 6         // first character with no bits from the padding
		last := (8 * (k + len(v))) / 6 // characters before this are all v's bits
		if last > first {
			cores = append(cores, s[first:last])
		}
	}
	return cores
}

// String redacts one string. Where matches overlap, the whole overlapping
// stretch is replaced once.
func (r *Redactor) String(s string) string {
	if r == nil || len(r.needles) == 0 || s == "" {
		return s
	}
	type span struct {
		from, to    int
		replacement string
	}
	var spans []span
	for _, n := range r.needles {
		for at := 0; at < len(s); {
			i := strings.Index(s[at:], n.text)
			if i < 0 {
				break
			}
			spans = append(spans, span{at + i, at + i + len(n.text), n.replacement})
			at += i + 1
		}
	}
	if len(spans) == 0 {
		return s
	}
	// Stable sort keeps the longest needle first among spans that start together.
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].from < spans[j].from })
	var b strings.Builder
	pos := 0
	for i := 0; i < len(spans); {
		cur := spans[i]
		for i++; i < len(spans) && spans[i].from < cur.to; i++ {
			cur.to = max(cur.to, spans[i].to)
		}
		b.WriteString(s[pos:cur.from])
		b.WriteString(cur.replacement)
		pos = cur.to
	}
	b.WriteString(s[pos:])
	return b.String()
}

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
	case map[string]string:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[r.String(k)] = r.String(e)
		}
		return out
	case []string:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = r.String(e)
		}
		return out
	case nil, bool, int, int64, float64, json.Number:
		return v
	}
	// Any other shape goes through JSON, so nothing reaches history unredacted.
	b, err := json.Marshal(v)
	if err != nil {
		return r.String(fmt.Sprint(v))
	}
	var generic any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // a float64 would round a whole number past 2^53
	if dec.Decode(&generic) != nil {
		return r.String(string(b))
	}
	return r.Value(generic)
}
