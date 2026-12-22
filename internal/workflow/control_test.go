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
		`"del \u007f"`, `"c1 \u0085 x"`, `"\u202eevil"`, `"iso \u2066x\u2069"`,
		`"lrm \u200e"`, `"rlm \u200f"`, `"alm \u061c"`,
		`"zw\u200bsp"`, `"zw\u200cnj"`, `"bom\ufeff"`, `"ls\u2028x"`, `"ps\u2029x"`, `"a\u200db"`, `"\u200d"`,
		"|\n  tab\there", "|\n  two\n  lines",
	} {
		src := "name: " + name + "\non: {webhook: {path: /hooks/x}}\nsteps:\n  - name: s\n    stop: ok\n"
		_, errs := Parse("x.yaml", []byte(src), nil)
		if len(errs) != 1 || errs[0].Field != "name" || errs[0].Line != 1 || errs[0].File != "x.yaml" ||
			!strings.Contains(errs[0].Message, "control, bidirectional or invisible character (U+") {
			t.Errorf("name %s: %v", name, errs)
		}
	}
	for name, want := range map[string]string{
		`"Café ✓ — plain"`:    "Café ✓ — plain",
		`"夜間バックアップ"`:          "夜間バックアップ",
		`"نسخة احتياطية"`:     "نسخة احتياطية",
		`"גיבוי לילי"`:        "גיבוי לילי",
		`"Crème brûlée"`:      "Crème brûlée",
		`"Deploy 🚀"`:          "Deploy 🚀",
		`"Family 👨‍👩‍👧"`:      "Family 👨‍👩‍👧",
		`"Fire ❤️‍🔥"`:         "Fire ❤️‍🔥",
		"|\n  Nightly backup": "Nightly backup",
		`"  padded  "`:        "padded",
	} {
		src := "name: " + name + "\non: {webhook: {path: /hooks/x}}\nsteps:\n  - name: s\n    stop: ok\n"
		wf, errs := Parse("x.yaml", []byte(src), nil)
		if len(errs) != 0 {
			t.Errorf("name %s refused: %v", name, errs)
		} else if wf.Name != want {
			t.Errorf("name %s read as %q, want %q", name, wf.Name, want)
		}
	}
}

// Zero-width joiners are allowed where a script needs them (Arabic,
// Brahmic, emoji) and nowhere else; characters with nothing to see are
// refused, and so is a name made only of them.
func TestNameJoinersAndInvisibles(t *testing.T) {
	parse := func(name string) []Error {
		src := "name: " + name + "\non: {webhook: {path: /hooks/x}}\nsteps:\n  - name: s\n    stop: ok\n"
		_, errs := Parse("x.yaml", []byte(src), nil)
		return errs
	}
	for _, ok := range []string{"\"می\u200cخواهم گزارش\"", "\"گزارش\u200cها\"", "\"क्\u200dष\"", "\"Family 👨\u200d👩\u200d👧\""} {
		if errs := parse(ok); len(errs) != 0 {
			t.Errorf("name %s refused: %v", ok, errs)
		}
	}
	for _, bad := range []string{
		`"Night\u200cly"`, `"Night\u200dly"`, `"\u200cگزارش"`, `"گزارش\u200c"`, `"گزار\u200c\u200cش"`, `"\u200c"`,
		`"soft\u00adhyphen"`, `"word\u2060joiner"`, `"inv\u2064plus"`, `"han\u115fgul"`, `"han\u1160gul"`, `"han\u3164gul"`, `"han\uffa0gul"`,
		`"braille\u2800blank"`, `"mvs\u180ex"`, `"tag\U000E0041x"`,
	} {
		errs := parse(bad)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "invisible character (U+") {
			t.Errorf("name %s: %v", bad, errs)
		}
	}
	for _, blank := range []string{`"\u0301\u0301"`, `"\ufe0f"`, `"\u034f"`} {
		errs := parse(blank)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "nothing to see") {
			t.Errorf("blank name %s: %v", blank, errs)
		}
	}
}
