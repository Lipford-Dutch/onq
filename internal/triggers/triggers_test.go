package triggers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

const blockHook = `name: Blocks
%son:
  webhook:
    path: /hooks/block
steps:
  - name: wait
    block:
      label: ${trigger.body}
`

// blockTick is blockHook on a schedule; Fire is called by hand.
const blockTick = `name: Blocks
%son:
  schedule:
    cron: "* * * * *"
steps:
  - name: wait
    block:
      label: ${trigger.body}
`

func loadWF(t *testing.T, name, src string) *workflow.Workflow {
	t.Helper()
	wf, errs := workflow.Parse(name, []byte(src), testSecrets)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	return wf
}

func entered(t *testing.T) string {
	t.Helper()
	select {
	case l := <-gate.entered:
		return l
	case <-time.After(10 * time.Second):
		t.Fatal("no step started")
	}
	return ""
}

func noneEntered(t *testing.T) {
	t.Helper()
	select {
	case l := <-gate.entered:
		t.Fatalf("step %q started while another run of the workflow was going", l)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestOverlap(t *testing.T) {
	cases := []struct {
		name, src, kind string
		second          string // what Fire says of the second firing
		want            string // statuses of the two runs, in order
	}{
		{"webhook default", fmt.Sprintf(blockHook, ""), "webhook", Queued, "ok ok"},
		{"schedule default", fmt.Sprintf(blockTick, ""), "schedule", out.Skipped, "ok skipped"},
		{"skip", fmt.Sprintf(blockHook, "overlap: skip\n"), "webhook", out.Skipped, "ok skipped"},
		{"queue", fmt.Sprintf(blockTick, "overlap: queue\n"), "schedule", Queued, "ok ok"},
		{"allow", fmt.Sprintf(blockHook, "overlap: allow\n"), "webhook", out.Running, "ok ok"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resetGate()
			f := newFixture(t, nil)
			wf := loadWF(t, "block.yaml", c.src)
			r := f.svc.Runner()
			first, err := r.Fire(wf, c.kind, map[string]any{"body": "first"})
			if err != nil || first.Status != out.Running {
				t.Fatal(first, err)
			}
			entered(t)
			second, err := r.Fire(wf, c.kind, map[string]any{"body": "second"})
			if err != nil || second.Status != c.second {
				t.Fatalf("second firing: %+v %v, want %s", second, err, c.second)
			}
			if wf.Overlap == workflow.OverlapAllow {
				if l := entered(t); l != "second" {
					t.Fatalf("entered %q", l)
				}
			} else {
				noneEntered(t)
			}
			release()
			rs := f.waitRuns("block", 2)
			if got := statuses(rs); got != c.want {
				t.Fatalf("statuses %q, want %q", got, c.want)
			}
			if rs[1].ID != second.ID {
				t.Errorf("Fire said run %d, stored %d", second.ID, rs[1].ID)
			}
			switch wf.Overlap {
			case workflow.OverlapSkip:
				if !strings.Contains(rs[1].Error, "still going") {
					t.Errorf("skipped run error %q", rs[1].Error)
				}
			case workflow.OverlapQueue:
				if rs[1].Started.Before(rs[0].Finished) {
					t.Errorf("the queued run started %s, before the first finished %s", rs[1].Started, rs[0].Finished)
				}
			}
			f.svc.Stop(time.Second)
		})
	}
}

func TestFullQueue(t *testing.T) {
	// A webhook past a full queue gets ErrQueueFull and stores nothing; a
	// schedule's firing is stored as skipped.
	for _, kind := range []string{"webhook", "schedule"} {
		t.Run(kind, func(t *testing.T) {
			resetGate()
			f := newFixture(t, nil).withQueue(2)
			src := fmt.Sprintf(blockHook, "")
			if kind == "schedule" {
				src = fmt.Sprintf(blockTick, "overlap: queue\n")
			}
			wf := loadWF(t, "block.yaml", src)
			r := f.svc.Runner()
			r.Fire(wf, kind, map[string]any{"body": "first"})
			entered(t)
			for i := 0; i < 2; i++ {
				if got, err := r.Fire(wf, kind, map[string]any{"body": "queued"}); err != nil || got.Status != Queued {
					t.Fatalf("queued firing %d: %+v %v", i, got, err)
				}
			}
			last, err := r.Fire(wf, kind, map[string]any{"body": "too many"})
			release()
			if kind == "webhook" {
				if err != ErrQueueFull {
					t.Fatalf("past a full queue: %+v %v", last, err)
				}
				if got := statuses(f.waitRuns("block", 3)); got != "ok ok ok" {
					t.Errorf("statuses %q", got)
				}
			} else {
				rs := f.waitRuns("block", 4)
				if got := rs[3]; err != nil || got.Status != out.Skipped || !strings.Contains(got.Error, "2 runs of this workflow are already waiting") {
					t.Errorf("last run %s %q (%v)", got.Status, got.Error, err)
				}
			}
			f.svc.Stop(time.Second)
		})
	}
}

func TestFiftyWebhooksAtOnce(t *testing.T) {
	f := newFixture(t, map[string]string{"burst.yaml": "name: Burst\non:\n  webhook:\n    path: /hooks/burst\nsteps:\n  - name: say\n    command:\n      argv: [echo, \"n ${trigger.body.n}\"]\n"})
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	var wg sync.WaitGroup
	codes := make(chan int, 50)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- hookPost(f.svc, "/hooks/burst", "", fmt.Sprintf(`{"n": %d}`, i), nil).Code
		}()
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != http.StatusAccepted {
			t.Errorf("a post was answered %d", c)
		}
	}
	rs := f.waitRuns("burst", 50)
	for i, r := range rs {
		if r.Status != out.OK {
			t.Errorf("run %d is %s: %s", r.ID, r.Status, r.Error)
		}
		if i > 0 && r.Started.Before(rs[i-1].Finished) {
			t.Errorf("run %d started before run %d finished", r.ID, rs[i-1].ID)
		}
	}
}

