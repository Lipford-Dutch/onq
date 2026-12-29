package wfiles

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

const validYAML = `name: Say hi
on:
  webhook:
    path: /hooks/hi
steps:
  - name: say
    command:
      argv: [echo, hi]
`

const validYAML2 = `name: Say bye
on:
  webhook:
    path: /hooks/bye
steps:
  - name: say
    command:
      argv: [echo, bye]
`

const invalidYAML = `name: Broken
on: {}
steps: []
`

func TestSlugValidation(t *testing.T) {
	dir := t.TempDir()
	st := New(Options{Dir: dir})
	// Path-escape and unsafe names are rejected everywhere (new and existing).
	unsafe := []string{
		"",
		".",
		"..",
		"../x",
		"a/b",
		`a\b`,
		"a\x00b",
		"/etc/passwd",
		"/abs/path",
		".hidden",
		strings.Repeat("a", maxSlugLen+1),
	}
	for _, slug := range unsafe {
		if err := ValidSlug(slug); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("ValidSlug(%q) = %v, want ErrInvalidSlug", slug, err)
		}
		if err := SafeSlug(slug); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("SafeSlug(%q) = %v, want ErrInvalidSlug", slug, err)
		}
		if _, err := st.Read(slug); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("Read(%q) = %v, want ErrInvalidSlug", slug, err)
		}
		if _, err := st.Create(context.Background(), slug, validYAML); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("Create(%q) = %v, want ErrInvalidSlug", slug, err)
		}
		if _, err := st.Save(context.Background(), slug, validYAML, ""); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("Save(%q) = %v, want ErrInvalidSlug", slug, err)
		}
		if _, err := st.DeleteResult(context.Background(), slug); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidSlug", slug, err)
		}
	}
	// Non-strict but safe names are rejected for NEW files (Create, Save when absent).
	newOnlyBad := []string{"-leading-dash", "_leading_under", "Upper", "foo.yaml", "My Flow", "v1.2"}
	for _, slug := range newOnlyBad {
		if err := ValidSlug(slug); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("ValidSlug(%q) = %v, want ErrInvalidSlug", slug, err)
		}
		if err := SafeSlug(slug); err != nil {
			t.Errorf("SafeSlug(%q) = %v, want nil", slug, err)
		}
		if _, err := st.Create(context.Background(), slug, validYAML); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("Create(%q) = %v, want ErrInvalidSlug", slug, err)
		}
		if _, err := st.Save(context.Background(), slug, validYAML, ""); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("Save new(%q) = %v, want ErrInvalidSlug", slug, err)
		}
	}
	for _, slug := range []string{"a", "hello-world", "new_lead_2", "0-test"} {
		if err := ValidSlug(slug); err != nil {
			t.Errorf("ValidSlug(%q) = %v, want nil", slug, err)
		}
	}
}

func TestExistingLegacySlugNames(t *testing.T) {
	dir := t.TempDir()
	st := New(Options{Dir: dir})
	ctx := context.Background()

	for _, slug := range []string{"My Flow", "v1.2"} {
		path := filepath.Join(dir, slug+".yaml")
		if err := os.WriteFile(path, []byte(validYAML), 0o644); err != nil {
			t.Fatal(err)
		}
		f, err := st.Read(slug)
		if err != nil {
			t.Fatalf("Read(%q): %v", slug, err)
		}
		if f.Text != validYAML {
			t.Fatalf("Read(%q) text = %q", slug, f.Text)
		}
		// Save over an existing legacy-named file succeeds.
		f2, err := st.Save(ctx, slug, validYAML2, f.Hash)
		if err != nil {
			t.Fatalf("Save(%q): %v", slug, err)
		}
		if f2.Text != validYAML2 {
			t.Fatalf("Save(%q) text = %q", slug, f2.Text)
		}
		// Delete works on an existing legacy-named file.
		if _, err := st.DeleteResult(context.Background(), slug); err != nil {
			t.Fatalf("Delete(%q): %v", slug, err)
		}
	}
}

