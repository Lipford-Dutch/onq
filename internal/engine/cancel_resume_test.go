package engine_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func parse(t *testing.T, src string, sec secrets.Store) *workflow.Workflow {
	t.Helper()
	wf, errs := workflow.Parse("w.yaml", []byte(src), sec)
	if len(errs) != 0 {
		t.Fatalf("parse errs: %v", errs)
	}
	return wf
}

// A run a person cancels ends cancelled, names who, and runs no on_failure.
func TestCancelByPersonIsCancelled(t *testing.T) {
	dir := t.TempDir()
	wf := parse(t, `
name: Cancel me
on: {webhook: {path: /hooks/c}}
steps:
  - name: first
    command: {argv: [echo, hi]}
  - name: slow
    command: {argv: [sh, -c, 'touch "$0"; sleep 5', `+filepath.Join(dir, "started")+`]}
  - name: later
    command: {argv: [echo, later]}
on_failure:
  - name: page
    command: {argv: [touch, `+filepath.Join(dir, "paged")+`]}
`, nil)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() {
		waitFor(filepath.Join(dir, "started"))
		cancel(engine.Cancelled{By: "keith"})
	}()
	rec := db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{Trigger: "manual"})
	res := engine.Run(ctx, wf, nil, engine.Options{Recorder: rec})
	if res.Status != out.Cancelled || res.CancelledBy != "keith" || res.Error != "cancelled by keith" {
		t.Fatalf("status %q by %q error %q", res.Status, res.CancelledBy, res.Error)
	}
	if len(res.Steps) != 2 || res.Steps[1].Status != out.Cancelled || res.Steps[1].Error != "cancelled by keith" {
		t.Fatalf("steps %+v", res.Steps)
	}
	if _, err := os.Stat(filepath.Join(dir, "paged")); err == nil {
		t.Fatal("on_failure ran for a cancel")
	}
	got, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != out.Cancelled || got.CancelledBy != "keith" || got.Steps[1].Status != out.Cancelled {
		t.Fatalf("stored %+v", got)
	}
	// It resumes from the step that was cancelled.
	m := got.Rerun("", false)
	if m.FromStep != "slow" {
		t.Fatalf("resume from %q", m.FromStep)
	}
}

// A step timeout is not a cancel: it stays failed and runs on_failure.
func TestTimeoutStaysFailed(t *testing.T) {
	wf := parse(t, `
name: Slow
on: {webhook: {path: /hooks/s}}
steps:
  - name: slow
    timeout: 100ms
    command: {argv: [sleep, "5"]}
on_failure:
  - name: page
    command: {argv: [echo, paged]}
`, nil)
	res := engine.Run(context.Background(), wf, nil, engine.Options{})
	if res.Status != out.Failed || len(res.Steps) != 2 || !strings.Contains(res.Steps[0].Error, "timed out") {
		t.Fatalf("%+v", res)
	}
}