const scheduled = `name: Every five minutes
%son:
  schedule:
    cron: "%s"
    timezone: UTC
steps:
  - name: say
    command:
      argv: [echo, "${trigger.time}"]
`

func TestScheduleFiresOnTheFakeClock(t *testing.T) {
	f := newFixture(t, map[string]string{"tick.yaml": fmt.Sprintf(scheduled, "", "*/5 * * * *")})
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	waitFor(t, "the schedule to wait", func() bool { return f.clock.pending() == 1 })
	f.clock.Advance(3 * time.Minute) // 09:04: not yet
	if n := len(f.runs("tick")); n != 0 {
		t.Fatalf("%d runs before the time", n)
	}
	f.clock.Advance(time.Minute) // 09:05
	rs := f.waitRuns("tick", 1)
	if got := rs[0].Payload.(map[string]any)["time"]; got != "2026-11-30T09:05:00Z" {
		t.Errorf("trigger.time %v", got)
	}
	waitFor(t, "the next wait", func() bool { return f.clock.pending() == 1 })
	f.clock.Advance(5 * time.Minute)
	rs = f.waitRuns("tick", 2)
	if rs[1].Trigger != "schedule" || rs[1].Payload.(map[string]any)["time"] != "2026-11-30T09:10:00Z" {
		t.Errorf("second run %+v", rs[1])
	}
}

func TestCatchUp(t *testing.T) {
	for _, catchUp := range []bool{false, true} {
		t.Run(strconv.FormatBool(catchUp), func(t *testing.T) {
			key := ""
			if catchUp {
				key = "catch_up: true\n"
			}
			f := newFixture(t, map[string]string{"hourly.yaml": fmt.Sprintf(scheduled, key, "0 * * * *")})
			// The last scheduled run fired at 06:00; it is now 09:01, so 07:00,
			// 08:00 and 09:00 were missed.
			last, _ := time.Parse(time.RFC3339, "2026-11-30T06:00:00Z")
			if _, err := f.db.Recorder(secrets.NewRedactor(testSecrets), store.Meta{Trigger: "schedule"}).Skipped("hourly", nil, last, "earlier"); err != nil {
				t.Fatal(err)
			}
			f.svc.Start()
			defer f.svc.Stop(time.Second)
			waitFor(t, "the schedule to wait", func() bool { return f.clock.pending() == 1 })
			if !catchUp {
				if n := len(f.runs("hourly")); n != 1 {
					t.Fatalf("%d runs without catch_up", n)
				}
				return
			}
			rs := f.waitRuns("hourly", 2)
			if got := rs[1].Payload.(map[string]any)["time"]; got != "2026-11-30T07:00:00Z" {
				t.Errorf("caught up %v", got)
			}
		})
	}
}

