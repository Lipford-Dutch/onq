package triggers

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Lipford-Dutch/onq/internal/secrets"
)

// Logger writes one line per event: time=... event=... key=value, with the
// time absolute in UTC and every value redacted. Payload bodies are never
// passed to it.
type Logger struct {
	mu  sync.Mutex
	w   io.Writer
	red *secrets.Redactor
	now func() time.Time
}

// NewLogger returns a Logger writing to w.
func NewLogger(w io.Writer, red *secrets.Redactor) *Logger {
	if red == nil {
		red = secrets.NewRedactor(secrets.Map{})
	}
	return &Logger{w: w, red: red, now: time.Now}
}

// SetRedactor replaces the redactor, after the secrets were read again.
func (l *Logger) SetRedactor(red *secrets.Redactor) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.red = red
}

// Log writes one event with key, value pairs.
func (l *Logger) Log(event string, kv ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	b.WriteString("time=" + l.now().UTC().Format("2006-01-02T15:04:05.000Z07:00"))
	b.WriteString(" event=" + event)
	for i := 0; i+1 < len(kv); i += 2 {
		v := kv[i+1]
		if d, ok := v.(time.Duration); ok {
			v = d.Round(time.Millisecond)
		}
		fmt.Fprintf(&b, " %s=%s", kv[i], logValue(l.red.String(fmt.Sprint(v))))
	}
	b.WriteByte('\n')
	io.WriteString(l.w, b.String())
}

// logValue quotes a value that would not read as one word.
func logValue(s string) string {
	if s == "" || strings.ContainsAny(s, " \"=\\") || strings.ContainsFunc(s, func(r rune) bool { return !strconv.IsPrint(r) }) {
		return strconv.Quote(s)
	}
	return s
}