// D1: a resume refuses to pass on a stored output that was redacted.
func TestResumeRefusesRedactedOutput(t *testing.T) {
	dir := t.TempDir()
	flag := filepath.Join(dir, "flag")
	outFile := filepath.Join(dir, "c.out")
	sec := secrets.Map{"tok": "hunter2secret"}
	wf := parse(t, `
name: Secret
on: {webhook: {path: /hooks/s}}
steps:
  - name: login
    command: {argv: [echo, "${secrets.tok}"]}
  - name: b
    command: {argv: [test, -f, `+flag+`]}
  - name: c
    command: {argv: [sh, -c, 'printf %s "$0" > `+outFile+`', "${steps.login.stdout}"]}
`, sec)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res := engine.Run(context.Background(), wf, nil, engine.Options{Secrets: sec, Recorder: db.Recorder(secrets.NewRedactor(sec), store.Meta{})})
	if res.Status != out.Failed {
		t.Fatalf("first run %s", res.Status)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := old.Rerun("", false)
	err = engine.ValidateResume(wf, m.FromStep, m.Prior)
	if err == nil || !strings.Contains(err.Error(), `"login"`) || !strings.Contains(err.Error(), "--all") || !strings.Contains(err.Error(), "--from") {
		t.Fatalf("ValidateResume = %v", err)
	}
	again := engine.Run(context.Background(), wf, nil, engine.Options{FromStep: m.FromStep, Prior: m.Prior, Secrets: sec})
	if again.Status != out.Failed || len(again.Steps) != 0 {
		t.Fatalf("resume ran: %+v", again)
	}
	if _, err := os.Stat(outFile); err == nil {
		t.Fatal("c ran with the redacted value")
	}
	// --all is still allowed.
	if m := old.Rerun("", true); engine.ValidateResume(wf, m.FromStep, m.Prior) != nil {
		t.Fatal("--all refused")
	}
}

// D1: a resume refuses to pass on a stored output that was cut at 64 KiB.
func TestResumeRefusesCutOutput(t *testing.T) {
	dir := t.TempDir()
	flag := filepath.Join(dir, "flag")
	wf := parse(t, `
name: Big
on: {webhook: {path: /hooks/b}}
steps:
  - name: a
    command: {argv: [sh, -c, 'printf "{\"n\": 1, \"pad\": \"%070000d\"}" 0']}
  - name: b
    command: {argv: [test, -f, `+flag+`]}
  - name: c
    command: {argv: [echo, "${parse_json(steps.a.stdout).n}"]}
`, nil)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res := engine.Run(context.Background(), wf, nil, engine.Options{Recorder: db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{})})
	if res.Status != out.Failed || res.Steps[1].Name != "b" {
		t.Fatalf("first run %+v", res)
	}
	old, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := old.Rerun("", false)
	err = engine.ValidateResume(wf, m.FromStep, m.Prior)
	if err == nil || !strings.Contains(err.Error(), `"a"`) || !strings.Contains(err.Error(), "cut") {
		t.Fatalf("ValidateResume = %v", err)
	}
	if m := old.Rerun("a", false); engine.ValidateResume(wf, m.FromStep, m.Prior) != nil {
		t.Fatal("--from a refused")
	}
}

// D2: a failed for_each keeps its finished items, and a resume runs only
// the rest.
func TestForEachResumeRunsOnlyUnfinishedItems(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "fer.log")
	flag := filepath.Join(dir, "flag2")
	wf := parse(t, `
name: Charge
on: {webhook: {path: /hooks/f}}
steps:
  - name: charge
    for_each: [a, b, c]
    retry: {attempts: 2, delay: 1ms}
    command: {argv: [sh, -c, 'echo charged $0 >> `+log+`; echo $0; test $0 != c || test -f `+flag+`', "${item}"]}
`, nil)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res := engine.Run(context.Background(), wf, nil, engine.Options{Recorder: db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{})})
	if res.Status != out.Failed {
		t.Fatalf("first run %s", res.Status)
	}
	old, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	o, _ := old.Steps[0].Output.(map[string]any)
	results, _ := o["results"].([]any)
	if o == nil || o["failed_index"] != int64(2) || o["count"] != int64(3) || len(results) != 3 || results[0] == nil || results[1] == nil || results[2] != nil {
		t.Fatalf("stored output %#v", old.Steps[0].Output)
	}
	if st, _ := o["statuses"].([]any); len(st) != 3 || st[0] != "ok" || st[1] != "ok" || st[2] != "failed" {
		t.Fatalf("statuses %#v", o["statuses"])
	}
	if a, _ := o["attempts"].([]any); len(a) != 3 || a[0] != int64(1) || a[2] != int64(2) {
		t.Fatalf("attempts %#v", o["attempts"])
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m := old.Rerun("", false)
	if err := engine.ValidateResume(wf, m.FromStep, m.Prior); err != nil {
		t.Fatal(err)
	}
	again := engine.Run(context.Background(), wf, nil, engine.Options{FromStep: m.FromStep, Prior: m.Prior})
	if again.Status != out.OK {
		t.Fatalf("resume %s %s", again.Status, again.Error)
	}
	b, _ := os.ReadFile(log)
	if got := strings.Fields(strings.ReplaceAll(string(b), "charged", "")); strings.Join(got, "") != "abccc" {
		t.Fatalf("charges %q", b)
	}
	rs := again.Steps[0].Output.(map[string]any)["results"].([]any)
	for i, want := range []string{"a\n", "b\n", "c\n"} {
		r, _ := rs[i].(map[string]any)
		if r == nil || r["stdout"] != want {
			t.Fatalf("results[%d] after resume: %#v", i, rs[i])
		}
	}
}

