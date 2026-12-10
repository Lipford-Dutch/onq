package triggers_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	_ "github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

func TestPausedWebhookReturns503(t *testing.T) {
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	os.MkdirAll(wfDir, 0o755)
	os.WriteFile(filepath.Join(wfDir, "paused.yaml"), []byte(`
name: Paused hook
enabled: false
on:
  webhook: {path: /hooks/paused}
steps:
  - name: s
    stop: ok
`), 0o644)

	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db})
	svc.Start()
	defer svc.Stop(time.Second)

	req := httptest.NewRequest(http.MethodPost, "/hooks/paused", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	svc.Hooks().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if h := svc.Health(); h.Paused != 1 {
		t.Fatalf("Health().Paused = %d, want 1", h.Paused)
	}
}

func TestSignedWebhooksAndFormBody(t *testing.T) {
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	os.MkdirAll(wfDir, 0o755)

	rawKey := []byte("super-secret-signing-key-32bytes")
	stdSecret := "whsec_" + base64.StdEncoding.EncodeToString(rawKey)
	ghSecret := "github-webhook-secret-value"
	sec := secrets.Map{"gh_sec": ghSecret, "std_sec": stdSecret}

	os.WriteFile(filepath.Join(wfDir, "gh.yaml"), []byte(`
name: GitHub signed
on:
  webhook:
    path: /hooks/gh
    secret: gh_sec
    signature:
      scheme: hmac-sha256
      header: X-Hub-Signature-256
      prefix: "sha256="
      encoding: hex
steps:
  - name: s
    command: {argv: [echo, "${trigger.body.a}"]}
`), 0o644)

	os.WriteFile(filepath.Join(wfDir, "std.yaml"), []byte(`
name: Standard signed
on:
  webhook:
    path: /hooks/std
    secret: std_sec
    signature:
      scheme: standard-webhooks
      tolerance: 5m
steps:
  - name: s
    command: {argv: [echo, "${trigger.raw_body}"]}
`), 0o644)

	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db, Secrets: sec})
	svc.Start()
	defer svc.Stop(time.Second)

	// 1. HMAC-SHA256 + form-encoded body
	formBody := []byte("a=hello&tag=one&tag=two")
	mac := hmac.New(sha256.New, []byte(ghSecret))
	mac.Write(formBody)
	goodSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	// Bad signature fails closed with 401
	reqBad := httptest.NewRequest(http.MethodPost, "/hooks/gh", bytes.NewReader(formBody))
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBad.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
	wBad := httptest.NewRecorder()
	svc.Hooks().ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusUnauthorized {
		t.Fatalf("bad hmac status = %d, want 401", wBad.Code)
	}

	// Good signature succeeds
	reqGood := httptest.NewRequest(http.MethodPost, "/hooks/gh", bytes.NewReader(formBody))
	reqGood.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqGood.Header.Set("X-Hub-Signature-256", goodSig)
	wGood := httptest.NewRecorder()
	svc.Hooks().ServeHTTP(wGood, reqGood)
	if wGood.Code != http.StatusAccepted {
		t.Fatalf("good hmac status = %d, want 202; body=%s", wGood.Code, wGood.Body.String())
	}
	svc.Runner().Wait()

	runs, _ := db.Runs("gh", 5)
	if len(runs) != 1 || runs[0].Status != out.OK {
		t.Fatalf("gh runs = %+v", runs)
	}
	payload := runs[0].Payload.(map[string]any)
	if payload["raw_body"] != string(formBody) {
		t.Fatalf("raw_body = %v", payload["raw_body"])
	}
	bodyMap := payload["body"].(map[string]any)
	if bodyMap["a"] != "hello" {
		t.Fatalf("form body.a = %v", bodyMap["a"])
	}
	if tags, ok := bodyMap["tag"].([]any); !ok || len(tags) != 2 {
		t.Fatalf("form body.tag = %v", bodyMap["tag"])
	}
	hdrs := payload["headers"].(map[string]any)
	if _, leaked := hdrs["x-hub-signature-256"]; leaked {
		t.Fatalf("signature header was not dropped: %v", hdrs)
	}

	// 2. Standard Webhooks
	stdBody := []byte(`{"event":"paid"}`)
	msgID := "msg_123"
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	smac := hmac.New(sha256.New, rawKey)
	smac.Write([]byte(msgID + "." + ts + "." + string(stdBody)))
	stdSig := "v1," + base64.StdEncoding.EncodeToString(smac.Sum(nil))

	reqStd := httptest.NewRequest(http.MethodPost, "/hooks/std", bytes.NewReader(stdBody))
	reqStd.Header.Set("Content-Type", "application/json")
	reqStd.Header.Set("webhook-id", msgID)
	reqStd.Header.Set("webhook-timestamp", ts)
	reqStd.Header.Set("webhook-signature", "v1,bad "+stdSig)
	wStd := httptest.NewRecorder()
	svc.Hooks().ServeHTTP(wStd, reqStd)
	if wStd.Code != http.StatusAccepted {
		t.Fatalf("good std webhook status = %d, want 202; body=%s", wStd.Code, wStd.Body.String())
	}
	svc.Runner().Wait()

	// Expired timestamp fails closed with 401
	oldTS := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)
	reqExp := httptest.NewRequest(http.MethodPost, "/hooks/std", bytes.NewReader(stdBody))
	reqExp.Header.Set("webhook-id", msgID)
	reqExp.Header.Set("webhook-timestamp", oldTS)
	reqExp.Header.Set("webhook-signature", stdSig)
	wExp := httptest.NewRecorder()
	svc.Hooks().ServeHTTP(wExp, reqExp)
	if wExp.Code != http.StatusUnauthorized {
		t.Fatalf("expired std webhook status = %d, want 401", wExp.Code)
	}
}