func TestRedactionMarkRefused(t *testing.T) {
	dir := t.TempDir()
	st := New(Options{
		Dir: dir,
		Secrets: func() (secrets.Store, error) {
			return secrets.Map{"tok": "secret-value-1234"}, nil
		},
	})
	ctx := context.Background()
	withMask := strings.Replace(validYAML, "argv: [echo, hi]", `argv: [echo, "•••• ${secrets.tok}"]`, 1)

	v, err := st.Validate(ctx, "masked", withMask)
	if err != nil {
		t.Fatal(err)
	}
	if v.OK || len(v.Errors) != 1 || !strings.Contains(v.Messages[0], "${secrets.<name>}") {
		t.Fatalf("Validate with redaction mark: %+v", v)
	}
	var inv *InvalidError
	if _, err := st.Save(ctx, "masked", withMask, ""); !errors.As(err, &inv) {
		t.Fatalf("Save with redaction mark = %v, want *InvalidError", err)
	}
}

func TestCreateReadSaveDelete(t *testing.T) {
	dir := t.TempDir()
	st := New(Options{Dir: dir})
	ctx := context.Background()

	// Create writes the file with mode 0644 and returns its hash.
	f, err := st.Create(ctx, "hello", validYAML)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if f.Slug != "hello" || f.File != "hello.yaml" || f.Text != validYAML || f.Hash != Hash([]byte(validYAML)) {
		t.Fatalf("Create returned %+v", f)
	}
	fi, err := os.Stat(filepath.Join(dir, "hello.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o644 {
		t.Errorf("mode = %o, want 0644", fi.Mode().Perm())
	}

	// Create refuses an existing slug.
	if _, err := st.Create(ctx, "hello", validYAML2); !errors.Is(err, ErrExists) {
		t.Errorf("second Create = %v, want ErrExists", err)
	}

	// Read returns the same text and hash.
	got, err := st.Read("hello")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.Text != validYAML || got.Hash != f.Hash {
		t.Errorf("Read = %+v", got)
	}

	// Save with matching hash succeeds.
	f2, err := st.Save(ctx, "hello", validYAML2, got.Hash)
	if err != nil {
		t.Fatalf("Save with right hash: %v", err)
	}
	if f2.Hash == got.Hash || f2.Text != validYAML2 {
		t.Errorf("Save returned %+v", f2)
	}

	// Save with stale hash refuses with ErrConflict and leaves disk unchanged.
	if _, err := st.Save(ctx, "hello", validYAML, got.Hash); !errors.Is(err, ErrConflict) {
		t.Errorf("Save with stale hash = %v, want ErrConflict", err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "hello.yaml"))
	if string(raw) != validYAML2 {
		t.Errorf("stale Save changed disk: %q", raw)
	}

	// Delete removes the file; second Delete returns ErrNotFound.
	if _, err := st.DeleteResult(context.Background(), "hello"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.DeleteResult(context.Background(), "hello"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete = %v, want ErrNotFound", err)
	}
	if _, err := st.Read("hello"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Read after Delete = %v, want ErrNotFound", err)
	}
}

func TestInvalidNeverWritten(t *testing.T) {
	dir := t.TempDir()
	st := New(Options{Dir: dir})
	ctx := context.Background()

	// Create with invalid YAML writes nothing.
	_, err := st.Create(ctx, "bad", invalidYAML)
	var inv *InvalidError
	if !errors.As(err, &inv) || len(inv.Errors) == 0 {
		t.Fatalf("Create invalid = %v, want *InvalidError", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "bad.yaml")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("invalid Create left a file on disk: %v", statErr)
	}

	// Save with invalid YAML leaves existing file byte-for-byte unchanged.
	if _, err := st.Create(ctx, "good", validYAML); err != nil {
		t.Fatal(err)
	}
	_, err = st.Save(ctx, "good", invalidYAML, "")
	if !errors.As(err, &inv) || len(inv.Errors) == 0 {
		t.Fatalf("Save invalid = %v, want *InvalidError", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "good.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != validYAML {
		t.Errorf("invalid Save altered file on disk:\ngot:  %q\nwant: %q", raw, validYAML)
	}
}

func TestValidateIncludesSecretsAndMCP(t *testing.T) {
	dir := t.TempDir()
	wf := `name: MCP check
on:
  webhook:
    path: /hooks/m
steps:
  - name: call
    mcp:
      server: tracker
      tool: create
`
	// Without the server in config, Validate fails with the link error.
	st := New(Options{
		Dir: dir,
		Secrets: func() (secrets.Store, error) {
			return secrets.Map{}, nil
		},
		MCPServers: func() (map[string]config.MCPServer, error) {
			return map[string]config.MCPServer{}, nil
		},
	})
	v, err := st.Validate(context.Background(), "m", wf)
	if err != nil {
		t.Fatal(err)
	}
	if v.OK || len(v.Errors) != 1 || !strings.Contains(v.Messages[0], `MCP server "tracker" is not in config.yaml`) {
		t.Fatalf("Validate without server: %+v", v)
	}

	// With the server configured, needing a secret that is missing: reports missing secret.
	st2 := New(Options{
		Dir: dir,
		Secrets: func() (secrets.Store, error) {
			return secrets.Map{}, nil
		},
		MCPServers: func() (map[string]config.MCPServer, error) {
			return map[string]config.MCPServer{
				"tracker": {URL: "https://mcp.example.com", Headers: map[string]string{"Authorization": "Bearer ${secrets.tok}"}},
			}, nil
		},
	})
	v, err = st2.Validate(context.Background(), "m", wf)
	if err != nil {
		t.Fatal(err)
	}
	if v.OK || len(v.Errors) != 1 || !strings.Contains(v.Messages[0], `uses secret "tok", which is not defined`) {
		t.Fatalf("Validate missing secret: %+v", v)
	}

	// With both server and secret defined: OK.
	st3 := New(Options{
		Dir: dir,
		Secrets: func() (secrets.Store, error) {
			return secrets.Map{"tok": "secret-value-1234"}, nil
		},
		MCPServers: st2.mcpServers,
	})
	v, err = st3.Validate(context.Background(), "m", wf)
	if err != nil {
		t.Fatal(err)
	}
	if !v.OK || len(v.Errors) != 0 {
		t.Fatalf("Validate ok: %+v", v)
	}
}

func TestAtomicWriteCleansUpOnRenameFailure(t *testing.T) {
	dir := t.TempDir()
	// Put a directory at the target path so os.Rename fails.
	target := filepath.Join(dir, "blocked.yaml")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	st := New(Options{Dir: dir})
	if _, err := st.Save(context.Background(), "blocked", validYAML, ""); err == nil {
		t.Fatal("expected Save to fail when target is a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".onq-wfiles-") {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestSaveRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte(validYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "sym.yaml")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	st := New(Options{Dir: dir})
	f, err := st.Read("sym")
	if err != nil {
		t.Fatalf("Read symlink: %v", err)
	}
	if _, err := st.Save(context.Background(), "sym", validYAML2, f.Hash); !errors.Is(err, ErrSymlink) {
		t.Fatalf("Save over symlink = %v, want ErrSymlink", err)
	}
	// Symlink and target must both remain intact.
	fi, err := os.Lstat(link)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("sym.yaml is no longer a symlink: fi=%v err=%v", fi, err)
	}
	got, _ := os.ReadFile(outside)
	if string(got) != validYAML {
		t.Errorf("outside target changed: %q", got)
	}
	// Create over a dangling symlink is also refused with ErrSymlink.
	dangling := filepath.Join(dir, "dangling.yaml")
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing.yaml"), dangling); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create(context.Background(), "dangling", validYAML); !errors.Is(err, ErrSymlink) {
		t.Fatalf("Create over dangling symlink = %v, want ErrSymlink", err)
	}
}

func TestGitCommitsOnlyWorkflow(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "workflows")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	st := New(Options{Dir: dir})
	ctx := WithActor(t.Context(), "keith")
	if _, err := st.Create(ctx, "other", validYAML); err != nil {
		t.Fatal(err)
	}
	git("add", "workflows/other.yaml")
	var log strings.Builder
	st.EnableGit(&log)
	if _, err := st.Create(ctx, "hello", validYAML); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Save(ctx, "hello", validYAML2, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Save(ctx, "hello", validYAML2, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeleteResult(ctx, "hello"); err != nil {
		t.Fatal(err)
	}
	if git("log", "--format=%an") != "keith\nkeith\nkeith" || git("diff", "--cached", "--name-only") != "workflows/other.yaml" || git("ls-tree", "--name-only", "-r", "HEAD") != "" {
		t.Fatalf("unexpected history, log %s", log.String())
	}
	if !strings.Contains(log.String(), "unchanged") {
		t.Fatal(log.String())
	}
}

func TestMissingGitDoesNotUndoSave(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var log strings.Builder
	st := New(Options{Dir: t.TempDir()})
	st.EnableGit(&log)
	f, err := st.Save(t.Context(), "hello", validYAML, "")
	if err != nil {
		t.Fatal(err)
	}
	if f.Git.Status != GitFailed || f.Git.Reason == "" || strings.Contains(f.Git.Reason, "\n") {
		t.Fatalf("expected failed GitResult with one-line reason, got %+v", f.Git)
	}
	read, err := st.Read("hello")
	if err != nil || read.Text != validYAML || !strings.Contains(log.String(), "Git") || !strings.Contains(log.String(), f.Git.Reason) || strings.Contains(log.String(), validYAML) {
		t.Fatalf("expected saved workflow and safe warning with reason, log=%q", log.String())
	}
}

func TestGitCommitOutcomeAndParentRepoGuard(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	// 1. Committed & skipped-unchanged & delete outcomes in a dedicated repo.
	repo := t.TempDir()
	wfDir := filepath.Join(repo, "workflows")
	if err := os.MkdirAll(wfDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := runGit(repo, "init", "-q"); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	var log strings.Builder
	st := New(Options{Dir: wfDir})
	st.EnableGit(&log)
	ctx := WithActor(t.Context(), "keith")

	f1, err := st.Create(ctx, "hello", validYAML)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if f1.Git.Status != GitCommitted || f1.Git.Hash == "" {
		t.Fatalf("Create GitResult = %+v, want committed with short hash", f1.Git)
	}
	head, err := runGit(repo, "rev-parse", "--short", "HEAD")
	if err != nil || f1.Git.Hash != head {
		t.Fatalf("Create hash = %q, HEAD = %q (err=%v)", f1.Git.Hash, head, err)
	}

	// Unchanged save reports skipped.
	f2, err := st.Save(ctx, "hello", validYAML, f1.Hash)
	if err != nil {
		t.Fatalf("unchanged Save: %v", err)
	}
	if f2.Git.Status != GitSkipped || f2.Git.Reason == "" {
		t.Fatalf("unchanged Save GitResult = %+v, want skipped with reason", f2.Git)
	}

	// DeleteResult reports committed with short hash.
	delRes, err := st.DeleteResult(ctx, "hello")
	if err != nil {
		t.Fatalf("DeleteResult: %v", err)
	}
	if delRes.Status != GitCommitted || delRes.Hash == "" {
		t.Fatalf("DeleteResult = %+v, want committed with short hash", delRes)
	}

	// 2. Nested workflows folder inside a larger parent repo must NOT commit into the parent repo.
	parentRepo := t.TempDir()
	if out, err := runGit(parentRepo, "init", "-q"); err != nil {
		t.Fatalf("parent git init: %v %s", err, out)
	}
	nestedDir := filepath.Join(parentRepo, "sub", "data", "workflows")
	if err := os.MkdirAll(nestedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var nestedLog strings.Builder
	nested := New(Options{Dir: nestedDir})
	nested.EnableGit(&nestedLog)

	nf, err := nested.Create(ctx, "hello", validYAML)
	if err != nil {
		t.Fatalf("nested Create: %v", err)
	}
	if nf.Git.Status != GitSkipped || nf.Git.Reason == "" {
		t.Fatalf("nested Create GitResult = %+v, want skipped with reason", nf.Git)
	}
	if !strings.Contains(nestedLog.String(), nf.Git.Reason) {
		t.Fatalf("nested log %q missing reason %q", nestedLog.String(), nf.Git.Reason)
	}
	if out, err := runGit(parentRepo, "rev-list", "--count", "--all"); err != nil || out != "0" {
		t.Fatalf("parent repo should have 0 commits, got %q (err=%v)", out, err)
	}

	ndel, err := nested.DeleteResult(ctx, "hello")
	if err != nil {
		t.Fatalf("nested DeleteResult: %v", err)
	}
	if ndel.Status != GitSkipped || ndel.Reason == "" {
		t.Fatalf("nested DeleteResult = %+v, want skipped with reason", ndel)
	}
	if out, err := runGit(parentRepo, "rev-list", "--count", "--all"); err != nil || out != "0" {
		t.Fatalf("parent repo should still have 0 commits after delete, got %q (err=%v)", out, err)
	}

	// 3. Deleting a workflow that was never committed skips cleanly instead of failing:
	// (a) untracked file, (b) intent-to-add entry in index with existing commits, and
	// (c) repository with no commits yet.
	if err := os.WriteFile(filepath.Join(wfDir, "untracked.yaml"), []byte(validYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	uDel, err := st.DeleteResult(ctx, "untracked")
	if err != nil {
		t.Fatalf("DeleteResult untracked: %v", err)
	}
	if uDel.Status != GitSkipped || uDel.Reason != "the workflow was never committed" {
		t.Fatalf("untracked DeleteResult = %+v, want skipped 'the workflow was never committed'", uDel)
	}

	if err := os.WriteFile(filepath.Join(wfDir, "staged.yaml"), []byte(validYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runGit(wfDir, "add", "--intent-to-add", "--", "staged.yaml"); err != nil {
		t.Fatalf("git add -N: %v %s", err, out)
	}
	sDel, err := st.DeleteResult(ctx, "staged")
	if err != nil {
		t.Fatalf("DeleteResult intent-to-add: %v", err)
	}
	if sDel.Status != GitSkipped || sDel.Reason != "the workflow was never committed" {
		t.Fatalf("intent-to-add DeleteResult = %+v, want skipped 'the workflow was never committed'", sDel)
	}

	emptyRepo := t.TempDir()
	emptyWfDir := filepath.Join(emptyRepo, "workflows")
	if err := os.MkdirAll(emptyWfDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := runGit(emptyRepo, "init", "-q"); err != nil {
		t.Fatalf("emptyRepo git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(emptyWfDir, "never.yaml"), []byte(validYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runGit(emptyWfDir, "add", "--intent-to-add", "--", "never.yaml"); err != nil {
		t.Fatalf("emptyRepo git add -N: %v %s", err, out)
	}
	var emptyLog strings.Builder
	emptyStore := New(Options{Dir: emptyWfDir})
	emptyStore.EnableGit(&emptyLog)
	eDel, err := emptyStore.DeleteResult(ctx, "never")
	if err != nil {
		t.Fatalf("emptyRepo DeleteResult: %v", err)
	}
	if eDel.Status != GitSkipped || eDel.Reason != "the workflow was never committed" {
		t.Fatalf("emptyRepo DeleteResult = %+v, want skipped 'the workflow was never committed'", eDel)
	}

	// 4. GitSecretsWarning warns when data folder is the repo and secrets is not ignored.
	if warn := st.GitSecretsWarning(ctx); warn == "" || !strings.Contains(warn, ".gitignore") {
		t.Fatalf("expected GitSecretsWarning when data folder is repo without .gitignore, got %q", warn)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("secrets\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if warn := st.GitSecretsWarning(ctx); warn != "" {
		t.Fatalf("expected no GitSecretsWarning once secrets is in .gitignore, got %q", warn)
	}
	// When workflows/ itself is the repo, no warning is emitted.
	wfRepo := filepath.Join(t.TempDir(), "workflows")
	if err := os.MkdirAll(wfRepo, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := runGit(wfRepo, "init", "-q"); err != nil {
		t.Fatalf("wfRepo git init: %v %s", err, out)
	}
	if warn := New(Options{Dir: wfRepo}).GitSecretsWarning(ctx); warn != "" {
		t.Fatalf("expected no GitSecretsWarning when workflows/ is the repo, got %q", warn)
	}
}
