package store

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

const token = "planted-Secret/value+42"

func open(t *testing.T, dir string) *DB {
	t.Helper()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestMigrations(t *testing.T) {
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db := open(t, dir)
	var n int
	db.db.QueryRow(`SELECT count(*) FROM migrations`).Scan(&n)
	if n != len(ms) || n < 1 {
		t.Fatalf("%d migrations recorded, want %d", n, len(ms))
	}
	var mode string
	db.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode)
	var fk int
	db.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk)
	if mode != "wal" || fk != 1 {
		t.Errorf("journal_mode %s, foreign_keys %d", mode, fk)
	}
	db.Close()

	// Reopening is a no-op.
	db = open(t, dir)
	db.db.QueryRow(`SELECT count(*) FROM migrations`).Scan(&n)
	if n != len(ms) {
		t.Errorf("reopen left %d migrations", n)
	}
	// A database from a newer onq is refused.
	if _, err := db.db.Exec(`INSERT INTO migrations VALUES (99, '0099_future.sql', 'x')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	_, err = Open(dir)
	if err == nil || !strings.Contains(err.Error(), "schema version 99") || !strings.Contains(err.Error(), filepath.Join(dir, FileName)) {
		t.Errorf("newer schema: err = %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(filepath.Join(dir, FileName))
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("onq.db mode %v, want 0600", fi.Mode().Perm())
		}
	}
}

func load(t *testing.T, src string, s secrets.Store) *workflow.Workflow {
	t.Helper()
	wf, errs := workflow.Parse("t.yaml", []byte(src), s)
	if len(errs) > 0 {
		t.Fatalf("%v", errs)
	}
	return wf
}

// record runs wf and stores it.
func record(t *testing.T, db *DB, wf *workflow.Workflow, payload any, s secrets.Store) *engine.Result {
	t.Helper()
	rec := db.Recorder(secrets.NewRedactor(s), Meta{Trigger: "manual"})
	res := engine.Run(context.Background(), wf, payload, engine.Options{Secrets: s, Recorder: rec})
	if err := rec.Err(); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSecretNeverStored(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	var seen []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"echo":%q,"auth":%q}`, r.URL.RawQuery, r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	s := secrets.Map{"tok": token}
	src := `name: t
on: {webhook: {path: /hooks/t}}
steps:
  - name: out
    command:
      shell: echo "the token is $T"; echo "$T" | base64
      env: {T: "${secrets.tok}"}
  - name: call
    http:
      method: POST
      url: ` + srv.URL + `/x?key=${secrets.tok}
      headers:
        Authorization: ${trigger.auth}
        X-Token: ${secrets.tok}
      json: {token: "${secrets.tok}", nested: ["${secrets.tok}"]}
  - name: fail
    command:
      argv: [sh, -c, 'echo "bad ${secrets.tok}" >&2; exit 1']
`
	dir := t.TempDir()
	db := open(t, dir)
	res := record(t, db, load(t, src, s), map[string]any{"body": "payload " + token, "auth": "Basic " + base64.StdEncoding.EncodeToString([]byte("user:"+token))}, s)
	if res.Status != out.Failed || res.ID == 0 {
		t.Fatalf("status %s id %d: %s", res.Status, res.ID, res.Error)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], token) {
		t.Fatalf("the server did not get the real secret: %v", seen)
	}
	run, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	dump := fmt.Sprintf("%#v", run)
	if !strings.Contains(dump, "•••• ${secrets.tok}") {
		t.Errorf("no redaction mark in the stored run: %s", dump)
	}
	leaks := []string{token, url.QueryEscape(token), base64.StdEncoding.EncodeToString([]byte(token))[:16], "Secret/value"}
	for _, l := range leaks {
		if strings.Contains(dump, l) {
			t.Errorf("stored run holds %q:\n%s", l, dump)
		}
	}
	rawCheck := func(when string) {
		files, _ := filepath.Glob(filepath.Join(dir, FileName+"*"))
		for _, f := range files {
			b, _ := os.ReadFile(f)
			for _, l := range leaks {
				if strings.Contains(string(b), l) {
					t.Errorf("%s: %s holds %q", when, filepath.Base(f), l)
				}
			}
		}
	}
	rawCheck("open")
	db.Close()
	rawCheck("closed")
}