const polled = `name: New items
on:
  poll:
    url: %s
    headers:
      X-Token: ${secrets.hook_token}
    every: 10s
    items: ${response.body.items}
steps:
  - name: say
    command:
      argv: [echo, "${trigger.item.id}"]
`

// feed is a fake poll source whose items and status a test sets.
type feed struct {
	mu     sync.Mutex
	items  []map[string]any
	status int
	hits   atomic.Int32
	token  string
}

func (f *feed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = r.Header.Get("X-Token")
	defer f.hits.Add(1)
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"items": f.items})
}

func (f *feed) set(status int, ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
	f.items = nil
	for _, id := range ids {
		f.items = append(f.items, map[string]any{"id": id})
	}
}

func TestPollFiresOncePerNewItem(t *testing.T) {
	src := &feed{}
	srv := httptest.NewServer(src)
	defer srv.Close()
	src.set(0, "a", "b")
	f := newFixture(t, map[string]string{"feed.yaml": fmt.Sprintf(polled, srv.URL)})
	f.svc.Start()

	// The first poll records a and b and fires nothing.
	waitFor(t, "the first poll", func() bool { return src.hits.Load() == 1 && f.clock.pending() == 1 })
	if n := len(f.runs("feed")); n != 0 {
		t.Fatalf("the first poll fired %d runs", n)
	}
	if src.token != "hook-token-for-tests" {
		t.Errorf("the poll sent X-Token %q", src.token)
	}
	src.set(0, "a", "b", "c")
	f.clock.Advance(10 * time.Second)
	rs := f.waitRuns("feed", 1)
	if rs[0].Payload.(map[string]any)["item"].(map[string]any)["id"] != "c" || rs[0].Trigger != "poll" {
		t.Errorf("run %+v", rs[0])
	}

	// A failed fetch marks nothing seen; d fires once it succeeds.
	waitFor(t, "the next wait", func() bool { return f.clock.pending() == 1 })
	src.set(500, "a", "b", "c", "d")
	f.clock.Advance(10 * time.Second)
	waitFor(t, "the failed poll", func() bool { return src.hits.Load() == 3 && f.clock.pending() == 1 })
	if !strings.Contains(f.log.String(), "event=poll-failed workflow=feed") {
		t.Errorf("the failed poll was not logged:\n%s", f.log)
	}
	f.svc.Stop(time.Second)

	// Across a restart with the same history: d and e fire, nothing else.
	src.set(0, "a", "b", "c", "d", "e")
	f.svc = f.service()
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	rs = f.waitRuns("feed", 3)
	var ids []string
	for _, r := range rs {
		ids = append(ids, r.Payload.(map[string]any)["item"].(map[string]any)["id"].(string))
	}
	if got := strings.Join(ids, " "); got != "c d e" {
		t.Errorf("fired for %q, want c d e", got)
	}
}

func hookPost(svc *Service, path, secret, body string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set(SecretHeader, secret)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	svc.Hooks().ServeHTTP(w, req)
	return w
}

const secretHook = `name: Secret hook
on:
  webhook:
    path: /hooks/lead
    secret: hook_token
steps:
  - name: say
    command:
      argv: [echo, "${trigger.body.name}"]
`

