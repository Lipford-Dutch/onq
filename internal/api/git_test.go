package api

import (
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type gitAnswer struct {
	Git *struct {
		Status string `json:"status"`
		Hash   string `json:"hash"`
		Reason string `json:"reason"`
	} `json:"git"`
}

// TestWriteAnswersCarryGitOutcome checks that the REST write, toggle and
// delete answers say what git_commit_on_save did, and say nothing when it
// is off.
func TestWriteAnswersCarryGitOutcome(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	body := func(text string) string {
		b, _ := json.Marshal(map[string]string{"slug": "two", "text": text})
		return string(b)
	}
	text := strings.Replace(hookYAML, "/hooks/x", "/hooks/two", 1)
	answer := func(t *testing.T, code int, rr interface {
		Result() *http.Response
	}) gitAnswer {
		t.Helper()
		resp := rr.Result()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != code {
			t.Fatalf("status %d, want %d: %s", resp.StatusCode, code, raw)
		}
		var a gitAnswer
		_ = json.Unmarshal(raw, &a)
		return a
	}

	t.Run("committed and skipped", func(t *testing.T) {
		env := newTestEnv(t)
		gitIn(t, env.dir, "init", "-q")
		env.files.EnableGit(io.Discard)
		a := answer(t, 201, env.do("POST", "/api/v1/workflows", env.adminToken, body(text), nil))
		if a.Git == nil || a.Git.Status != "committed" || a.Git.Hash != gitIn(t, env.dir, "rev-parse", "--short", "HEAD") {
			t.Fatalf("create: %+v", a.Git)
		}
		a = answer(t, 200, env.do("PUT", "/api/v1/workflows/two", env.adminToken, body(text), nil))
		if a.Git == nil || a.Git.Status != "skipped" || a.Git.Reason == "" {
			t.Fatalf("unchanged put: %+v", a.Git)
		}
		a = answer(t, 200, env.do("POST", "/api/v1/workflows/two/pause", env.adminToken, "", nil))
		if a.Git == nil || a.Git.Status != "committed" {
			t.Fatalf("pause: %+v", a.Git)
		}
		a = answer(t, 200, env.do("DELETE", "/api/v1/workflows/two", env.adminToken, "", nil))
		if a.Git == nil || a.Git.Status != "committed" || a.Git.Hash != gitIn(t, env.dir, "rev-parse", "--short", "HEAD") {
			t.Fatalf("delete: %+v", a.Git)
		}
	})
	t.Run("failed", func(t *testing.T) {
		env := newTestEnv(t)
		env.files.EnableGit(io.Discard)
		t.Setenv("PATH", t.TempDir())
		a := answer(t, 201, env.do("POST", "/api/v1/workflows", env.adminToken, body(text), nil))
		if a.Git == nil || a.Git.Status != "failed" || a.Git.Reason == "" {
			t.Fatalf("create without git: %+v", a.Git)
		}
	})
	t.Run("off", func(t *testing.T) {
		env := newTestEnv(t)
		for _, rr := range []string{
			env.do("POST", "/api/v1/workflows", env.adminToken, body(text), nil).Body.String(),
			env.do("DELETE", "/api/v1/workflows/two", env.adminToken, "", nil).Body.String(),
		} {
			if strings.Contains(rr, `"git"`) {
				t.Fatalf("git_commit_on_save off, the answer has git: %s", rr)
			}
		}
	})
}

const hookYAML = "name: Two\non:\n  webhook:\n    path: /hooks/x\nsteps:\n  - name: say\n    command:\n      argv: [echo, hi]\n"
