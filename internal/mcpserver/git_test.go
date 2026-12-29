package mcpserver

import (
	"io"
	"os/exec"
	"strings"
	"testing"
)

// TestWriteToolsCarryGitOutcome checks that write_workflow, pause_workflow
// and delete_workflow say what git_commit_on_save did, and say nothing when
// it is off.
func TestWriteToolsCarryGitOutcome(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	git := func(t *testing.T, dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	type outcome struct {
		Git *struct {
			Status string `json:"status"`
			Hash   string `json:"hash"`
			Reason string `json:"reason"`
		} `json:"git"`
	}
	call := func(t *testing.T, b Backend, tool string, args map[string]any) outcome {
		t.Helper()
		var o outcome
		decodeResult(t, callTool(t, connectInMemory(t, b), tool, args), &o)
		return o
	}

	t.Run("committed and skipped", func(t *testing.T) {
		data := t.TempDir()
		writeWF(t, data, "keep", hook("keep"))
		git(t, data, "init", "-q")
		b := testFolderBackend(FolderOptions{DataDir: data})
		b.Files().EnableGit(io.Discard)
		o := call(t, b, "write_workflow", map[string]any{"slug": "a", "text": hook("a")})
		if o.Git == nil || o.Git.Status != "committed" || o.Git.Hash != git(t, data, "rev-parse", "--short", "HEAD") {
			t.Fatalf("write: %+v", o.Git)
		}
		if o = call(t, b, "write_workflow", map[string]any{"slug": "a", "text": hook("a")}); o.Git == nil || o.Git.Status != "skipped" || o.Git.Reason == "" {
			t.Fatalf("unchanged write: %+v", o.Git)
		}
		if o = call(t, b, "pause_workflow", map[string]any{"slug": "a"}); o.Git == nil || o.Git.Status != "committed" {
			t.Fatalf("pause: %+v", o.Git)
		}
		if o = call(t, b, "delete_workflow", map[string]any{"slug": "a"}); o.Git == nil || o.Git.Status != "committed" {
			t.Fatalf("delete: %+v", o.Git)
		}
		if o = call(t, b, "delete_workflow", map[string]any{"slug": "keep"}); o.Git == nil || o.Git.Status != "skipped" {
			t.Fatalf("delete of a file never committed: %+v", o.Git)
		}
	})
	t.Run("failed", func(t *testing.T) {
		data := t.TempDir()
		b := testFolderBackend(FolderOptions{DataDir: data})
		b.Files().EnableGit(io.Discard)
		t.Setenv("PATH", t.TempDir())
		if o := call(t, b, "write_workflow", map[string]any{"slug": "a", "text": hook("a")}); o.Git == nil || o.Git.Status != "failed" || o.Git.Reason == "" {
			t.Fatalf("write without git: %+v", o.Git)
		}
	})
	t.Run("off", func(t *testing.T) {
		b := testFolderBackend(FolderOptions{DataDir: t.TempDir()})
		cs := connectInMemory(t, b)
		for _, res := range []string{
			toolText(callTool(t, cs, "write_workflow", map[string]any{"slug": "a", "text": hook("a")})),
			toolText(callTool(t, cs, "delete_workflow", map[string]any{"slug": "a"})),
		} {
			if strings.Contains(res, `"git"`) {
				t.Fatalf("git_commit_on_save off, the answer has git: %s", res)
			}
		}
	})
}
