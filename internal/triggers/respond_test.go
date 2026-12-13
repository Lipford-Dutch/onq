package triggers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
)

func postHook(h http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestWebhookSyncRespondEarlyFlush(t *testing.T) {
	resetGate()
	f := newFixture(t, map[string]string{
		"slack.yaml": `name: Slack verify and process
on:
  webhook:
    path: /hooks/slack
    respond:
      mode: sync
      timeout: 5s
steps:
  - name: ack
    respond:
      status: 200
      headers:
        X-Flow: slack
      json:
        challenge: ${trigger.body.challenge}
  - name: bg
    block:
      label: bg-work
`,
	})
	f.svc.Start()
	defer f.svc.Stop(2 * time.Second)

	rec := postHook(f.svc.Hooks(), "/hooks/slack", `{"challenge":"tok-123"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("X-Flow") != "slack" {
		t.Fatalf("X-Flow = %q", rec.Header().Get("X-Flow"))
	}
	if rec.Header().Get("X-OnQ-Run-Id") != "1" {
		t.Fatalf("X-OnQ-Run-Id = %q", rec.Header().Get("X-OnQ-Run-Id"))
	}
	if strings.TrimSpace(rec.Body.String()) != `{"challenge":"tok-123"}` {
		t.Fatalf("body = %q", rec.Body.String())
	}

	// Background step must still be running on the gate after HTTP response flushed.
	select {
	case label := <-gate.entered:
		if label != "bg-work" {
			t.Fatalf("entered = %q, want bg-work", label)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("background step did not start")
	}

	release()
	waitFor(t, "run 1 ok", func() bool {
		rs := f.runs("slack")
		return len(rs) == 1 && rs[0].Status == out.OK
	})
	detail, err := f.db.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Steps) != 2 {
		t.Fatalf("steps = %d, want 2", len(detail.Steps))
	}
	ackOut, _ := detail.Steps[0].Output.(map[string]any)
	if ackOut["sent"] != true {
		t.Fatalf("ack output = %#v, want sent=true", ackOut)
	}
}

func TestWebhookSyncConditionalRespond(t *testing.T) {
	f := newFixture(t, map[string]string{
		"branch.yaml": `name: Conditional respond
on:
  webhook:
    path: /hooks/branch
    respond:
      mode: sync
steps:
  - name: verify
    if: ${trigger.body.type == "url_verification"}
    respond:
      json:
        challenge: ${trigger.body.challenge}
  - name: stop_verify
    if: ${trigger.body.type == "url_verification"}
    stop: verified
  - name: ack_event
    respond:
      status: 202
      body: accepted
`,
	})
	f.svc.Start()
	defer f.svc.Stop(2 * time.Second)

	r1 := postHook(f.svc.Hooks(), "/hooks/branch", `{"type":"url_verification","challenge":"xyz"}`)
	if r1.Code != http.StatusOK || strings.TrimSpace(r1.Body.String()) != `{"challenge":"xyz"}` {
		t.Fatalf("r1 = %d %q", r1.Code, r1.Body.String())
	}

	r2 := postHook(f.svc.Hooks(), "/hooks/branch", `{"type":"event_callback"}`)
	if r2.Code != http.StatusAccepted || r2.Body.String() != "accepted" {
		t.Fatalf("r2 = %d %q", r2.Code, r2.Body.String())
	}
	if !strings.HasPrefix(r2.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("r2 Content-Type = %q", r2.Header().Get("Content-Type"))
	}
}

func TestWebhookSyncNoRespondStep(t *testing.T) {
	f := newFixture(t, map[string]string{
		"ok.yaml": `name: Sync OK without respond
on:
  webhook:
    path: /hooks/ok
    respond:
      mode: sync
steps:
  - name: say
    command:
      argv: [echo, hi]
`,
		"fail.yaml": `name: Sync fail redacts secret
on:
  webhook:
    path: /hooks/fail
    respond:
      mode: sync
steps:
  - name: boom
    command:
      shell: echo "leaked $S" >&2; exit 2
      env:
        S: ${secrets.hook_token}
`,
	})
	f.svc.Start()
	defer f.svc.Stop(2 * time.Second)

	rOK := postHook(f.svc.Hooks(), "/hooks/ok", `{}`)
	if rOK.Code != http.StatusOK {
		t.Fatalf("rOK status = %d, body=%s", rOK.Code, rOK.Body.String())
	}
	var bodyOK map[string]any
	if err := json.Unmarshal(rOK.Body.Bytes(), &bodyOK); err != nil {
		t.Fatal(err)
	}
	if bodyOK["status"] != out.OK {
		t.Fatalf("bodyOK = %#v", bodyOK)
	}

	rFail := postHook(f.svc.Hooks(), "/hooks/fail", `{}`)
	if rFail.Code != http.StatusInternalServerError {
		t.Fatalf("rFail status = %d, body=%s", rFail.Code, rFail.Body.String())
	}
	if strings.Contains(rFail.Body.String(), "hook-token-for-tests") || strings.Contains(rFail.Body.String(), "leaked") {
		t.Fatalf("internal error or secret leaked in sync failure response: %s", rFail.Body.String())
	}
	var bodyFail map[string]any
	if err := json.Unmarshal(rFail.Body.Bytes(), &bodyFail); err != nil {
		t.Fatal(err)
	}
	if bodyFail["status"] != out.Failed {
		t.Fatalf("bodyFail = %#v", bodyFail)
	}
	if bodyFail["failed_step"] != "boom" {
		t.Fatalf("failed_step = %v, want boom", bodyFail["failed_step"])
	}
	if _, hasErr := bodyFail["error"]; hasErr {
		t.Fatalf("fallback 500 must not expose internal error field: %#v", bodyFail)
	}
}

func TestWebhookSyncOnFailureRespond(t *testing.T) {
	f := newFixture(t, map[string]string{
		"onfail.yaml": `name: Sync on_failure respond
on:
  webhook:
    path: /hooks/onfail
    respond:
      mode: sync
steps:
  - name: boom
    command:
      shell: exit 1
on_failure:
  - name: custom_err
    respond:
      status: 422
      json:
        ok: false
        failed_step: ${run.failed_step}
`,
	})
	f.svc.Start()
	defer f.svc.Stop(2 * time.Second)

	rec := postHook(f.svc.Hooks(), "/hooks/onfail", `{}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	if strings.TrimSpace(rec.Body.String()) != `{"failed_step":"boom","ok":false}` {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestWebhookSyncTimeoutContinuesBackground(t *testing.T) {
	resetGate()
	f := newFixture(t, map[string]string{
		"slow.yaml": `name: Slow sync
on:
  webhook:
    path: /hooks/slow
    respond:
      mode: sync
      timeout: 50ms
steps:
  - name: wait
    block:
      label: slow-step
  - name: late
    respond:
      body: too late
`,
	})
	f.svc.Start()
	defer f.svc.Stop(2 * time.Second)

	rec := postHook(f.svc.Hooks(), "/hooks/slow", `{}`)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504; body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-OnQ-Run-Id") != "1" {
		t.Fatalf("X-OnQ-Run-Id = %q", rec.Header().Get("X-OnQ-Run-Id"))
	}

	release()
	waitFor(t, "slow run finishes ok", func() bool {
		rs := f.runs("slow")
		return len(rs) == 1 && rs[0].Status == out.OK
	})
	detail, err := f.db.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	var lateStep *store.Attempt
	for i := range detail.Steps {
		if detail.Steps[i].Name == "late" {
			lateStep = &detail.Steps[i]
		}
	}
	if lateStep == nil {
		t.Fatal("late step did not run")
	}
	outMap, _ := lateStep.Output.(map[string]any)
	if outMap["sent"] != false {
		t.Fatalf("late respond output = %#v, want sent=false", outMap)
	}
}

func TestWebhookSyncNoContent(t *testing.T) {
	f := newFixture(t, map[string]string{
		"empty.yaml": `name: No content
on:
  webhook:
    path: /hooks/empty
    respond:
      mode: sync
steps:
  - name: ack
    respond:
      status: 204
`,
	})
	f.svc.Start()
	defer f.svc.Stop(2 * time.Second)

	rec := postHook(f.svc.Hooks(), "/hooks/empty", `{}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("expected empty body, got %q", rec.Body.String())
	}
}

func TestWebhookAsyncWithRespondStep(t *testing.T) {
	f := newFixture(t, map[string]string{
		"async.yaml": `name: Async with respond
on:
  webhook:
    path: /hooks/async
steps:
  - name: reply
    respond:
      json:
        ok: true
`,
	})
	f.svc.Start()
	defer f.svc.Stop(2 * time.Second)

	rec := postHook(f.svc.Hooks(), "/hooks/async", `{}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}
	waitFor(t, "async run ok", func() bool {
		rs := f.runs("async")
		return len(rs) == 1 && rs[0].Status == out.OK
	})
	detail, err := f.db.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	outMap, _ := detail.Steps[0].Output.(map[string]any)
	if outMap["sent"] != false {
		t.Fatalf("async respond output = %#v, want sent=false", outMap)
	}
}

func TestSyncResponderCloseRace(t *testing.T) {
	sr := newSyncResponder()
	if !sr.Send(steps.WebhookResponse{Status: 200, Body: []byte("ok")}) {
		t.Fatal("first Send should succeed")
	}
	if !sr.Close() {
		t.Fatal("Close after Send must report sent=true")
	}
	got := <-sr.ch
	if got.Status != 200 || string(got.Body) != "ok" {
		t.Fatalf("drained response = %#v", got)
	}

	sr2 := newSyncResponder()
	if sr2.Close() {
		t.Fatal("Close before Send must report sent=false")
	}
	if sr2.Send(steps.WebhookResponse{Status: 200}) {
		t.Fatal("Send after Close must return false")
	}
}

func TestWriteWebhookResponseProtectsRunIDHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	writeWebhookResponse(rec, 42, steps.WebhookResponse{
		Status:  http.StatusOK,
		Headers: map[string]string{"X-OnQ-Run-Id": "spoofed", "X-Custom": "ok"},
		Body:    []byte("hi"),
	})
	if rec.Header().Get("X-OnQ-Run-Id") != "42" {
		t.Fatalf("X-OnQ-Run-Id = %q, want 42", rec.Header().Get("X-OnQ-Run-Id"))
	}
	if rec.Header().Get("X-Custom") != "ok" {
		t.Fatalf("X-Custom = %q, want ok", rec.Header().Get("X-Custom"))
	}
}

func TestWebhookSyncExtendsRealServerWriteDeadline(t *testing.T) {
	resetGate()
	f := newFixture(t, map[string]string{
		"slow-reply.yaml": `name: Slow reply past WriteTimeout
on:
  webhook:
    path: /hooks/slow-reply
    respond:
      mode: sync
      timeout: 2s
steps:
  - name: pause
    block:
      label: pause-before-reply
  - name: reply
    respond:
      status: 200
      json:
        ok: true
`,
	})
	f.svc.Start()
	defer f.svc.Stop(2 * time.Second)

	srv := httptest.NewUnstartedServer(f.svc.Hooks())
	// Intentionally shorter than the pause so the test proves SetWriteDeadline extends it.
	srv.Config.WriteTimeout = 60 * time.Millisecond
	srv.Start()
	defer srv.Close()

	go func() {
		<-gate.entered
		time.Sleep(120 * time.Millisecond)
		release()
	}()

	resp, err := srv.Client().Post(srv.URL+"/hooks/slow-reply", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST failed (write deadline not extended?): %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"ok":true}` {
		t.Fatalf("got %d %q, want 200 {\"ok\":true}", resp.StatusCode, string(body))
	}
	if resp.Header.Get("X-OnQ-Run-Id") != "1" {
		t.Fatalf("X-OnQ-Run-Id = %q, want 1", resp.Header.Get("X-OnQ-Run-Id"))
	}
}
