package workflow

import (
	"strings"
	"testing"
)

// A workflow name may not hold control or bidirectional characters: they
// would reach a terminal or reorder a heading.
func TestNameRefusesControlCharacters(t *testing.T) {
	for _, name := range []string{
		`"bell \u0007"`, `"esc \u001b[31mRED"`, `"tab\there"`, `"new\nline"`,
		`"del \u007f"`, `"c1 \u0085"`, `"\u202eevil"`, `"iso \u2066x\u2069"`,
		`"lrm \u200e"`, `"rlm \u200f"`, `"alm \u061c"`,
	} {
		src := "name: " + name + "\non: {webhook: {path: /hooks/x}}\nsteps:\n  - name: s\n    stop: ok\n"
		_, errs := Parse("x.yaml", []byte(src), nil)
		if len(errs) != 1 || errs[0].Field != "name" || errs[0].Line != 1 || errs[0].File != "x.yaml" ||
			!strings.Contains(errs[0].Message, "control or bidirectional character (U+") {
			t.Errorf("name %s: %v", name, errs)
		}
	}
	src := "name: \"Café ✓ — plain\"\non: {webhook: {path: /hooks/x}}\nsteps:\n  - name: s\n    stop: ok\n"
	if _, errs := Parse("x.yaml", []byte(src), nil); len(errs) != 0 {
		t.Errorf("plain unicode name refused: %v", errs)
	}
}
