package out

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestStatusColor(t *testing.T) {
	cases := []struct {
		name string
		opts Options
		word string
		want string
	}{
		{"terminal ok", Options{Terminal: true}, OK, "\x1b[32mok\x1b[0m"},
		{"terminal running", Options{Terminal: true}, Running, "\x1b[34mrunning\x1b[0m"},
		{"terminal failed", Options{Terminal: true}, Failed, "\x1b[31mfailed\x1b[0m"},
		{"terminal skipped", Options{Terminal: true}, Skipped, "\x1b[2mskipped\x1b[0m"},
		{"not a terminal", Options{}, OK, "ok"},
		{"NO_COLOR set", Options{Terminal: true, NoColor: "1"}, Failed, "failed"},
		{"json", Options{Terminal: true, JSON: true}, Running, "running"},
		{"unknown word", Options{Terminal: true}, "weird", "weird"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := New(&bytes.Buffer{}, c.opts)
			if got := p.Status(c.word); got != c.want {
				t.Errorf("Status(%q) = %q, want %q", c.word, got, c.want)
			}
			if has := strings.Contains(p.Status(c.word), "\x1b"); c.word != "weird" && has != p.Color() {
				t.Errorf("escape present = %v but Color() = %v", has, p.Color())
			}
		})
	}
}

func TestIsTerminal(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if IsTerminal(f) {
		t.Error("a regular file is not a terminal")
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Skip("no null device")
	}
	defer null.Close()
	if IsTerminal(null) {
		t.Error("the null device is not a terminal")
	}
}
