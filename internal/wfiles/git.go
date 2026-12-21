package wfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/secrets"
)

type actorKey struct{}

// GitStatus reports what git_commit_on_save did after a workflow file change.
type GitStatus string

const (
	GitDisabled  GitStatus = ""          // git_commit_on_save is off
	GitCommitted GitStatus = "committed" // committed; Hash is the short commit hash
	GitSkipped   GitStatus = "skipped"   // intentionally not committed; Reason says why
	GitFailed    GitStatus = "failed"    // git failed; Reason says why
)

// GitResult is the outcome of git_commit_on_save for one workflow write or
// deletion. A skipped or failed commit never fails the file operation itself.
type GitResult struct {
	Status GitStatus `json:"status,omitempty"`
	Hash   string    `json:"hash,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

func WithActor(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, actorKey{}, name)
}

// EnableGit is called at startup, before sharing the store with writers.
func (s *Store) EnableGit(log io.Writer) { s.gitLog = log }

// commit runs under the file lock. Never include secret values in logs or
// let unrelated staged changes enter the workflow commit, and never commit
// into a parent repository outside the workflows or data folder.
func (s *Store) commit(ctx context.Context, path string, deleted bool) GitResult {
	if s.gitLog == nil {
		return GitResult{}
	}
	actor, _ := ctx.Value(actorKey{}).(string)
	if actor == "" {
		actor = "OnQ"
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	git := func(args ...string) (string, error) {
		args = append([]string{"--literal-pathspecs", "-c", "user.name=OnQ", "-c", "user.email=onq@localhost", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = s.dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	file := filepath.Base(path)
	verb := "save"
	if deleted {
		verb = "delete"
	}

	topOut, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			reason := "git is not installed"
			fmt.Fprintf(s.gitLog, "onq: Git commit failed after workflow %s: %s\n", verb, reason)
			return GitResult{Status: GitFailed, Reason: reason}
		}
		if strings.Contains(strings.ToLower(topOut), "not a git repository") {
			reason := "workflows folder is not a Git repository"
			fmt.Fprintf(s.gitLog, "onq: Git commit skipped after workflow %s: %s\n", verb, reason)
			return GitResult{Status: GitSkipped, Reason: reason}
		}
		reason := s.redactGitReason(firstGitReason(topOut, err))
		fmt.Fprintf(s.gitLog, "onq: Git commit failed after workflow %s: %s\n", verb, reason)
		return GitResult{Status: GitFailed, Reason: reason}
	}
	top := strings.TrimSpace(topOut)
	if !sameDir(top, s.dir) && !sameDir(top, filepath.Dir(s.dir)) {
		reason := "workflows folder sits inside a parent Git repository; initialize Git in the workflows or data folder"
		fmt.Fprintf(s.gitLog, "onq: Git commit skipped after workflow %s: %s\n", verb, reason)
		return GitResult{Status: GitSkipped, Reason: reason}
	}

	if deleted {
		if _, err := git("ls-files", "--error-unmatch", "--", file); err != nil {
			reason := "the workflow was never committed"
			fmt.Fprintf(s.gitLog, "onq: Git commit skipped after workflow %s: %s\n", verb, reason)
			return GitResult{Status: GitSkipped, Reason: reason}
		}
	} else {
		if out, err := git("add", "--intent-to-add", "--", file); err != nil {
			reason := s.redactGitReason(firstGitReason(out, err))
			fmt.Fprintf(s.gitLog, "onq: Git commit failed after workflow %s: %s\n", verb, reason)
			return GitResult{Status: GitFailed, Reason: reason}
		}
	}
	if out, err := git("commit", "--only", "--author", actor+" <onq@localhost>", "-m", "workflow: "+verb+" "+file, "--", file); err != nil {
		reason := s.redactGitReason(firstGitReason(out, err))
		fmt.Fprintf(s.gitLog, "onq: Git commit failed after workflow %s: %s\n", verb, reason)
		return GitResult{Status: GitFailed, Reason: reason}
	}
	hashOut, _ := git("rev-parse", "--short", "HEAD")
	return GitResult{Status: GitCommitted, Hash: strings.TrimSpace(hashOut)}
}

// GitSecretsWarning returns a warning when the data folder itself (the parent
// of the workflows folder) is the Git repository and the secrets file is not
// ignored by Git. Returns "" otherwise.
func (s *Store) GitSecretsWarning(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	runGit := func(dir string, args ...string) (string, error) {
		args = append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	topOut, err := runGit(s.dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	top := strings.TrimSpace(topOut)
	dataDir := filepath.Dir(s.dir)
	if !sameDir(top, dataDir) || sameDir(top, s.dir) {
		return ""
	}
	if _, err := runGit(dataDir, "check-ignore", "-q", "--", secrets.FileName); err == nil {
		return ""
	}
	return "git_commit_on_save is on with the data folder as the Git repository and secrets is not in .gitignore; initialize Git in workflows/ or add secrets, secrets.lock, users.yaml*, tokens.yaml*, onq.db*, serve.lock and .accounts-enabled to .gitignore"
}

func sameDir(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
}

func firstGitReason(output string, err error) string {
	s := strings.TrimSpace(output)
	if s == "" && err != nil {
		s = err.Error()
	}
	return oneLine(s)
}

func (s *Store) redactGitReason(msg string) string {
	msg = oneLine(msg)
	if s.secrets != nil {
		if sec, err := s.secrets(); err == nil && sec != nil {
			msg = secrets.NewRedactor(sec).String(msg)
		}
	}
	return oneLine(msg)
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const maxRunes = 200
	if r := []rune(s); len(r) > maxRunes {
		return string(r[:maxRunes-1]) + "…"
	}
	return s
}
