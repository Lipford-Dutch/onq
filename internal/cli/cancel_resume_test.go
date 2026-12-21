package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// A cancelled run shows who cancelled it and, for a for_each step, each
// item; rerun --check shows the plan, and refuses a redacted output.
func TestCancelledRunAndRerunCheck(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	env := withClock(fixtureSecrets)
	flag := filepath.Join(t.TempDir(), "flag")
	started := filepath.Join(t.TempDir(), "started")
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(dir, "workflows", name+".yaml"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("leaky", `name: Leaky
on: {webhook: {path: /hooks/leaky}}
steps:
  - name: login
    command: {argv: [echo, "${secrets.api_token}"]}
  - name: b
    command: {argv: [test, -f, `+flag+`]}
`)
	write("charge", `name: Charge
on: {webhook: {path: /hooks/charge}}
steps:
  - name: charge
    for_each: [a, b, c]
    retry: {attempts: 2, delay: 1ms}
    command: {argv: [sh, -c, 'test $0 != c || { touch "$1"; sleep 5; }', "${item}", `+started+`]}
`)
	// Run 1: login's output holds a secret, b fails.
	if code, o, e := runEnv(t, env, "--data", dir, "run", "leaky"); code != exit.RunFailed {
		t.Fatalf("run leaky %d %s%s", code, o, e)
	}
	// Run 2: charge, cancelled by keith while item c runs.
	src, _ := os.ReadFile(filepath.Join(dir, "workflows", "charge.yaml"))
	wf, errs := workflow.Parse("charge.yaml", src, nil)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(started); err == nil {
				break
			}
		}
		cancel(engine.Cancelled{By: "keith"})
	}()
	res := engine.Run(ctx, wf, nil, engine.Options{Recorder: db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{Trigger: "manual"})})
	db.Close()
	if res.Status != out.Cancelled || res.ID != 2 {
		t.Fatalf("run 2: %s %d", res.Status, res.ID)
	}

	cases := []struct {
		name   string
		args   []string
		code   int
		stdout []string
		stderr string
	}{
		{"show cancelled", []string{"show", "2"}, exit.OK, []string{"run 2  charge  cancelled by keith", "cancelled  charge", "cancelled by keith", "item 0  ok           attempt 1", "item 2  cancelled    attempt 1"}, ""},
		{"show --json", []string{"show", "2", "--json"}, exit.OK, []string{`"cancelled_by":"keith"`, `"status":"cancelled"`, `"failed_index":2`}, ""},
		{"runs --status cancelled", []string{"runs", "--status", "cancelled"}, exit.OK, []string{"cancelled    2  charge"}, ""},
		{"check cancelled", []string{"rerun", "2", "--check"}, exit.OK, []string{"starts at step charge", "keeps items 0, 1 of charge"}, ""},
		{"check refused", []string{"rerun", "1", "--check"}, exit.Invalid, []string{"starts at step b", "reuses the stored output of login"}, `step "login" (a secret in it was redacted) cannot be passed on; onq rerun 1 --all re-runs every step`},
		{"rerun refused", []string{"rerun", "1"}, exit.Invalid, nil, "onq rerun 1 --all"},
		{"check --all", []string{"rerun", "1", "--all", "--check"}, exit.OK, []string{"runs every step of leaky"}, ""},
		{"check --from", []string{"rerun", "1", "--from", "login", "--check"}, exit.OK, []string{"starts at step login"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := runEnv(t, env, append([]string{"--data", dir}, c.args...)...)
			ok := code == c.code && strings.Contains(stderr, c.stderr)
			for _, w := range c.stdout {
				ok = ok && strings.Contains(stdout, w)
			}
			if !ok {
				t.Errorf("exit %d (want %d)\nstdout %s\nstderr %s", code, c.code, stdout, stderr)
			}
		})
	}
	// --check started nothing.
	db, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if runs, _ := db.List(store.Filter{}); len(runs) != 2 {
		t.Fatalf("%d runs after --check", len(runs))
	}
}
