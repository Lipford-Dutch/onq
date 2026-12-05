package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/users"
)

// usersRun runs onq users with stdin and, when typed is not nil, a
// terminal that answers each password prompt from typed in turn.
func usersRun(t *testing.T, data, stdin string, typed []string, args ...string) (int, string, string) {
	t.Helper()
	var o, e bytes.Buffer
	env := Env{
		Stdin: strings.NewReader(stdin), Stdout: &o, Stderr: &e,
		Getenv: func(string) string { return "" }, Version: "test",
	}
	if typed != nil {
		env.StdinTerminal = true
		env.ReadPassword = func() (string, error) {
			if len(typed) == 0 {
				return "", errors.New("no more input")
			}
			p := typed[0]
			typed = typed[1:]
			return p, nil
		}
	}
	code := Run(append([]string{"--data", data, "users"}, args...), env)
	return code, o.String(), e.String()
}

const (
	pwAdmin  = "admin-password-81"
	pwViewer = "viewer-password-27"
)

func TestUsersCommand(t *testing.T) {
	data := t.TempDir()
	path := filepath.Join(data, users.FileName)
	var seen strings.Builder
	run := func(stdin string, typed []string, args ...string) (int, string) {
		t.Helper()
		code, o, e := usersRun(t, data, stdin, typed, args...)
		seen.WriteString(o + e)
		return code, o + e
	}

	if code, out := run("", nil, "list"); code != exit.OK || !strings.Contains(out, "No accounts yet") {
		t.Errorf("empty list: %d %s", code, out)
	}
	// The first account, from standard input, is an admin.
	if code, out := run(pwAdmin+"\n", nil, "add", "keith", "--display", "Keith B"); code != exit.OK || !strings.Contains(out, "added as admin") {
		t.Fatalf("add: %d %s", code, out)
	}
	// From a terminal, asked twice; the second account is a viewer.
	if code, out := run("", []string{pwViewer, pwViewer}, "add", "ann"); code != exit.OK || !strings.Contains(out, "added as viewer") ||
		!strings.Contains(out, "Password for ann: ") || !strings.Contains(out, "Again: ") {
		t.Fatalf("add from a terminal: %d %s", code, out)
	}
	if code, out := run("", []string{pwViewer, pwViewer + "x"}, "add", "bo"); code != exit.Error || !strings.Contains(out, "differ") {
		t.Errorf("two different passwords: %d %s", code, out)
	}
	if code, out := run("short\n", nil, "add", "bo"); code != exit.Error || !strings.Contains(out, "at least 10") {
		t.Errorf("short password: %d %s", code, out)
	}
	if code, out := run("line-one-pass\nline-two-pass\n", nil, "add", "bo"); code != exit.Error || !strings.Contains(out, "more than one line") {
		t.Errorf("two lines: %d %s", code, out)
	}
	if code, _ := run(pwViewer+"\n", nil, "add", "Bad Name"); code != exit.Usage {
		t.Errorf("bad name: %d", code)
	}
	if code, _ := run(pwViewer+"\n", nil, "add", "bo", "--role", "owner"); code != exit.Usage {
		t.Errorf("bad role: %d", code)
	}
	if code, out := run(pwViewer+"\n", nil, "add", "ann"); code != exit.Error || !strings.Contains(out, "already exists") {
		t.Errorf("duplicate: %d %s", code, out)
	}
	if code, _ := run("", nil, "add", "bo", "extra"); code != exit.Usage {
		t.Errorf("extra argument: %d", code)
	}

	code, o, _ := usersRun(t, data, "", nil, "list", "--json")
	if code != exit.OK {
		t.Fatal(code)
	}
	golden(t, "users-list.json", o)
	code, o, _ = usersRun(t, data, "", nil, "list")
	if code != exit.OK {
		t.Fatal(code)
	}
	golden(t, "users-list.txt", o)
	seen.WriteString(o)

	// Roles, the last admin, unknown names.
	if code, out := run("", nil, "role", "keith", "editor"); code != exit.Error || !strings.Contains(out, "last admin") {
		t.Errorf("demote the last admin: %d %s", code, out)
	}
	if code, out := run("", nil, "rm", "keith"); code != exit.Error || !strings.Contains(out, "last admin") {
		t.Errorf("remove the last admin: %d %s", code, out)
	}
	if code, _ := run("", nil, "role", "ann", "boss"); code != exit.Usage {
		t.Errorf("bad role: %d", code)
	}
	for _, args := range [][]string{{"rm", "nobody"}, {"role", "nobody", "viewer"}, {"passwd", "nobody"}} {
		if code, _ := run(pwViewer+"\n", nil, args...); code != exit.NotFound {
			t.Errorf("%v: %d, want 3", args, code)
		}
	}
	if code, _ := run("", nil, "role", "ann", "editor"); code != exit.OK {
		t.Errorf("role: %d", code)
	}
	if code, _ := run("new-viewer-pass-3\n", nil, "passwd", "ann"); code != exit.OK {
		t.Errorf("passwd: %d", code)
	}
	s, err := users.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := s.Verify("ann", "new-viewer-pass-3"); !ok || a.Role != users.Editor {
		t.Errorf("ann after passwd and role: %+v %v", a, ok)
	}
	if code, _ := run("", nil, "rm", "ann"); code != exit.OK {
		t.Errorf("rm: %d", code)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("users.yaml mode %v", fi.Mode())
		}
		os.Chmod(path, 0o644)
		if code, out := run("", nil, "list"); code != exit.Error || !strings.Contains(out, "chmod 600") {
			t.Errorf("readable file: %d %s", code, out)
		}
		os.Chmod(path, 0o600)
	}

	// A very long piped password reports the limit rather than the read-buffer cap.
	if code, out := run(strings.Repeat("a", 5000)+"\n", nil, "add", "huge"); code != exit.Error || !strings.Contains(out, "longer than 256 characters") || strings.Contains(out, "1026") {
		t.Errorf("huge password: %d %s", code, out)
	}

	// No password and no hash is ever printed.
	b, _ := os.ReadFile(path)
	hash := string(b[bytes.Index(b, []byte("pbkdf2-sha256$")):][:40])
	for _, secret := range []string{pwAdmin, pwViewer, "new-viewer-pass-3", "pbkdf2", hash} {
		if strings.Contains(seen.String(), secret) {
			t.Errorf("%q appears in the output", secret)
		}
	}
}
