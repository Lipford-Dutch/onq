package web

import (
	"strings"
	"testing"
)

// Control and bidirectional characters a run's error holds reach the page
// escaped, never raw; and a workflow file whose name holds them is shown
// as invalid, without the name.
func TestControlCharactersEscaped(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{
		"hostile.yaml": "name: Hostile\non: {webhook: {path: /hooks/hostile}}\nsteps:\n  - name: echo\n    command: {argv: [sh, -c, 'printf \"\\033[31mRED \\342\\200\\256evil\\007\" >&2; exit 3']}\n",
		"oldname.yaml": "name: \"old \\u001b[31mname \\u202eevil\"\non: {webhook: {path: /hooks/old}}\nsteps:\n  - name: s\n    stop: ok\n",
	})
	run := s.fire(t, "hostile", "{}")
	for _, path := range []string{run, "/", "/runs", "/workflows/hostile", "/workflows/oldname"} {
		_, body, _ := s.get(t, path)
		for _, raw := range []string{"\x1b", "\x07", "\u202e"} {
			if strings.Contains(body, raw) {
				i := strings.Index(body, raw)
				t.Errorf("%s holds %q raw: %q", path, raw, body[max(0, i-300):min(len(body), i+100)])
			}
		}
		if path == run && !strings.Contains(body, `\u001b[31mRED \u202eevil\u0007`) {
			t.Errorf("%s does not show the error escaped:\n%s", path, body)
		}
	}
}