// D2: with max_parallel, the items that finished keep their results.
func TestForEachParallelFailureKeepsResults(t *testing.T) {
	wf := parse(t, `
name: Par
on: {webhook: {path: /hooks/p}}
steps:
  - name: work
    for_each: [a, b, c, d]
    max_parallel: 2
    command: {argv: [sh, -c, 'test $0 != c || { sleep 1; exit 1; }', "${item}"]}
`, nil)
	res := engine.Run(context.Background(), wf, nil, engine.Options{})
	o, _ := res.Steps[0].Output.(map[string]any)
	if res.Status != out.Failed || o == nil || o["failed_index"] != int64(2) {
		t.Fatalf("%+v", res.Steps[0])
	}
	rs := o["results"].([]any)
	if rs[0] == nil || rs[1] == nil || rs[2] != nil {
		t.Fatalf("results %#v", rs)
	}
	if _, ok := o["attempts"]; ok {
		t.Fatal("attempts without retry")
	}
}

// A cancel sends run.cancelled, never run.failed: the default
// notification (run.failed only) stays quiet.
func TestCancelNotifies(t *testing.T) {
	const key = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	sec := secrets.Map{"key": key}
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e notify.Event
		_ = json.NewDecoder(r.Body).Decode(&e)
		mu.Lock()
		got = append(got, r.URL.Path+" "+e.Type+" "+e.Status+" "+e.Error)
		mu.Unlock()
	}))
	defer srv.Close()
	cfg := config.Config{Notifications: []config.Notification{
		{URL: srv.URL + "/default", SecretRef: "key"},
		{URL: srv.URL + "/asked", SecretRef: "key", Events: []string{"run.cancelled"}},
	}}
	base, err := notify.With(context.Background(), cfg, sec)
	if err != nil {
		t.Fatal(err)
	}
	wf := parse(t, `
name: Slow
on: {webhook: {path: /hooks/s}}
steps:
  - name: slow
    command: {argv: [sleep, "5"]}
`, nil)
	ctx, cancel := context.WithCancelCause(base)
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel(engine.Cancelled{By: "token:ci"})
	}()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res := engine.Run(ctx, wf, nil, engine.Options{Secrets: sec, Recorder: db.Recorder(secrets.NewRedactor(sec), store.Meta{})})
	notify.Wait(base)
	if res.Status != out.Cancelled {
		t.Fatal(res.Status)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != "/asked run.cancelled cancelled cancelled by token:ci" {
		t.Fatalf("deliveries %q", got)
	}
}

// waitFor returns once path exists, or after ten seconds.
func waitFor(path string) {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
}

// D1: a secret history redacted in a map key is not passed on either.
func TestResumeRefusesRedactedKey(t *testing.T) {
	dir := t.TempDir()
	flag := filepath.Join(dir, "flag")
	outFile := filepath.Join(dir, "c.out")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"hunter2secret":"ok"}`))
	}))
	defer srv.Close()
	sec := secrets.Map{"tok": "hunter2secret"}
	wf := parse(t, `
name: Key
on: {webhook: {path: /hooks/k}}
steps:
  - name: fetch
    http: {url: "`+srv.URL+`"}
  - name: b
    command: {argv: [test, -f, `+flag+`]}
  - name: c
    command: {argv: [sh, -c, 'printf %s "$0" > `+outFile+`', "${to_json(steps.fetch.body)}"]}
`, sec)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res := engine.Run(context.Background(), wf, nil, engine.Options{Secrets: sec, Recorder: db.Recorder(secrets.NewRedactor(sec), store.Meta{})})
	if res.Status != out.Failed || res.Steps[1].Name != "b" {
		t.Fatalf("first run %+v", res)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := old.Rerun("", false)
	if err := engine.ValidateResume(wf, m.FromStep, m.Prior); err == nil || !strings.Contains(err.Error(), `"fetch"`) {
		t.Fatalf("ValidateResume = %v", err)
	}
	again := engine.Run(context.Background(), wf, nil, engine.Options{FromStep: m.FromStep, Prior: m.Prior, Secrets: sec})
	if again.Status != out.Failed || len(again.Steps) != 0 {
		t.Fatalf("resume ran: %+v", again)
	}
	if _, err := os.Stat(outFile); err == nil {
		t.Fatal("c ran with the redacted key")
	}
}

// D2: with max_parallel, every item that ran and did not finish reads
// failed; only items never started read not reached.
func TestForEachTwoFailuresStatuses(t *testing.T) {
	wf := parse(t, `
name: Two
on: {webhook: {path: /hooks/t}}
steps:
  - name: work
    for_each: [a, b, c, d]
    max_parallel: 2
    retry: {attempts: 2, delay: 10ms}
    command: {argv: [sh, -c, 'case $0 in a|b) sleep 0.2; exit 1;; esac', "${item}"]}
