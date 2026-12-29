package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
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
				if want := strings.Replace(text, "one", word, 1); s.text != want || !strings.Contains(out, "stays on") {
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

	// Paused on the server stays paused; paused here after a push from a
	// copy that was on is sent as written.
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
	if on, ok := workflowOn(s.text); on || !ok {
		t.Errorf("a pause made here did not reach the server: %q", s.text)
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
