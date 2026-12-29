package steps

import (
	"reflect"
	"strings"
	"testing"
)

func TestDecodeJSONTakesOneValue(t *testing.T) {
	for _, ok := range []string{`{"a":1}`, " [1]\n\t", `"x"`, "null"} {
		if _, err := DecodeJSON(strings.NewReader(ok)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{`{"a":1}}`, `[1]]`, `{"a":1} ]`, `1}`, `{} {}`, `{} x`, `1,`, ``} {
		if v, err := DecodeJSON(strings.NewReader(bad)); err == nil {
			t.Errorf("%q is taken as %v", bad, v)
		}
	}
}

// DecodeWhole reads a whole number exactly however it is written, and leaves
// a fraction and a number past 64 bits a float64.
func TestDecodeWhole(t *testing.T) {
	for in, want := range map[string]any{
		"9007199254740993":         int64(9007199254740993),
		"9007199254740993.0":       int64(9007199254740993),
		"9.007199254740993e15":     int64(9007199254740993),
		"-9007199254740993.000E+0": int64(-9007199254740993),
		"900719925474099300e-2":    int64(9007199254740993),
		"9223372036854775807.0":    int64(9223372036854775807),
		"-9.223372036854775808e18": int64(-9223372036854775808),
		"0.0":                      int64(0),
		"-0":                       int64(0),
		"0e999":                    int64(0),
		"0.03e2":                   int64(3),
		"1e18":                     int64(1e18),
		"9223372036854775808":      9223372036854775808.0,
		"1e19":                     1e19,
		"1.5":                      1.5,
		"15e-1":                    1.5,
		"9007199254740993.5":       9007199254740993.5,
		"1e-999999999":             0.0,
		`{"a":[{"b":3.0}]}`:        map[string]any{"a": []any{map[string]any{"b": int64(3)}}},
	} {
		if got, err := DecodeWhole(strings.NewReader(in)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s reads as %T %v (%v), want %T %v", in, got, got, err, want, want)
		}
	}
	for _, in := range []string{"1e400", "[-1e400]", "1e999999999999999999999", "1 2", ""} {
		if got, err := DecodeWhole(strings.NewReader(in)); err == nil {
			t.Errorf("%q reads as %v", in, got)
		}
	}
}

// DecodeJSON keeps 3.0 a float64, as expressions expect, but never rounds a
// whole number that an int64 holds.
func TestDecodeJSONNumbers(t *testing.T) {
	for in, want := range map[string]any{
		"9007199254740993":        int64(9007199254740993),
		"9007199254740993.0":      int64(9007199254740993),
		"-9.007199254740993e15":   int64(-9007199254740993),
		"9223372036854775807.0":   int64(9223372036854775807),
		"-9223372036854775808.0":  int64(-9223372036854775808),
		"1000000000000000128.0":   int64(1000000000000000128),
		"1.000000000000000128e18": int64(1000000000000000128),
		"1000000000000000100.0":   int64(1000000000000000100),
		"1e18":                    1e18,
		"3":                       int64(3),
		"3.0":                     3.0,
		"1e2":                     100.0,
		"0.0":                     0.0,
		"9007199254740992.0":      9007199254740992.0,
		"9223372036854775808.0":   9223372036854775808.0,
		"1.5":                     1.5,
	} {
		if got, err := DecodeJSON(strings.NewReader(in)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s reads as %T %v (%v), want %T %v", in, got, got, err, want, want)
		}
	}
}