`, nil)
	res := engine.Run(context.Background(), wf, nil, engine.Options{})
	o, _ := res.Steps[0].Output.(map[string]any)
	st, _ := o["statuses"].([]any)
	// The item reported failed; the other failed too, or was cut off by it
	// in its last try (cancelled), whichever ended first.
	fi, _ := o["failed_index"].(int64)
	other := st[1-fi]
	if res.Status != out.Failed || len(st) != 4 || st[fi] != "failed" || (other != "failed" && other != "cancelled") || st[2] != "not reached" || st[3] != "not reached" {
		t.Fatalf("output %#v", o)
	}
}

// A resume whose for_each list differs from the failed run's (same length,
// other items) runs every item: one item's result never stands for another.
func TestForEachResumeWithOtherItemsRunsAll(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "fe.log")
	wf := parse(t, `
name: Charge
on: {webhook: {path: /hooks/f}}
steps:
  - name: charge
    for_each: ${trigger.body.items}
    command: {argv: [sh, -c, 'echo $0 >> `+log+`; test $0 != c', "${item}"]}
`, nil)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first := map[string]any{"body": map[string]any{"items": []any{"a", "b", "c"}}}
	res := engine.Run(context.Background(), wf, first, engine.Options{Recorder: db.Recorder(secrets.NewRedactor(secrets.Map{}), store.Meta{})})
	if res.Status != out.Failed {
		t.Fatalf("first run %s", res.Status)
	}
	old, err := db.Get(res.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := old.Rerun("", false)
	other := map[string]any{"body": map[string]any{"items": []any{"d", "e", "f"}}}
	again := engine.Run(context.Background(), wf, other, engine.Options{FromStep: m.FromStep, Prior: m.Prior})
	if again.Status != out.OK {
		t.Fatalf("resume %s %s", again.Status, again.Error)
	}
	b, _ := os.ReadFile(log)
	if got := strings.Join(strings.Fields(string(b)), ""); got != "abcdef" {
		t.Fatalf("items run %q, want abc then def", got)
	}
}

// In a parallel for_each, an item that never started (no attempt) is
// "not reached", as in the sequential path, never "failed".
func TestForEachParallelNotReached(t *testing.T) {
	wf := parse(t, `
name: Par
on: {webhook: {path: /hooks/p}}
steps:
  - name: work
    for_each: ["0", "1", "2", "3", "4"]
    max_parallel: 2
    retry: {attempts: 2, delay: 1ms}
    command: {argv: [sh, -c, 'test $0 != 2', "${item}"]}
`, nil)
	for range 100 {
		res := engine.Run(context.Background(), wf, nil, engine.Options{})
		o, _ := res.Steps[0].Output.(map[string]any)
		if res.Status != out.Failed || o == nil || o["failed_index"] != int64(2) {
			t.Fatalf("%+v", res.Steps[0])
		}
		st, _ := o["statuses"].([]any)
		tries, _ := o["attempts"].([]any)
		for i, s := range st {
			if tries[i] == int64(0) && s != "not reached" {
				t.Fatalf("item %d never started but is %q: statuses %v, attempts %v", i, s, st, tries)
			}
		}
	}
}

// In a parallel for_each, an item cut off when another item fails is
// cancelled; only the item that failed is failed.
func TestForEachParallelCutOffIsCancelled(t *testing.T) {
	wf := parse(t, `
name: Par
on: {webhook: {path: /hooks/p}}
steps:
  - name: work
    for_each: ["0", "1", "2", "3", "4"]
    max_parallel: 2
    command: {argv: [sh, -c, 'if [ $0 = 2 ]; then sleep 0.2; exit 1; fi; if [ $0 = 3 ]; then sleep 5; fi', "${item}"]}
`, nil)
	res := engine.Run(context.Background(), wf, nil, engine.Options{})
	o, _ := res.Steps[0].Output.(map[string]any)
	st, _ := o["statuses"].([]any)
	if res.Status != out.Failed || o["failed_index"] != int64(2) || len(st) != 5 {
		t.Fatalf("%+v", res.Steps[0])
	}
	want := []any{"ok", "ok", "failed", "cancelled", "not reached"}
	for i := range want {
		if st[i] != want[i] {
			t.Fatalf("statuses %v, want %v", st, want)
		}
	}
}
