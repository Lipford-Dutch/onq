package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

// A refused `secrets set` leaves nothing behind: no data folder, no lock.
func TestSecretsSetRefusedCreatesNothing(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home, "LocalAppData": filepath.Join(home, "AppData", "Local")}
	for _, c := range []struct{ name, value string }{
		{"zz", "v"}, // too short
		{"zz", ""},  // empty
		{"Bad-Name", "longenough-value"},
	} {
		var o, e bytes.Buffer
		code := Run([]string{"secrets", "set", c.name}, Env{
			Stdin: strings.NewReader(c.value), Stdout: &o, Stderr: &e,
			Getenv: func(k string) string { return env[k] },
		})
		if code == exit.OK {
			t.Fatalf("secrets set %s accepted %q", c.name, c.value)
		}
		entries, _ := os.ReadDir(home)
		if len(entries) != 0 {
			var names []string
			filepath.Walk(home, func(p string, _ os.FileInfo, _ error) error { names = append(names, p); return nil })
			t.Fatalf("secrets set %s %q left %v", c.name, c.value, names)
		}
	}
}
