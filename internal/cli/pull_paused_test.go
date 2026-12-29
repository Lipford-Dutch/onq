package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

const (
	hookOn   = "name: Hello\non: {webhook: {path: /hooks/hello}}\nsteps:\n  - name: say\n    command: {argv: [echo, one]}\n"
	hookV2   = "name: Hello\non: {webhook: {path: /hooks/hello}}\nsteps:\n  - name: say\n    command: {argv: [echo, two]}\n"
	hookFlow = "{name: Hello, on: {webhook: {path: /hooks/hello}}, steps: [{name: say, command: {argv: [echo, one]}}]}\n"
)

// oneWorkflowServer is a server with one workflow, whose text a test reads
// and changes, and a data folder with ONQ_URL set to the server.
type oneWorkflowServer struct {
	t    *testing.T
	text string
	dir  string
	env  map[string]string
}

func newOneWorkflowServer(t *testing.T, text string) *oneWorkflowServer {
	s := &oneWorkflowServer{t: t, text: text, dir: t.TempDir()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			b, _ := io.ReadAll(r.Body)
			var in struct{ Text string }
			json.Unmarshal(b, &in)
			s.text = in.Text
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"slug": "hello", "text": s.text, "hash": sha256Hex([]byte(s.text))})
	}))
	t.Cleanup(srv.Close)
	s.env = map[string]string{"ONQ_DATA": s.dir, "ONQ_URL": srv.URL}
	return s
}

func (s *oneWorkflowServer) run(args ...string) string {
	s.t.Helper()
	code, stdout, stderr := runEnv(s.t, s.env, args...)
	if code != exit.OK {
		s.t.Fatalf("onq %v: exit %d: %s", args, code, stderr)
	}
	return stdout
}

func (s *oneWorkflowServer) path() string { return filepath.Join(s.dir, "workflows", "hello.yaml") }

// local is the pulled file's text and whether it is on.
func (s *oneWorkflowServer) local() (string, bool) {
	s.t.Helper()
	b, err := os.ReadFile(s.path())
	if err != nil {
		s.t.Fatal(err)
	}
	on, ok := workflowOn(string(b))
	if !ok {
		s.t.Fatalf("not a workflow: %s", b)
	}
	return string(b), on
}

// A pulled workflow is paused whatever the server's file says, and the
// command pull prints turns it on here although ONQ_URL names the server.
func TestPullArrivesPaused(t *testing.T) {
	for name, text := range map[string]string{
		"no key": hookOn,
		"true":   strings.Replace(hookOn, "\n", "\nenabled: true # live\n", 1),
		"yes":    "# note\nenabled:   true\n" + hookOn,
		"false":  strings.Replace(hookOn, "\n", "\nenabled: false\n", 1),
		"crlf":   strings.ReplaceAll(hookOn, "\n", "\r\n"),
	} {
		t.Run(name, func(t *testing.T) {
			s := newOneWorkflowServer(t, text)
			out := s.run("pull", "hello")
			if _, on := s.local(); on || !strings.Contains(out, "paused") {
				t.Fatalf("on=%v, pull prints %q", on, out)
			}
			lines := strings.Split(strings.TrimSpace(out), "\n")
			want := "onq --data " + s.dir + " resume hello"
			if last := strings.ReplaceAll(strings.TrimSpace(lines[len(lines)-1]), `"`, ""); last != want {
				t.Fatalf("pull names %q, want %q", last, want)
			}
			s.run("--data", s.dir, "resume", "hello")
			if _, on := s.local(); !on || s.text != text {
				t.Errorf("on=%v after resume, server has %q", on, s.text)
			}
		})
	}
}