func TestWebhook(t *testing.T) {
	f := newFixture(t, map[string]string{"lead.yaml": secretHook})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	cases := []struct {
		name, method, path, secret, body string
		code                             int
	}{
		{"missing secret", "POST", "/hooks/lead", "", `{"name":"Ada"}`, 401},
		{"wrong secret", "POST", "/hooks/lead", "hook-token-for-test", `{"name":"Ada"}`, 401},
		{"oversized", "POST", "/hooks/lead", "hook-token-for-tests", `"` + strings.Repeat("x", MaxBody) + `"`, 413},
		{"not json", "POST", "/hooks/lead", "hook-token-for-tests", `{"name":`, 400},
		{"unknown path", "POST", "/hooks/nope", "", `{}`, 404},
		{"get", "GET", "/hooks/lead", "", "", 405},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		req.Header.Set("Content-Type", "application/json")
		if c.secret != "" {
			req.Header.Set(SecretHeader, c.secret)
		}
		w := httptest.NewRecorder()
		f.svc.Hooks().ServeHTTP(w, req)
		if w.Code != c.code {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.code)
		}
	}
	if n := len(f.runs("lead")); n != 0 {
		t.Fatalf("refused requests made %d runs", n)
	}
	if !strings.Contains(f.log.String(), "event=refused workflow=lead") {
		t.Errorf("a refusal was not logged:\n%s", f.log)
	}

	w := hookPost(f.svc, "/hooks/lead?source=site&tag=a&tag=b", "hook-token-for-tests", `{"name":"Ada"}`,
		map[string]string{"Authorization": "Bearer x", "Cookie": "c=1", "X-Custom": "yes"})
	if w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var fired Fired
	if err := json.Unmarshal(w.Body.Bytes(), &fired); err != nil || fired.ID == 0 || fired.Status != "running" {
		t.Fatalf("response %s", w.Body)
	}
	rs := f.waitRuns("lead", 1)
	if rs[0].ID != fired.ID || rs[0].Status != "ok" || rs[0].Trigger != "webhook" {
		t.Fatalf("run %+v", rs[0])
	}
	p := rs[0].Payload.(map[string]any)
	headers := p["headers"].(map[string]any)
	for _, h := range []string{"authorization", "cookie", "x-onq-secret"} {
		if _, ok := headers[h]; ok {
			t.Errorf("header %s was stored", h)
		}
	}
	if headers["x-custom"] != "yes" || p["body"].(map[string]any)["name"] != "Ada" {
		t.Errorf("payload %v", p)
	}
	if q := p["query"].(map[string]any); q["source"] != "site" || q["tag"] != "a, b" {
		t.Errorf("query %v", q)
	}
	run, _ := f.db.Get(fired.ID)
	if out := run.Steps[0].Output.(map[string]any)["stdout"]; out != "Ada\n" {
		t.Errorf("stdout %q", out)
	}
	if strings.Contains(f.log.String(), "hook-token-for-tests") {
		t.Error("the secret is in the log")
	}
}

func TestWebhookTextBody(t *testing.T) {
	f := newFixture(t, map[string]string{"open.yaml": strings.Replace(strings.Replace(secretHook, "    secret: hook_token\n", "", 1), "${trigger.body.name}", "${trigger.body}", 1)})
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	req := httptest.NewRequest("POST", "/hooks/lead", strings.NewReader("plain words"))
	w := httptest.NewRecorder()
	f.svc.Hooks().ServeHTTP(w, req)
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rs := f.waitRuns("open", 1)
	if rs[0].Payload.(map[string]any)["body"] != "plain words" {
		t.Errorf("payload %v", rs[0].Payload)
	}
}