func TestAttemptsStored(t *testing.T) {
	db := open(t, t.TempDir())
	src := "name: t\non: {webhook: {path: /hooks/t}}\nsteps:\n  - name: a\n    retry: {attempts: 3, delay: 1ms}\n    command:\n      shell: exit 2\n"
	res := record(t, db, load(t, src, nil), nil, secrets.Map{})
	run, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range run.Steps {
		got = append(got, fmt.Sprintf("%s %d/%d", a.Status, a.Attempt, a.Attempts))
	}
	if run.Status != out.Failed || strings.Join(got, ",") != "failed 1/3,failed 2/3,failed 3/3" {
		t.Errorf("run %s attempts %v", run.Status, got)
	}
	if run.Started.Location() != time.UTC || run.Finished.IsZero() {
		t.Errorf("started %v finished %v", run.Started, run.Finished)
	}
	// The chain of a run list is one entry per step: its last attempt.
	chain, err := db.Chain(res.ID)
	if err != nil || len(chain) != 1 || chain[0] != (StepStatus{Name: "a", Kind: "command", Status: out.Failed}) {
		t.Errorf("chain %+v, %v", chain, err)
	}
}

func TestTruncated(t *testing.T) {
	db := open(t, t.TempDir())
	src := "name: t\non: {webhook: {path: /hooks/t}}\nsteps:\n  - name: a\n    command:\n      argv: [sh, -c, 'yes x | head -c 200000']\n"
	if runtime.GOOS == "windows" {
		path := filepath.Join(t.TempDir(), "large.txt")
		if err := os.WriteFile(path, []byte(strings.Repeat("x", 200000)), 0o600); err != nil {
			t.Fatal(err)
		}
		src = strings.Replace(src, "argv: [sh, -c, 'yes x | head -c 200000']", "shell: type large.txt\n      dir: '"+strings.ReplaceAll(filepath.Dir(path), "'", "''")+"'", 1)
	}
	big := strings.Repeat("é", 2*MaxValue) // also over the whole-value limit
	res := record(t, db, load(t, src, nil), map[string]any{"list": []any{big}}, secrets.Map{})
	run, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	stdout := run.Steps[0].Output.(map[string]any)["stdout"].(string)
	if len(stdout) > MaxText+100 || !strings.HasSuffix(stdout, "[cut at 64 KiB of 195.3 KiB]") {
		t.Errorf("stdout is %d bytes, ends %q", len(stdout), stdout[len(stdout)-40:])
	}
	p := fmt.Sprint(run.Payload)
	if len(p) > MaxText+200 || !strings.Contains(p, "[cut at 64 KiB of 4 MiB]") {
		t.Errorf("payload is %d bytes, ends %q", len(p), p[len(p)-40:])
	}
}

func TestCut(t *testing.T) {
	if got := cut("aé", 2); got != "a\n[cut at 2 B of 3 B]" {
		t.Errorf("cut split a character: %q", got)
	}
	if got := cut("short", 10); got != "short" {
		t.Error(got)
	}
}

func TestRunsList(t *testing.T) {
	db := open(t, t.TempDir())
	for _, name := range []string{"a", "b", "a"} {
		src := "name: t\non: {webhook: {path: /hooks/t}}\nsteps:\n  - name: s\n    stop: done\n"
		wf := load(t, src, nil)
		wf.Slug = name
		record(t, db, wf, nil, secrets.Map{})
	}
	runs, _ := db.Runs("", 10)
	if len(runs) != 3 || runs[0].ID != 3 || runs[2].ID != 1 {
		t.Errorf("runs %+v", runs)
	}
	runs, _ = db.Runs("a", 1)
	if len(runs) != 1 || runs[0].ID != 3 || runs[0].Status != out.Skipped {
		t.Errorf("runs of a, limit 1: %+v", runs)
	}
	if _, err := db.Get(42); err != ErrNotFound {
		t.Errorf("Get(42) = %v", err)
	}
}

