package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// seedRuns stores n runs of hi, a day apart, the newest an hour old.
func seedRuns(t *testing.T, data string, n int) {
	t.Helper()
	db, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := n - 1; i >= 0; i-- {
		at := time.Now().Add(-time.Hour - time.Duration(i)*24*time.Hour)
		if _, err := db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{Trigger: "webhook"}).Skipped("hi", nil, at, "test"); err != nil {
			t.Fatal(err)
		}
	}
}

func countRuns(t *testing.T, data string) int {
	t.Helper()
	_, o, _ := runEnv(t, nil, "--data", data, "runs", "--limit", "1000", "--json")
	return strings.Count(o, `"workflow":"hi"`)
}

func TestRunsPrune(t *testing.T) {
	data := webData(t)
	seedRuns(t, data, 10)
	prune := func(args ...string) (int, string, string) {
		return runEnv(t, nil, append([]string{"--data", data, "runs", "prune"}, args...)...)
	}
	// Nothing to go by: usage, and nothing is deleted.
	for _, args := range [][]string{{}, {"--keep", "0"}, {"--keep", "-3"}, {"--older-than", "soon"}, {"--older-than", "-1h"}, {"--older-than", "0d"}, {"hi", "--keep", "1"}} {
		if code, o, e := prune(args...); code != exit.Usage || e == "" {
			t.Errorf("prune %v: exit %d %q %q", args, code, o, e)
		}
	}
	if n := countRuns(t, data); n != 10 {
		t.Fatalf("%d runs left by refused prunes", n)
	}
	if code, o, e := prune("--older-than", "7d"); code != exit.OK || o != "Deleted 3 runs.\n" {
		t.Errorf("older-than 7d: exit %d %q %q", code, o, e)
	}
	if code, o, _ := prune("--keep", "6"); code != exit.OK || o != "Deleted 1 run.\n" {
		t.Errorf("keep 6: exit %d %q", code, o)
	}
	if code, o, _ := prune("--older-than", "100h", "--keep", "2", "--json"); code != exit.OK || strings.TrimSpace(o) != `{"deleted":4}` {
		t.Errorf("both: exit %d %q", code, o)
	}
	// With no flags, config.yaml says.
	os.WriteFile(filepath.Join(data, "config.yaml"), []byte("retention:\n  max_runs_per_workflow: 1\n"), 0o644)
	if code, o, _ := prune(); code != exit.OK || o != "Deleted 1 run.\n" {
		t.Errorf("from config.yaml: exit %d %q", code, o)
	}
	if n := countRuns(t, data); n != 1 {
		t.Errorf("%d runs left, want 1", n)
	}
	// A workflow that is named prune can still be listed.
	if code, o, _ := runEnv(t, nil, "--data", data, "runs", "--limit", "5", "prune"); code != exit.OK || !strings.Contains(o, "No runs of prune") {
		t.Errorf("runs --limit 5 prune: exit %d %q", code, o)
	}
}

// serve prunes when retention is set, and never otherwise.
func TestServeRetention(t *testing.T) {
	data := webData(t)
	seedRuns(t, data, 5)
	_, logs, stop := startServe(t, data, fixtureSecrets)
	time.Sleep(100 * time.Millisecond)
	stop()
	if n := countRuns(t, data); n != 5 || strings.Contains(logs.String(), "event=pruned") {
		t.Fatalf("serve without retention left %d of 5 runs\n%s", n, logs)
	}
	os.WriteFile(filepath.Join(data, "config.yaml"), []byte("retention:\n  max_age: 2d\n"), 0o644)
	_, logs, stop = startServe(t, data, fixtureSecrets)
	waitFor(t, "serve to prune", func() bool { return strings.Contains(logs.String(), "event=pruned runs=3") })
	stop()
	if n := countRuns(t, data); n != 2 {
		t.Errorf("%d runs left, want 2", n)
	}
}