func TestReload(t *testing.T) {
	resetGate()
	hook := func(path, word string) string {
		return fmt.Sprintf("name: Reloads\non:\n  webhook:\n    path: %s\nsteps:\n  - name: wait\n    block:\n      label: x\n  - name: say\n    command:\n      argv: [echo, %s]\n", path, word)
	}
	f := newFixture(t, map[string]string{
		"hook.yaml": hook("/hooks/a", "v1"),
		"tick.yaml": fmt.Sprintf(scheduled, "", "*/5 * * * *"),
	})
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	if h := f.svc.Health(); h.Workflows != 2 || h.Invalid != 0 {
		t.Fatalf("health %+v", h)
	}

	// A run in flight finishes on the version it started with.
	if w := hookPost(f.svc, "/hooks/a", "", "{}", nil); w.Code != 202 {
		t.Fatalf("%d", w.Code)
	}
	entered(t)
	f.write("hook.yaml", hook("/hooks/b", "version2"))
	f.svc.Scan()
	if w := hookPost(f.svc, "/hooks/a", "", "{}", nil); w.Code != 404 {
		t.Errorf("the old path answers %d after the edit", w.Code)
	}
	release()
	rs := f.waitRuns("hook", 1)
	run, _ := f.db.Get(rs[0].ID)
	if out := run.Steps[1].Output.(map[string]any)["stdout"]; out != "v1\n" {
		t.Errorf("the run in flight gave %q, want v1", out)
	}
	if w := hookPost(f.svc, "/hooks/b", "", "{}", nil); w.Code != 202 {
		t.Fatalf("the new path answers %d", w.Code)
	}
	rs = f.waitRuns("hook", 2)
	run, _ = f.db.Get(rs[1].ID)
	if out := run.Steps[1].Output.(map[string]any)["stdout"]; out != "version2\n" {
		t.Errorf("the edited version gave %q", out)
	}

	// An invalid edit keeps the last good version and says why.
	f.write("hook.yaml", "name: Broken\non:\n  webhook: {}\nsteps: []\n")
	f.svc.Scan()
	if h := f.svc.Health(); h.Workflows != 2 || h.Invalid != 1 {
		t.Errorf("health after an invalid edit %+v", h)
	}
	log := f.log.String()
	if !strings.Contains(log, "event=invalid workflow=hook") || !strings.Contains(log, "event=kept workflow=hook") {
		t.Errorf("the invalid edit was not logged:\n%s", log)
	}
	if w := hookPost(f.svc, "/hooks/b", "", "{}", nil); w.Code != 202 {
		t.Errorf("the last good version answers %d", w.Code)
	}
	f.waitRuns("hook", 3)

	// A removed file stops its trigger.
	if err := os.Remove(filepath.Join(f.dir, "workflows", "tick.yaml")); err != nil {
		t.Fatal(err)
	}
	f.svc.Scan()
	f.clock.Advance(time.Hour)
	time.Sleep(50 * time.Millisecond)
	if n := len(f.runs("tick")); n != 0 {
		t.Errorf("a removed schedule fired %d runs", n)
	}
	if h := f.svc.Health(); h.Workflows != 1 {
		t.Errorf("health after removing %+v", h)
	}
}

func TestDuplicateHookPath(t *testing.T) {
	f := newFixture(t, map[string]string{
		"a.yaml": secretHook,
		"b.yaml": strings.Replace(secretHook, "Secret hook", "Same path", 1),
	})
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	if h := f.svc.Health(); h.Workflows != 1 || h.Invalid != 1 {
		t.Errorf("health %+v", h)
	}
	if !strings.Contains(f.log.String(), "/hooks/lead is already used by a.yaml") {
		t.Errorf("log:\n%s", f.log)
	}
}

func TestShutdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	pids := filepath.Join(t.TempDir(), "pids")
	f := newFixture(t, map[string]string{
		"quick.yaml": "name: Quick\non:\n  webhook:\n    path: /hooks/quick\nsteps:\n  - name: nap\n    command:\n      shell: sleep 0.3\n",
		// The shell starts a child that would outlive it if only the shell were killed.
		"slow.yaml": fmt.Sprintf("name: Slow\non:\n  webhook:\n    path: /hooks/slow\nsteps:\n  - name: nap\n    command:\n      shell: sleep 30 & echo $! >> %s; wait\n", pids),
	})
	base := runtime.NumGoroutine()
	f.svc.Start()
	for _, p := range []string{"/hooks/quick", "/hooks/slow"} {
		if w := hookPost(f.svc, p, "", "{}", nil); w.Code != 202 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	waitFor(t, "the slow step to start", func() bool { b, _ := os.ReadFile(pids); return len(bytes.TrimSpace(b)) > 0 })
	began := time.Now()
	f.svc.Stop(time.Second)
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("Stop took %s", took)
	}
	if got := statuses(f.runs("quick")); got != "ok" {
		t.Errorf("the quick run is %s, want ok", got)
	}
	slow := f.runs("slow")
	if statuses(slow) != "failed" {
		t.Errorf("the slow run is %s, want failed", statuses(slow))
	}
	if w := hookPost(f.svc, "/hooks/quick", "", "{}", nil); w.Code != 404 && w.Code != 503 {
		t.Errorf("a webhook after Stop answered %d", w.Code)
	}
	b, _ := os.ReadFile(pids)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	waitFor(t, "the slow step's child to go", func() bool { return !processAlive(pid) })
	waitFor(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= base })
}

