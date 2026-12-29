package steps

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
)

// DecodeJSON reads one JSON value. Whole numbers become int64 and others
// float64, so a count compares as a number without a fraction.
func DecodeJSON(r io.Reader) (any, error) {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("more than one JSON value")
	}
	// More is false before a stray ] or } too; only the end may follow.
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("after the JSON value: %v", err)
	}
	return normalize(v), nil
}

func normalize(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		f, _ := t.Float64()
		return f
	case map[string]any:
		for k, e := range t {
			t[k] = normalize(e)
		}
	case []any:
		for i, e := range t {
			t[i] = normalize(e)
		}
	}
	return v
}

// MarshalJSON encodes v without escaping <, > and &, which payloads use.
func MarshalJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// input reads typed fields from a step's resolved input.
type input struct {
	m map[string]any
}

// asInput takes a resolved config that must be a map.
func asInput(raw any) (input, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return input{}, fmt.Errorf("the step's config must be a map, got %s", typeWord(raw))
	}
	return input{m}, nil
}

func (in input) has(k string) bool { _, ok := in.m[k]; return ok }

func (in input) text(k string) (string, error) {
	v, ok := in.m[k]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s: must be text, got %s", k, typeWord(v))
	}
	return s, nil
}

func (in input) boolean(k string) (bool, error) {
	v, ok := in.m[k]
	if !ok || v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%s: must be true or false, got %s", k, typeWord(v))
	}
	return b, nil
}

func (in input) integer(k string) (int64, bool, error) {
	v, ok := in.m[k]
	if !ok || v == nil {
		return 0, false, nil
	}
	switch n := v.(type) {
	case int64:
		return n, true, nil
	case int:
		return int64(n), true, nil
	default:
		return 0, false, fmt.Errorf("%s: must be a whole number, got %s", k, typeWord(v))
	}
}

func (in input) textMap(k string) (map[string]string, []string, error) {
	v, ok := in.m[k]
	if !ok || v == nil {
		return nil, nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("%s: must be a map of text, got %s", k, typeWord(v))
	}
	out := make(map[string]string, len(m))
	keys := make([]string, 0, len(m))
	for mk, mv := range m {
		s, ok := mv.(string)
		if !ok {
			return nil, nil, fmt.Errorf("%s.%s: must be text, got %s", k, mk, typeWord(mv))
		}
		out[mk] = s
		keys = append(keys, mk)
	}
	sort.Strings(keys)
	return out, keys, nil
}

func (in input) textList(k string) ([]string, error) {
	v, ok := in.m[k]
	if !ok || v == nil {
		return nil, nil
	}
	l, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: must be a list of text, got %s", k, typeWord(v))
	}
	out := make([]string, len(l))
	for i, e := range l {
		s, ok := e.(string)
		if !ok {
			return nil, fmt.Errorf("%s[%d]: must be text, got %s", k, i, typeWord(e))
		}
		out[i] = s
	}
	return out, nil
}

func typeWord(v any) string {
	// Step configuration also accepts native Go integers as numbers.
	if _, ok := v.(int); ok {
		return "a number"
	}
	return ResolvedType(v)
}

// ResolvedType names an expression result's type for an error message.
func ResolvedType(v any) string {
	switch v.(type) {
	case string:
		return "text"
	case int64, float64:
		return "a number"
	case bool:
		return "true or false"
	case map[string]any:
		return "a map"
	case []any:
		return "a list"
	case nil:
		return "null"
	}
	return fmt.Sprintf("%T", v)
}

// capped is a writer that keeps the first max bytes and remembers whether
// more came.
type capped struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	room := c.max - c.buf.Len()
	if len(p) > room {
		c.over = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}