func TestCancelRunningAndQueuedRuns(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	wf, errs := workflow.Parse("slow.yaml", []byte(`
name: Slow job
overlap: queue
on:
  webhook: {path: /hooks/slow}
steps:
  - name: wait
    command: {argv: [sleep, "30"]}
on_failure:
  - name: cleanup
    command: {argv: [echo, cleaned]}
`), secrets.Map{})
	if len(errs) != 0 {
		t.Fatalf("parse errs: %v", errs)
	}

	r := triggers.NewRunner(context.Background(), db, nil, secrets.Map{}, triggers.NewLogger(os.Stderr, nil), nil, 2, 10)
	defer r.Stop(time.Second)

	f1, err := r.Fire(wf, workflow.Webhook, map[string]any{"n": 1})
	if err != nil || f1.Status != out.Running {
		t.Fatalf("f1 = %+v, err=%v", f1, err)
	}
	f2, err := r.Fire(wf, workflow.Webhook, map[string]any{"n": 2})
	if err != nil || f2.Status != triggers.Queued {
		t.Fatalf("f2 = %+v, err=%v", f2, err)
	}

	// Verify f2 is stored as queued
	got2, _ := db.Get(f2.ID)
	if got2.Status != out.Queued {
		t.Fatalf("queued run status in DB = %s, want queued", got2.Status)
	}

	// Cancel queued run f2
	if !r.Cancel(f2.ID) {
		t.Fatalf("Cancel(f2) returned false")
	}
	got2, _ = db.Get(f2.ID)
	if got2.Status != out.Failed || !strings.Contains(got2.Error, "cancelled") {
		t.Fatalf("cancelled queued run = %+v", got2)
	}

	// Cancel running run f1
	if !r.Cancel(f1.ID) {
		t.Fatalf("Cancel(f1) returned false")
	}
	r.Wait()
	got1, _ := db.Get(f1.ID)
	if got1.Status != out.Failed {
		t.Fatalf("cancelled running run status = %s, want failed", got1.Status)
	}
	// Verify on_failure ran for f1
	foundCleanup := false
	for _, st := range got1.Steps {
		if st.Name == "cleanup" && st.Status == out.OK {
			foundCleanup = true
		}
	}
	if !foundCleanup {
		t.Fatalf("expected on_failure cleanup step on cancelled run, got %+v", got1.Steps)
	}
}

func TestOnRunTriggerAndNonRecursion(t *testing.T) {
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	os.MkdirAll(wfDir, 0o755)

	os.WriteFile(filepath.Join(wfDir, "boom.yaml"), []byte(`
name: Failing job
on:
  webhook: {path: /hooks/boom}
steps:
  - name: fail
    command: {argv: [/bin/sh, -c, "exit 1"]}
`), 0o644)

	// Watcher that itself fails — must NOT recursively trigger itself!
	os.WriteFile(filepath.Join(wfDir, "watch.yaml"), []byte(`
name: Failure watcher
on:
  run:
    status: failed
steps:
  - name: also_fail
    command: {argv: [/bin/sh, -c, "echo ${trigger.workflow}; exit 1"]}
`), 0o644)

	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db})
	svc.Start()
	defer svc.Stop(2 * time.Second)

	req := httptest.NewRequest(http.MethodPost, "/hooks/boom", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	svc.Hooks().ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("boom hook status = %d", w.Code)
	}

	// Wait for boom and watch to finish
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		runs, _ := db.Runs("watch", 10)
		if len(runs) >= 1 && runs[0].Status == out.Failed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	svc.Runner().Wait()
	// Give a brief moment to be sure no second watch run fires
	time.Sleep(50 * time.Millisecond)
	svc.Runner().Wait()

	watchRuns, _ := db.Runs("watch", 10)
	if len(watchRuns) != 1 {
		t.Fatalf("expected exactly 1 watch run (non-recursive), got %d", len(watchRuns))
	}
	if watchRuns[0].Trigger != workflow.Run {
		t.Fatalf("watch trigger = %s, want run", watchRuns[0].Trigger)
	}
}

func TestPollHealthTracksErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	}))
	defer ts.Close()

	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	os.MkdirAll(wfDir, 0o755)
	os.WriteFile(filepath.Join(wfDir, "badpoll.yaml"), []byte(fmt.Sprintf(`
name: Bad poll
on:
  poll:
    url: %s
    every: 10s
    items: ${response.body.items}
steps:
  - name: s
    stop: ok
`, ts.URL)), 0o644)

	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db})
	svc.Start()
	defer svc.Stop(time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if svc.Health().PollErrors > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if h := svc.Health(); h.PollErrors != 1 {
		t.Fatalf("Health().PollErrors = %d, want 1", h.PollErrors)
	}
	loaded := svc.Loaded()
	if len(loaded) != 1 || loaded[0].Health.LastPollErr == "" || loaded[0].Health.LastPoll.IsZero() {
		t.Fatalf("expected poll error in Loaded().Health, got %+v", loaded)
	}
}