// Pulling a change over a workflow that is on pauses it again. Pulling the
// same workflow leaves it on, and turning it on is not a local edit.
func TestPullOverWorkflowThatIsOn(t *testing.T) {
	s := newOneWorkflowServer(t, hookOn)
	s.run("pull", "hello")
	s.run("--data", s.dir, "resume", "hello")

	before, _ := s.local()
	out := s.run("pull", "hello")
	if after, on := s.local(); !on || after != before || !strings.Contains(out, "stays on") {
		t.Errorf("the same workflow: on=%v, changed=%v, %q", on, after != before, out)
	}

	s.text = hookV2
	out = s.run("pull", "hello")
	if text, on := s.local(); on || !strings.Contains(text, "two") || !strings.Contains(out, "was on here and is now paused") {
		t.Errorf("a changed workflow: on=%v, %q\n%s", on, out, text)
	}

	// An edit still needs --force, which also leaves it paused.
	s.run("--data", s.dir, "resume", "hello")
	text, _ := s.local()
	if err := os.WriteFile(s.path(), []byte(strings.Replace(text, "two", "mine", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runEnv(t, s.env, "pull", "hello"); code != exit.Error || !strings.Contains(stderr, "differs") {
		t.Errorf("pull over an edit: exit %d, %q", code, stderr)
	}
	s.run("pull", "hello", "--force")
	if text, on := s.local(); on || !strings.Contains(text, "two") {
		t.Errorf("after --force: on=%v\n%s", on, text)
	}
}

func TestPullEnable(t *testing.T) {
	for _, text := range []string{hookOn, strings.Replace(hookOn, "\n", "\nenabled: false\n", 1)} {
		s := newOneWorkflowServer(t, text)
		var res struct{ Enabled *bool }
		if json.Unmarshal([]byte(s.run("pull", "hello", "--json")), &res); res.Enabled == nil || *res.Enabled {
			t.Errorf("--json does not say it is paused: %v", res.Enabled)
		}
		s.run("pull", "hello", "--enable")
		if _, on := s.local(); !on {
			t.Error("--enable left it paused")
		}
	}
	s := newOneWorkflowServer(t, hookOn)
	s.run("pull", "hello", "--enable")
	if text, _ := s.local(); text != hookOn {
		t.Errorf("--enable changed the text: %q", text)
	}
}

// Pull, edit and push must not switch off the workflow on the server.
func TestPushLeavesServerOn(t *testing.T) {
	for _, text := range []string{hookOn, strings.Replace(hookOn, "\n", "\nenabled: true\n", 1)} {
		for _, eol := range []string{"\n", "\r\n"} {
			s := newOneWorkflowServer(t, text)
			s.run("pull", "hello")
			for _, word := range []string{"two", "three"} {
				local, _ := s.local()
				edited := strings.Replace(strings.Replace(local, "one", word, 1), "two", word, 1)
				if err := os.WriteFile(s.path(), []byte(strings.ReplaceAll(edited, "\n", eol)), 0o600); err != nil {
					t.Fatal(err)
				}
				out := s.run("push", "hello")
				if want := strings.Replace(text, "one", word, 1); s.text != want || !strings.Contains(out, "it is now on") {
					t.Errorf("the server has %q, want %q; push prints %q", s.text, want, out)
				}
				if _, on := s.local(); on {
					t.Error("push turned the local copy on")
				}
				if eol == "\r\n" {
					break
				}
			}
		}
	}

	// Paused on the server stays paused, and a pause made here stays here.
	off := strings.Replace(hookOn, "\n", "\nenabled: false\n", 1)
	s := newOneWorkflowServer(t, off)
	s.run("pull", "hello")
	s.run("push", "hello")
	if s.text != off {
		t.Errorf("a paused workflow was pushed as %q", s.text)
	}
	s = newOneWorkflowServer(t, hookOn)
	s.run("pull", "hello", "--enable")
	s.run("--data", s.dir, "pause", "hello")
	s.run("push", "hello")
	if s.text != hookOn {
		t.Errorf("a pause made here reached the server: %q", s.text)
	}
}

// A file whose on/off pull cannot change is not written at all.
func TestPullRefusesWhatItCannotPause(t *testing.T) {
	s := newOneWorkflowServer(t, hookFlow)
	code, _, stderr := runEnv(t, s.env, "pull", "hello")
	if _, err := os.Stat(s.path()); code != exit.Error || !os.IsNotExist(err) || !strings.Contains(stderr, "enabled") {
		t.Errorf("exit %d, file %v, stderr %q", code, err, stderr)
	}
	s.run("pull", "hello", "--enable")
}

// Against a real server: pull, edit and push keep the workflow on or paused
// as it was there, both ways, and a push to another slug makes a workflow
// that is on or paused as the copy is.
func TestPushKeepsServerState(t *testing.T) {
	for _, c := range []struct {
		name     string
		serverOn bool
		enable   bool
		says     string
	}{
		{"on, pulled paused", true, false, "On the server it is now on"},
		{"on, pulled on", true, true, ""},
		{"paused, pulled paused", false, false, ""},
		{"paused, pulled on", false, true, "On the server it is now paused"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srvDir, dir := t.TempDir(), t.TempDir()
			text := hookOn
			if !c.serverOn {
				text = strings.Replace(hookOn, "\n", "\nenabled: false\n", 1)
			}
			baseURL, tok, stop := startTestAPIServer(t, srvDir, secrets.Map{}, nil, nil)
			defer stop()
			remote := func(slug string) string { return filepath.Join(srvDir, "workflows", slug+".yaml") }
			if err := os.WriteFile(remote("hello"), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			s := &oneWorkflowServer{t: t, dir: dir, env: map[string]string{"ONQ_DATA": dir, "ONQ_URL": baseURL, "ONQ_TOKEN": tok}}
			args := []string{"pull", "hello"}
			if c.enable {
				args = append(args, "--enable")
			}
			s.run(args...)
			if _, on := s.local(); on != c.enable {
				t.Fatalf("pulled: on=%v", on)
			}
			old := "one"
			for _, word := range []string{"two", "three"} { // the second push has only what the first recorded
				local, _ := s.local()
				if err := os.WriteFile(s.path(), []byte(strings.Replace(local, old, word, 1)), 0o600); err != nil {
					t.Fatal(err)
				}
				old = word
				out := s.run("push", "hello")
				got, err := os.ReadFile(remote("hello"))
				if want := strings.Replace(text, "one", word, 1); err != nil || string(got) != want {
					t.Errorf("the server has %q (%v), want %q", got, err, want)
				}
				if !strings.Contains(out, c.says) || c.says == "" && strings.Contains(out, "On the server") {
					t.Errorf("push prints %q", out)
				}
			}
			out := s.run("push", "hello", "--slug", "copy")
			got, err := os.ReadFile(remote("copy"))
			if on, ok := workflowOn(string(got)); err != nil || !ok || on != c.enable {
				t.Errorf("the copy is on=%v (%v), want %v: %q", on, err, c.enable, got)
			}
			if strings.Contains(out, "On the server") || c.says != "" && !strings.Contains(out, "as your copy is") {
				t.Errorf("push --slug copy prints %q", out)
			}
			// The copy did not make push forget the first workflow.
			s.run("push", "hello")
			got, _ = os.ReadFile(remote("hello"))
			if on, _ := workflowOn(string(got)); on != c.serverOn {
				t.Errorf("after the copy, the server's workflow is on=%v", on)
			}
		})
	}
}

// Switching the copy on or off here never reaches the server, neither after a
// pull that left both alike nor after a push that did.
func TestPushIgnoresALocalSwitch(t *testing.T) {
	for _, serverOn := range []bool{true, false} {
		t.Run(fmt.Sprintf("server on=%v", serverOn), func(t *testing.T) {
			srvDir, dir := t.TempDir(), t.TempDir()
			text := hookOn
			if !serverOn {
				text = strings.Replace(hookOn, "\n", "\nenabled: false\n", 1)
			}
			baseURL, tok, stop := startTestAPIServer(t, srvDir, secrets.Map{}, nil, nil)
			defer stop()
			remote := filepath.Join(srvDir, "workflows", "hello.yaml")
			if err := os.WriteFile(remote, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			s := &oneWorkflowServer{t: t, dir: dir, env: map[string]string{"ONQ_DATA": dir, "ONQ_URL": baseURL, "ONQ_TOKEN": tok}}
			toggle := func(on bool) {
				verb := "pause"
				if on {
					verb = "resume"
				}
				s.run("--data", dir, verb, "hello")
			}
			last := "one"
			push := func(when string, extra ...string) {
				t.Helper()
				local, _ := s.local()
				next := last + "x"
				if err := os.WriteFile(s.path(), []byte(strings.Replace(local, "[echo, "+last+"]", "[echo, "+next+"]", 1)), 0o600); err != nil {
					t.Fatal(err)
				}
				last = next
				s.run(append([]string{"push", "hello"}, extra...)...)
				got, err := os.ReadFile(remote)
				if on, ok := workflowOn(string(got)); err != nil || !ok || on != serverOn || !strings.Contains(string(got), "[echo, "+next+"]") {
					t.Errorf("%s: the server is on=%v (%v), want %v: %s", when, on, err, serverOn, got)
				}
			}
			args := []string{"pull", "hello"}
			if serverOn {
				args = append(args, "--enable")
			}
			s.run(args...) // both alike
			toggle(!serverOn)
			push("switched after a matching pull")
			toggle(serverOn)
			push("alike again")
			toggle(!serverOn)
			push("switched after a push that left both alike")
			push("switched, with --force", "--force")
		})
	}

	// A workflow this machine made is no different.
	srvDir, dir := t.TempDir(), t.TempDir()
	baseURL, tok, stop := startTestAPIServer(t, srvDir, secrets.Map{}, nil, nil)
	defer stop()
	s := &oneWorkflowServer{t: t, dir: dir, env: map[string]string{"ONQ_DATA": dir, "ONQ_URL": baseURL, "ONQ_TOKEN": tok}}
	if err := os.MkdirAll(filepath.Dir(s.path()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path(), []byte(hookOn), 0o600); err != nil {
		t.Fatal(err)
	}
	s.run("push", "hello")
	s.run("--data", dir, "pause", "hello")
	s.run("push", "hello")
	if got, err := os.ReadFile(filepath.Join(srvDir, "workflows", "hello.yaml")); err != nil || string(got) != hookOn {
		t.Errorf("the server has %q (%v)", got, err)
	}
}

// A sync record from v0.6.0 or older does not say whether the server's
// workflow is on: the first push sends the copy's state, and records it for
// the next.
func TestPushFromAnOlderSyncRecord(t *testing.T) {
	off := strings.Replace(hookOn, "\n", "\nenabled: false\n", 1)
	s := newOneWorkflowServer(t, off)
	s.run("pull", "hello")
	s.run("--data", s.dir, "resume", "hello")
	sc, ok := readSidecar(s.path())
	if !ok || sc.Server != "false" || sc.Local == "" {
		t.Fatalf("the record is %+v", sc)
	}
	sc.Server, sc.Local = "", ""
	if err := writeSidecar(s.path(), sc); err != nil {
		t.Fatal(err)
	}
	s.run("push", "hello")
	if on, ok := workflowOn(s.text); !ok || !on {
		t.Errorf("the first push sent %q, want the copy's state, on", s.text)
	}
	s.run("--data", s.dir, "pause", "hello")
	s.run("push", "hello")
	if on, ok := workflowOn(s.text); !ok || !on {
		t.Errorf("the second push did not keep the server's state: %q", s.text)
	}
}

// push refuses rather than send a state it did not mean to.
func TestPushRefusesWhatItCannotKeep(t *testing.T) {
	s := newOneWorkflowServer(t, hookOn)
	s.run("pull", "hello")
	flow := strings.Replace(hookFlow, "{name: Hello,", "{name: Hello, enabled: false,", 1)
	if err := os.WriteFile(s.path(), []byte(flow), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runEnv(t, s.env, "push", "hello")
	if code != exit.Error || !strings.Contains(stderr, "is on on the server and paused here") || s.text != hookOn {
		t.Errorf("exit %d, %q, server has %q", code, stderr, s.text)
	}
}

// A pull that brings nothing does not touch the file. A new comment is a
// change.
func TestPullComparesText(t *testing.T) {
	s := newOneWorkflowServer(t, hookOn)
	s.run("pull", "hello", "--enable")
	before, err := os.Stat(s.path())
	if err != nil {
		t.Fatal(err)
	}
	s.run("pull", "hello")
	s.text = strings.Replace(hookOn, "\n", "\nenabled: false\n", 1) // only its state
	s.run("pull", "hello")
	after, err := os.Stat(s.path())
	if err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the file was replaced (%v)", err)
	}
	if _, on := s.local(); !on {
		t.Error("a change of state alone paused it")
	}
	s.run("push", "hello") // and the server's new state is the one push keeps
	if on, _ := workflowOn(s.text); on {
		t.Error("push switched the server's workflow on")
	}
	s.text = "# a note\n" + hookOn
	s.run("pull", "hello")
	if _, on := s.local(); on {
		t.Error("a new comment left it on")
	}
}

// The command pull prints names the folder and the workflow whatever
// characters they hold, and a shell expands nothing in it.
func TestPullPrintsALiteralCommand(t *testing.T) {
	for in, want := range map[string][2]string{ // Unix, then Windows; "" is no command
		"hello":            {"hello", "hello"},
		"/home/a/onq-data": {"/home/a/onq-data", "/home/a/onq-data"},
		`C:\Users\A~1\onq`: {`'C:\Users\A~1\onq'`, `C:\Users\A~1\onq`},
		"my data":          {"'my data'", `"my data"`},
		"caf\u00e9":        {"caf\u00e9", "caf\u00e9"},
		"~root":            {"'~root'", ""},
		"$HOME":            {"'$HOME'", ""},
		"a `id` b":         {"'a `id` b'", ""},
		"it's":             {`'it'\''s'`, ""},
		"100%":             {"'100%'", ""},
		"-x":               {"", ""},
		"a\nb":             {"", ""},
		"":                 {"", ""},
	} {
		for i, windows := range []bool{false, true} {
			if got, ok := shellWord(in, windows); got != want[i] || ok != (want[i] != "") {
				t.Errorf("shellWord(%q, %v) = %q, %v; want %q", in, windows, got, ok, want[i])
			}
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	skipWithoutShell(t)
	const slug = "it's $HOME $(id)"
	s := newOneWorkflowServer(t, hookOn)
	s.dir = filepath.Join(s.dir, "my $HOME data")
	s.env["ONQ_DATA"] = s.dir
	lines := strings.Split(strings.TrimSpace(s.run("pull", slug)), "\n")
	command := strings.TrimSpace(lines[len(lines)-1])
	b, err := exec.Command("/bin/sh", "-c", `onq() { printf '%s\n' "$@"; }; `+command).Output()
	want := []string{"--data", s.dir, "resume", slug}
	args := strings.Split(strings.TrimSpace(string(b)), "\n")
	if err != nil || !slices.Equal(args, want) {
		t.Fatalf("%s\nreaches onq as %q (%v), want %q", command, args, err, want)
	}
	s.run(args...)
	got, err := os.ReadFile(filepath.Join(s.dir, "workflows", slug+".yaml"))
	if on, _ := workflowOn(string(got)); err != nil || !on {
		t.Errorf("the command did not turn it on: %v, %q", err, got)
	}
}