func TestStopAbandonsQueued(t *testing.T) {
	resetGate()
	f := newFixture(t, nil)
	wf := loadWF(t, "block.yaml", fmt.Sprintf(blockHook, "overlap: queue\n"))
	r := f.svc.Runner()
	r.Fire(wf, "webhook", map[string]any{"body": "first"})
	entered(t)
	r.Fire(wf, "webhook", map[string]any{"body": "second"})
	f.svc.Stop(50 * time.Millisecond)
	rs := f.runs("block")
	if got := statuses(rs); got != "failed failed" {
		t.Fatalf("statuses %q", got)
	}
	if !strings.Contains(rs[1].Error, "stopped before the run started") {
		t.Errorf("queued run error %q", rs[1].Error)
	}
	if _, err := r.Fire(wf, "webhook", nil); err != ErrStopping {
		t.Errorf("Fire after Stop: %v", err)
	}
}

func TestLoggerRedactsAndQuotes(t *testing.T) {
	var b bytes.Buffer
	l := NewLogger(&b, nil)
	l.now = func() time.Time { return time.Date(2026, 11, 30, 9, 0, 0, 0, time.FixedZone("x", 3600)) }
	l.SetRedactor(secrets.NewRedactor(testSecrets))
	l.Log("fired", "workflow", "a", "error", "bad hook-token-for-tests\nhere", "empty", "", "took", 1500*time.Microsecond)
	want := `time=2026-11-30T08:00:00.000Z event=fired workflow=a error="bad •••• ${secrets.hook_token}\nhere" empty="" took=2ms` + "\n"
	if b.String() != want {
		t.Errorf("got  %s\nwant %s", b.String(), want)
	}
}

// A poll item the overlap rule turns away is not marked seen, so the next
// poll offers it again: with a full queue, and with overlap: skip.
func TestPollItemTurnedAwayComesBack(t *testing.T) {
	cases := []struct {
		name, overlap string
		queue         int
		first         string // the items that run before the gate opens
	}{
		{"full queue", "", 1, "b c"},
		{"skip", "overlap: skip\n", 0, "b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resetGate()
			src := &feed{}
			srv := httptest.NewServer(src)
			defer srv.Close()
			src.set(0, "a")
			wf := fmt.Sprintf("name: Blocking feed\n%son:\n  poll:\n    url: %s\n    every: 10s\n    items: ${response.body.items}\nsteps:\n  - name: wait\n    block:\n      label: ${trigger.item.id}\n", c.overlap, srv.URL)
			f := newFixture(t, map[string]string{"feed.yaml": wf}).withQueue(c.queue)
			f.svc.Start()
			defer f.svc.Stop(time.Second)
			waitFor(t, "the first poll", func() bool { return src.hits.Load() == 1 && f.clock.pending() == 1 })

			src.set(0, "a", "b", "c", "d")
			f.clock.Advance(10 * time.Second)
			entered(t) // b runs and blocks
			waitFor(t, "the second poll", func() bool { return src.hits.Load() == 2 && f.clock.pending() == 1 })
			if n := len(f.runs("feed")); n != len(strings.Fields(c.first)) {
				t.Fatalf("%d runs stored, want %d: only fired items are stored", n, len(strings.Fields(c.first)))
			}
			release()
			f.waitRuns("feed", len(strings.Fields(c.first)))

			// With skip, each poll fires the next item while the one before
			// it still starts up, so it may take a poll per item.
			for polls := 2; len(f.runs("feed")) < 3 && polls < 6; polls++ {
				waitFor(t, "the next wait", func() bool { return f.clock.pending() == 1 })
				f.clock.Advance(10 * time.Second)
				// The poll has fired what it will once it waits again.
				waitFor(t, "the poll", func() bool { return src.hits.Load() == int32(polls+1) && f.clock.pending() == 1 })
				f.waitRuns("feed", len(f.runs("feed")))
			}
			rs := f.waitRuns("feed", 3)
			var ids []string
			for _, r := range rs {
				if r.Status != out.OK {
					t.Errorf("run %d is %s", r.ID, r.Status)
				}
				ids = append(ids, r.Payload.(map[string]any)["item"].(map[string]any)["id"].(string))
			}
			if got := strings.Join(ids, " "); got != "b c d" {
				t.Errorf("ran %q, want b c d", got)
			}
		})
	}
}

