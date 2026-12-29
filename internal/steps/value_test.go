package steps

import (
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
