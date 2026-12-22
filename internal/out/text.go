package out

import (
	"fmt"
	"strings"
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
// U+XXXX, or "": an Unsafe character, or one that is invisible and so
// lets two names look alike or breaks a line: zero-width space and
// non-joiner, the byte order mark, the line and paragraph separators, and
// a zero-width joiner that is not joining two emoji (as in a family emoji).
func FirstRefusedInName(s string) string {
	rs := []rune(s)
	for i, r := range rs {
		refused := Unsafe(r)
		switch r {
		case 0x200b, 0x200c, 0xfeff, 0x2028, 0x2029:
			refused = true
		case 0x200d:
			refused = !(i > 0 && i+1 < len(rs) && emojiBefore(rs[:i]) && isEmoji(rs[i+1]))
		}
		if refused {
			return fmt.Sprintf("U+%04X", r)
		}
	}
	return ""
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
