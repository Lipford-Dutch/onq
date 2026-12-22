package out

import "testing"

func TestLine(t *testing.T) {
	for in, want := range map[string]string{
		"Plain name":                    "Plain name",
		"a\x07\x1b[31mRED":              `a\u0007\u001b[31mRED`,
		"tab\there\nnew":                `tab\u0009here\u000anew`,
		"del\x7f c1\u0085":              `del\u007f c1\u0085`,
		"\u202eevil \u2066x\u2069":      `\u202eevil \u2066x\u2069`,
		"lrm\u200e rlm\u200f alm\u061c": `lrm\u200e rlm\u200f alm\u061c`,
		"café ✓":                        "café ✓",
	} {
		if got := Line(in); got != want {
			t.Errorf("Line(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Text("a\tb\nc\x1b[0m\u202e"); got != "a\tb\nc\\u001b[0m\\u202e" {
		t.Errorf("Text = %q", got)
	}
	if FirstUnsafe("ok\u202e") != "U+202E" || FirstUnsafe("ok") != "" {
		t.Error("FirstUnsafe")
	}
}
