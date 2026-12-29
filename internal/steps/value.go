package steps

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// DecodeJSON reads one JSON value. Whole numbers become int64 and others
// float64, so a count compares as a number without a fraction. One written
// with a point or an exponent, such as 3.0, is a float64, unless that would
// change its digits: 9007199254740993.0 is an int64, and so is
// 1000000000000000128.0, which a float64 holds but prints as ...100.
func DecodeJSON(r io.Reader) (any, error) {
	v, err := decodeOne(r)
	if err != nil {
		return nil, err
	}
	return convert(v, func(n json.Number) (any, error) {
		if i, err := n.Int64(); err == nil {
			return i, nil
		}
		f, _ := n.Float64()
		if i, ok := wholeNumber(n.String()); ok && (f >= 1<<63 || int64(f) != i || strconv.FormatFloat(f, 'f', -1, 64) != strconv.FormatInt(i, 10)) && i != 0 {
			return i, nil
		}
		return f, nil
	})
}

// DecodeWhole is DecodeJSON for a payload sent to run a workflow and for an
// MCP tool's structured content, where a whole number may be written 3.0 or
// 1e2: that is an int64 too. A number no float64 holds is an error.
func DecodeWhole(r io.Reader) (any, error) {
	v, err := decodeOne(r)
	if err != nil {
		return nil, err
	}
	return convert(v, func(n json.Number) (any, error) {
		if i, ok := wholeNumber(n.String()); ok {
			return i, nil
		}
		f, err := n.Float64()
		if err != nil {
			return nil, errors.New("a number is too large")
		}
		return f, nil
	})
}

// decodeOne reads one JSON value and keeps its numbers as they were written.
func decodeOne(r io.Reader) (any, error) {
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
	return v, nil
}

// convert replaces every number in v.
func convert(v any, number func(json.Number) (any, error)) (any, error) {
	var err error
	switch t := v.(type) {
	case json.Number:
		return number(t)
	case map[string]any:
		for k, e := range t {
			if t[k], err = convert(e, number); err != nil {
				return nil, err
			}
		}
	case []any:
		for i, e := range t {
			if t[i], err = convert(e, number); err != nil {
				return nil, err
			}
		}
	}
	return v, nil
}

// wholeNumber is the int64 a JSON number stands for, when it stands for one
// exactly. It works on the digits, because a float64 rounds past 2^53.
func wholeNumber(s string) (int64, bool) {
	digits, negative := strings.CutPrefix(s, "-")
	exp := 0
	if i := strings.IndexAny(digits, "eE"); i >= 0 {
		var err error
		if exp, err = strconv.Atoi(digits[i+1:]); err != nil {
			return 0, false
		}
		digits = digits[:i]
	}
	digits, fraction, _ := strings.Cut(digits, ".")
	digits = strings.TrimLeft(digits+fraction, "0")
	trimmed := strings.TrimRight(digits, "0")
	if trimmed == "" {
		return 0, true
	}
	zeros := exp - len(fraction) + len(digits) - len(trimmed)
	if zeros < 0 || zeros > 18 { // a fraction, or past int64
		return 0, false
	}
	if negative {
		trimmed = "-" + trimmed
	}
	i, err := strconv.ParseInt(trimmed+strings.Repeat("0", zeros), 10, 64)
	return i, err == nil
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
