package wfiles

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

type actorKey struct{}

func WithActor(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, actorKey{}, name)
}

// EnableGit is called at startup, before sharing the store with writers.
func (s *Store) EnableGit(log io.Writer) { s.gitLog = log }

// commit runs under the file lock. Never include Git output in logs or
// let unrelated staged changes enter the workflow commit.
func (s *Store) commit(ctx context.Context, path string, deleted bool) {
	if s.gitLog == nil {
		return
	}
	actor, _ := ctx.Value(actorKey{}).(string)
	if actor == "" {
		actor = "OnQ"
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	git := func(args ...string) error {
		args = append([]string{"--literal-pathspecs", "-c", "user.name=OnQ", "-c", "user.email=onq@localhost", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = s.dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		return cmd.Run()
	}
	file := filepath.Base(path)
	verb := "save"
	if deleted {
		verb = "delete"
	} else if err := git("add", "--intent-to-add", "--", file); err != nil {
		fmt.Fprintln(s.gitLog, "onq: workflow saved but Git could not prepare the commit")
		return
	}
	if err := git("commit", "--only", "--author", actor+" <onq@localhost>", "-m", "workflow: "+verb+" "+file, "--", file); err != nil {
		fmt.Fprintln(s.gitLog, "onq: Git commit skipped or failed after workflow "+verb)
	}
}
