// Package out is the one place CLI output gets its color (docs/DESIGN.md §7).
package out

import (
	"io"
	"os"
)

// Status words, exactly as the UI and --json spell them.
const (
	Queued    = "queued"
	Running   = "running"
	OK        = "ok"
	Failed    = "failed"
	Reused    = "reused"
	Skipped   = "skipped"
	Cancelled = "cancelled"
)

// Options say where output goes and whether color is allowed there.
type Options struct {
	Terminal bool   // the destination is a terminal
	JSON     bool   // --json: never color
	NoColor  string // value of NO_COLOR; any non-empty value turns color off
}

// Printer writes to one destination and colors words only when allowed.
type Printer struct {
	w     io.Writer
	color bool
}

// New returns a Printer for w.
func New(w io.Writer, o Options) *Printer {
	return &Printer{w: w, color: o.Terminal && !o.JSON && o.NoColor == ""}
}

// Color reports whether this Printer emits escape codes.
func (p *Printer) Color() bool { return p.color }

// Writer returns the destination.
func (p *Printer) Writer() io.Writer { return p.w }

// SGR codes for the terminal's own 16 colors: blue, green, red, dim.
var statusCode = map[string]string{
	Queued:    "34",
	Running:   "34",
	OK:        "32",
	Failed:    "31",
	Skipped:   "2",
	Cancelled: "2",
}

// Status returns the status word, colored beside the word when allowed.
// An unknown word, as another version's server may send, is returned as Line.
func (p *Printer) Status(word string) string {
	code, known := statusCode[word]
	if !known {
		return Line(word)
	}
	if !p.color {
		return word
	}
	return "\x1b[" + code + "m" + word + "\x1b[0m"
}

// IsTerminal reports whether f is a terminal, using the standard library only:
// a character device that is not /dev/null.
func IsTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(fi, null)
}