// TestReserveKeepsRerunOf checks a reserved or skipped run records the run
// it re-runs, as one stored at start does.
func TestReserveKeepsRerunOf(t *testing.T) {
	db := open(t, t.TempDir())
	first, err := db.Recorder(secrets.NewRedactor(secrets.Map{}), Meta{Trigger: "webhook"}).Reserve("w", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec := db.Recorder(secrets.NewRedactor(secrets.Map{}), Meta{Trigger: "manual", RerunOf: first})
	id, err := rec.Reserve("w", map[string]any{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	skipped, err := db.Recorder(secrets.NewRedactor(secrets.Map{}), Meta{Trigger: "manual", RerunOf: first}).Skipped("w", nil, time.Now(), "busy")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{id, skipped} {
		run, err := db.Get(n)
		if err != nil || run.RerunOf != first {
			t.Errorf("run %d: rerun_of %d, %v", n, run.RerunOf, err)
		}
	}
}

func TestListFilters(t *testing.T) {
	db := open(t, t.TempDir())
	ok := "name: t\non: {webhook: {path: /hooks/t}}\nsteps:\n  - name: s\n    command: {shell: exit 0}\n"
	bad := "name: t\non: {webhook: {path: /hooks/t}}\nsteps:\n  - name: s\n    command: {shell: exit 1}\n"
	for _, c := range []struct{ slug, src string }{{"a", ok}, {"a", bad}, {"b", bad}, {"a", ok}, {"b", ok}} {
		wf := load(t, c.src, nil)
		wf.Slug = c.slug
		record(t, db, wf, nil, secrets.Map{})
	}
	cases := []struct {
		f    Filter
		want string
	}{
		{Filter{}, "5,4,3,2,1"},
		{Filter{Status: out.Failed}, "3,2"},
		{Filter{Workflow: "a", Status: out.OK}, "4,1"},
		{Filter{Before: 4, Limit: 2}, "3,2"},
		{Filter{Workflow: "b", Before: 5}, "3"},
	}
	for _, c := range cases {
		runs, err := db.List(c.f)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range runs {
			ids = append(ids, strconv.FormatInt(r.ID, 10))
		}
		if got := strings.Join(ids, ","); got != c.want {
			t.Errorf("%+v: %s, want %s", c.f, got, c.want)
		}
	}
}

func TestDeadRunIsFailed(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir)
	// A process that has exited gives a pid that is gone.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	dead := cmd.Process.Pid
	for _, pid := range []int{dead, os.Getpid()} {
		if _, err := db.db.Exec(`INSERT INTO runs (workflow, trigger, status, started, payload, pid) VALUES ('w', 'manual', 'running', ?, '{}', ?)`,
			formatTime(time.Now()), pid); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	db = open(t, dir)
	runs, _ := db.Runs("w", 10)
	if runs[1].Status != out.Failed || !strings.Contains(runs[1].Error, fmt.Sprintf("process %d is gone", dead)) || runs[1].Finished.IsZero() {
		t.Errorf("dead run: %+v", runs[1])
	}
	if runs[0].Status != out.Running {
		t.Errorf("a run of a live process was reaped: %+v", runs[0])
	}
	// A serve that starts with this process id (always 1 in a container)
	// cannot have a run yet, so one recorded under it is left over.
	if err := db.ReapOwn(); err != nil {
		t.Fatal(err)
	}
	if runs, _ = db.Runs("w", 10); runs[0].Status != out.Failed || runs[0].Finished.IsZero() {
		t.Errorf("a run left under this process id was not reaped: %+v", runs[0])
	}
	if strings.Contains(runs[0].Error, "is gone") {
		t.Errorf("ReapOwn error should not claim current pid is gone: %q", runs[0].Error)
	}
}

// TestReapWithoutReopen checks that an already-open DB (as in onq serve)
// notices a run whose process has exited without closing and reopening.
func TestReapWithoutReopen(t *testing.T) {
	dir := t.TempDir()
	db := open(t, dir)
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	dead := cmd.Process.Pid
	res1, err := db.db.Exec(`INSERT INTO runs (workflow, trigger, status, started, payload, pid) VALUES ('w', 'manual', 'running', ?, '{}', ?)`,
		formatTime(time.Now()), dead)
	if err != nil {
		t.Fatal(err)
	}
	id1, _ := res1.LastInsertId()
	// Get alone must notice the dead process without a reopen.
	got, err := db.Get(id1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != out.Failed || !strings.Contains(got.Error, fmt.Sprintf("process %d is gone", dead)) || got.Finished.IsZero() {
		t.Errorf("Get on dead run without reopen: %+v", got)
	}

	// List must also reap a dead process without a reopen.
	if _, err := db.db.Exec(`INSERT INTO runs (workflow, trigger, status, started, payload, pid) VALUES ('w', 'manual', 'running', ?, '{}', ?)`,
		formatTime(time.Now()), dead); err != nil {
		t.Fatal(err)
	}
	runs, err := db.List(Filter{Workflow: "w", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].Status != out.Failed || runs[0].Finished.IsZero() {
		t.Errorf("List on dead run without reopen: %+v", runs)
	}
}

// TestTwoProcessesWrite starts two copies of this test binary that each
// store runs into one database at the same time.
func TestTwoProcessesWrite(t *testing.T) {
	if dir := os.Getenv("ONQ_STORE_WRITER"); dir != "" {
		writeRuns(t, dir)
		return
	}
	dir := t.TempDir()
	const procs, each = 2, 40
	var cmds []*exec.Cmd
	var outs []*strings.Builder
	for i := 0; i < procs; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestTwoProcessesWrite$")
		cmd.Env = append(os.Environ(), "ONQ_STORE_WRITER="+dir, "ONQ_STORE_EACH="+strconv.Itoa(each))
		outb := &strings.Builder{}
		cmd.Stdout, cmd.Stderr = outb, outb
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds, outs = append(cmds, cmd), append(outs, outb)
	}
	for i, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Errorf("writer: %v\n%s", err, outs[i].String())
		}
	}
	db := open(t, dir)
	defer db.Close()
	var runs, results int
	db.db.QueryRow(`SELECT count(*) FROM runs WHERE status = 'ok'`).Scan(&runs)
	db.db.QueryRow(`SELECT count(*) FROM step_results`).Scan(&results)
	if runs != procs*each || results != procs*each {
		t.Errorf("%d runs and %d step results stored, want %d", runs, results, procs*each)
	}
}

func writeRuns(t *testing.T, dir string) {
	each, _ := strconv.Atoi(os.Getenv("ONQ_STORE_EACH"))
	db := open(t, dir)
	defer db.Close()
	wf := load(t, "name: t\non: {webhook: {path: /hooks/t}}\nsteps:\n  - name: s\n    command:\n      shell: exit 0\n", nil)
	for i := 0; i < each; i++ {
		if res := record(t, db, wf, nil, secrets.Map{}); res.Status != out.OK {
			t.Fatalf("run %d: %s", i, res.Error)
		}
	}
}

// TestFiredBy checks who fired a run is stored on every path a run is
// written, and is empty for a trigger.
func TestFiredBy(t *testing.T) {
	db := open(t, t.TempDir())
	red := secrets.NewRedactor(secrets.Map{})
	reserved, err := db.Recorder(red, Meta{Trigger: "manual", FiredBy: "keith"}).Reserve("w", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	skipped, err := db.Recorder(red, Meta{Trigger: "manual", FiredBy: "ann"}).Skipped("w", nil, time.Now(), "busy")
	if err != nil {
		t.Fatal(err)
	}
	wf := load(t, "name: W\non:\n  webhook:\n    path: /hooks/w\nsteps:\n  - name: s\n    stop: done\n", secrets.Map{})
	rec := db.Recorder(red, Meta{Trigger: "manual", FiredBy: "bo"})
	res := engine.Run(context.Background(), wf, nil, engine.Options{Recorder: rec})
	hook, err := db.Recorder(red, Meta{Trigger: "webhook"}).Reserve("w", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{reserved: "keith", skipped: "ann", res.ID: "bo", hook: ""} {
		run, err := db.Get(id)
		if err != nil || run.FiredBy != want {
			t.Errorf("run %d: fired_by %q, want %q (%v)", id, run.FiredBy, want, err)
		}
	}
	runs, _ := db.List(Filter{})
	for _, r := range runs {
		if r.ID == reserved && r.FiredBy != "keith" {
			t.Errorf("List: fired_by %q", r.FiredBy)
		}
	}
}

func TestDatabasePathEscaping(t *testing.T) {
	name := "data #1 %23"
	if runtime.GOOS != "windows" {
		name += "?flag"
	}
	dir := filepath.Join(t.TempDir(), name)
	db := open(t, dir)
	defer db.Close()
	fi, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil || fi.Size() == 0 {
		t.Fatalf("database missing or empty: %v", err)
	}
}
