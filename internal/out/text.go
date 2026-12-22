package out

import (
	"fmt"
	"strings"
	"unicode"
)

// Unsafe reports whether r may not be printed raw in a name: a C0 or C1
// control character (tab and newline included), DEL, or a bidirectional
// control, which can recolor a terminal or reorder the text around it.
func Unsafe(r rune) bool {
	switch {
	case r < 0x20, r >= 0x7f && r <= 0x9f:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0x200e, r == 0x200f, r == 0x061c:
		return true
	}
	return false
}

// FirstUnsafe is the first character of s that Unsafe refuses, as U+XXXX,
// or "".
func FirstUnsafe(s string) string {
	for _, r := range s {
		if Unsafe(r) {
			return fmt.Sprintf("U+%04X", r)
		}
	}
	return ""
}

// Line is s with every Unsafe character written as \uXXXX, so a name prints
// as one plain line whatever a file holds.
func Line(s string) string { return escape(s, Unsafe) }

// Text is Line for text of several lines: tab, newline and carriage
// return stay as they are.
func Text(s string) string {
	return escape(s, func(r rune) bool { return Unsafe(r) && r != '\t' && r != '\n' && r != '\r' })
}

func escape(s string, unsafe func(rune) bool) string {
	if !strings.ContainsFunc(s, unsafe) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unsafe(r) {
			fmt.Fprintf(&b, "\\u%04x", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FirstRefusedInName is the first character a name may not hold, as
// U+XXXX, or "": an Unsafe character, or one that is invisible and so lets
// two names look alike, hides text or breaks a line. Zero-width joiner and
// non-joiner are allowed only where a script needs them: between two
// letters (or marks) of Arabic or a Brahmic script, and the joiner inside
// an emoji sequence (as in a family emoji).
func FirstRefusedInName(s string) string {
	rs := []rune(s)
	for i, r := range rs {
		refused := Unsafe(r) || invisible(r)
		if r == 0x200c || r == 0x200d {
			between := i > 0 && i+1 < len(rs)
			refused = !(between && joinerScript(rs[i-1]) && joinerScript(rs[i+1]))
			if r == 0x200d && refused {
				refused = !(between && emojiBefore(rs[:i]) && isEmoji(rs[i+1]))
			}
		}
		if refused {
			return fmt.Sprintf("U+%04X", r)
		}
	}
	return ""
}

// invisible reports whether r shows nothing or hides text in a name.
func invisible(r rune) bool {
	switch {
	case r == 0x200b, r == 0xfeff, r == 0x2028, r == 0x2029, r == 0x00ad, r == 0x180e, r == 0x2800:
		return true
	case r >= 0x2060 && r <= 0x2064:
		return true
	case r == 0x115f, r == 0x1160, r == 0x3164, r == 0xffa0: // Hangul fillers
		return true
	case r >= 0xe0000 && r <= 0xe007f: // tags
		return true
	}
	return false
}

// joinerScript reports whether r is a letter or mark of a script that uses
// the zero-width joiner and non-joiner: Arabic and the Brahmic scripts.
func joinerScript(r rune) bool {
	inBlock := r >= 0x0600 && r <= 0x06ff || r >= 0x0750 && r <= 0x077f || r >= 0x08a0 && r <= 0x08ff ||
		r >= 0xfb50 && r <= 0xfdff || r >= 0xfe70 && r <= 0xfeff || r >= 0x0900 && r <= 0x0dff
	return inBlock && (unicode.IsLetter(r) || unicode.IsMark(r))
}

// Blank reports whether s has no character with a visible glyph: only
// spaces, marks, joiners and other format characters.
func Blank(s string) bool {
	for _, r := range s {
		if (unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)) && !invisible(r) {
			return false
		}
	}
	return true
}

// emojiBefore reports whether rs ends in an emoji, past a variation
// selector or a skin tone.
func emojiBefore(rs []rune) bool {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i] == 0xfe0f || (rs[i] >= 0x1f3fb && rs[i] <= 0x1f3ff) {
			continue
		}
		return isEmoji(rs[i])
	}
	return false
}

func isEmoji(r rune) bool {
	return r >= 0x1f000 && r <= 0x1faff || r >= 0x2300 && r <= 0x23ff || r >= 0x2600 && r <= 0x27bf || r >= 0x2b00 && r <= 0x2bff
}
