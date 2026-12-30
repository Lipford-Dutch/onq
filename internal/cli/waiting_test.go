package cli

import (
	"fmt"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/store/storetest"
)

// A rerun that has not started yet is not resumed by onq rerun, nor planned
// by --check, not even from its first step by name; --all runs every step.
func TestRerunNotStartedCLI(t *testing.T) {
	skipWithoutShell(t)
	data := mcpData(t, "", map[string]string{"send": storetest.Send})
	db, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id := fmt.Sprint(storetest.WaitingSend(t, db, "send"))
	msg := storetest.NotStarted + "onq rerun " + id + " --all re-runs every step\n"
	for _, c := range []struct {
		args   []string
		stderr string
	}{
		{[]string{"--check"}, "onq: " + msg},
		{[]string{"--from", "send", "--check"}, "onq: " + msg},
		{nil, msg},
		{[]string{"--from", "send"}, msg},
	} {
		if code, _, e := runEnv(t, nil, append([]string{"--data", data, "rerun", id}, c.args...)...); code != exit.Invalid || e != c.stderr {
			t.Errorf("rerun %v: %d %q", c.args, code, e)
		}
	}
	if n := storetest.Count(t, db); n != "1 runs" {
		t.Errorf("%s after the refusals", n)
	}
	if code, o, e := runEnv(t, nil, "--data", data, "rerun", id, "--all"); code != exit.OK {
		t.Errorf("rerun --all: %d %s%s", code, o, e)
	}
}