func TestWebhookQueueFullIs429(t *testing.T) {
	resetGate()
	f := newFixture(t, map[string]string{"block.yaml": fmt.Sprintf(blockHook, "")}).withQueue(1)
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	if w := hookPost(f.svc, "/hooks/block", "", `"first"`, nil); w.Code != 202 || !strings.Contains(w.Body.String(), `"status":"running"`) {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	entered(t)
	if w := hookPost(f.svc, "/hooks/block", "", `"second"`, nil); w.Code != 202 || !strings.Contains(w.Body.String(), `"status":"queued"`) {
		t.Fatalf("second: %d %s", w.Code, w.Body)
	}
	w := hookPost(f.svc, "/hooks/block", "", `"third"`, nil)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("third: %d %s, Retry-After %q", w.Code, w.Body, w.Header().Get("Retry-After"))
	}
	release()
	if got := statuses(f.waitRuns("block", 2)); got != "ok ok" {
		t.Errorf("statuses %q: the refused post must store no run", got)
	}
}

func TestWebhookOverlapAllowAndSkipBounded(t *testing.T) {
	t.Run("allow", func(t *testing.T) {
		resetGate()
		f := newFixture(t, map[string]string{"block.yaml": fmt.Sprintf(blockHook, "overlap: allow\n")}).withQueue(1)
		f.svc.Start()
		defer f.svc.Stop(time.Second)
		limit := DefaultMaxRuns + 1
		for i := 0; i < limit; i++ {
			if w := hookPost(f.svc, "/hooks/block", "", fmt.Sprintf("%q", strconv.Itoa(i+1)), nil); w.Code != http.StatusAccepted {
				t.Fatalf("post %d: %d %s", i+1, w.Code, w.Body)
			}
			if i == 0 {
				entered(t)
			}
		}
		if w := hookPost(f.svc, "/hooks/block", "", `"over"`, nil); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
			t.Fatalf("over limit: %d %s, Retry-After %q", w.Code, w.Body, w.Header().Get("Retry-After"))
		}
		release()
		rs := f.waitRuns("block", limit)
		if len(rs) != limit {
			t.Errorf("got %d stored runs, want %d (refused post must store nothing)", len(rs), limit)
		}
	})
	t.Run("skip", func(t *testing.T) {
		resetGate()
		f := newFixture(t, map[string]string{"block.yaml": fmt.Sprintf(blockHook, "overlap: skip\n")}).withQueue(1)
		f.svc.Start()
		defer f.svc.Stop(time.Second)
		if w := hookPost(f.svc, "/hooks/block", "", `"1"`, nil); w.Code != http.StatusAccepted {
			t.Fatalf("first: %d %s", w.Code, w.Body)
		}
		entered(t)
		// First skipped webhook is stored per PLAN §9.9; beyond maxQueue(1) it gets 429 and stores nothing.
		if w := hookPost(f.svc, "/hooks/block", "", `"2"`, nil); w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"status":"skipped"`) {
			t.Fatalf("second: %d %s", w.Code, w.Body)
		}
		if w := hookPost(f.svc, "/hooks/block", "", `"3"`, nil); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
			t.Fatalf("third: %d %s, Retry-After %q", w.Code, w.Body, w.Header().Get("Retry-After"))
		}
		release()
		if got := statuses(f.waitRuns("block", 2)); got != "ok skipped" {
			t.Errorf("statuses %q: the refused post must store no run", got)
		}
	})
}

// Renaming a webhook's file (mv lead.yaml a.yaml) keeps its path working,
// whichever way the new name sorts.
func TestRenameWebhookFile(t *testing.T) {
	for _, to := range []string{"a.yaml", "z.yaml"} {
		t.Run(to, func(t *testing.T) {
			f := newFixture(t, map[string]string{"lead.yaml": secretHook})
			f.svc.Start()
			defer f.svc.Stop(time.Second)
			wfs := filepath.Join(f.dir, "workflows")
			if err := os.Rename(filepath.Join(wfs, "lead.yaml"), filepath.Join(wfs, to)); err != nil {
				t.Fatal(err)
			}
			f.svc.Scan()
			if h := f.svc.Health(); h.Workflows != 1 || h.Invalid != 0 {
				t.Errorf("health %+v after the rename\n%s", h, f.log)
			}
			if w := hookPost(f.svc, "/hooks/lead", "hook-token-for-tests", `{"name":"Ada"}`, nil); w.Code != 202 {
				t.Errorf("the webhook answers %d after the rename", w.Code)
			}
		})
	}
}

// A workflow refused because another has its webhook path starts by itself
// once the other is gone or moves, and is logged once while it waits.
func TestHookPathConflictResolves(t *testing.T) {
	second := strings.Replace(secretHook, "Secret hook", "Same path", 1)
	for _, how := range []string{"removed", "moved", "moved, sorts after"} {
		t.Run(how, func(t *testing.T) {
			owner, waits := "a.yaml", "b.yaml"
			if how == "moved, sorts after" {
				owner, waits = "b.yaml", "a.yaml"
			}
			f := newFixture(t, map[string]string{owner: secretHook})
			f.svc.Start()
			defer f.svc.Stop(time.Second)
			f.write(waits, second)
			for i := 0; i < 3; i++ {
				f.svc.Scan()
			}
			if h := f.svc.Health(); h.Workflows != 1 || h.Invalid != 1 {
				t.Fatalf("health %+v", h)
			}
			if n := strings.Count(f.log.String(), "is already used by "+owner); n != 1 {
				t.Errorf("the conflict was logged %d times, want once\n%s", n, f.log)
			}
			want := 2
			if how == "removed" {
				want = 1
				os.Remove(filepath.Join(f.dir, "workflows", owner))
			} else {
				f.write(owner, strings.Replace(secretHook, "/hooks/lead", "/hooks/elsewhere", 1))
			}
			f.svc.Scan()
			if h := f.svc.Health(); h.Workflows != want || h.Invalid != 0 {
				t.Fatalf("health %+v after the owner was %s\n%s", h, how, f.log)
			}
			if w := hookPost(f.svc, "/hooks/lead", "hook-token-for-tests", `{"name":"Ada"}`, nil); w.Code != 202 {
				t.Errorf("the webhook answers %d", w.Code)
			}
			f.waitRuns(strings.TrimSuffix(waits, ".yaml"), 1)
		})
	}
}

// With key, an item is known by that alone: the rest of it may change
// without another run. Adding or changing key starts with a first poll.
func TestPollKey(t *testing.T) {
	src := &feed{}
	srv := httptest.NewServer(src)
	defer srv.Close()
	set := func(downloads int, ids ...any) {
		src.mu.Lock()
		defer src.mu.Unlock()
		src.items = []map[string]any{}
		for _, id := range ids {
			src.items = append(src.items, map[string]any{"id": id, "downloads": downloads})
		}
	}
	set(0)
	whole := fmt.Sprintf(polled, srv.URL)
	keyed := strings.Replace(whole, "    items: ${response.body.items}\n", "    items: ${response.body.items}\n    key: ${item.id}\n", 1)
	if keyed == whole {
		t.Fatal("the fixture changed")
	}
	f := newFixture(t, map[string]string{"feed.yaml": keyed})
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	polls := int32(0)
	settle := func() {
		t.Helper()
		polls++
		waitFor(t, "the poll", func() bool { return src.hits.Load() == polls && f.clock.pending() == 1 })
	}
	next := func() {
		t.Helper()
		f.clock.Advance(10 * time.Second)
		settle()
	}
	settle() // the first poll, of an empty feed

	set(1, 101, 102)
	next()
	f.waitRuns("feed", 2)
	for d := 2; d < 5; d++ {
		set(d, 101, 102)
		next()
	}
	if n := len(f.runs("feed")); n != 2 {
		t.Fatalf("a changed counter fired items again: %d runs", n)
	}
	set(5, 101, 102, 103, 103)
	next()
	rs := f.waitRuns("feed", 3)
	if id := fmt.Sprint(rs[2].Payload.(map[string]any)["item"].(map[string]any)["id"]); id != "103" {
		t.Errorf("fired for %s, want 103 once", id)
	}

	// An item with no key is an error, not a match for every other such item.
	set(6, 101, nil)
	next()
	if !strings.Contains(f.log.String(), "event=poll-failed workflow=feed error=\"key: item 2:") {
		t.Errorf("a null key was not refused:\n%s", f.log)
	}

	// Without the key, the items hash differently: that fires nothing.
	set(7, 101, 102, 103)
	f.write("feed.yaml", whole)
	waitFor(t, "one wait", func() bool { return f.clock.pending() == 1 })
	before := src.hits.Load()
	f.svc.Scan()
	waitFor(t, "the poll after the edit", func() bool { return src.hits.Load() == before+1 && f.clock.pending() >= 1 })
	f.waitRuns("feed", 3)
}
