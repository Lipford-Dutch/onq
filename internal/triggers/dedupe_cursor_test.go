package triggers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func TestWebhookDedupeByBody(t *testing.T) {
	f := newFixture(t, map[string]string{
		"dedupe.yaml": `
name: Deduped webhook
on:
  webhook:
    path: /hooks/events
    dedupe: ${trigger.body.delivery}
steps:
  - name: ok
    command:
      argv: [echo, "${trigger.body.delivery}"]
`,
	})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	post := func(body string) (int, Fired) {
		req := httptest.NewRequest(http.MethodPost, "/hooks/events", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		f.svc.Hooks().ServeHTTP(rec, req)
		var out Fired
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return rec.Code, out
	}

	code1, f1 := post(`{"delivery":"evt-100","msg":"hello"}`)
	if code1 != http.StatusAccepted || f1.ID == 0 || f1.Duplicate {
		t.Fatalf("first delivery: code=%d fired=%+v", code1, f1)
	}
	f.waitRuns("dedupe", 1)

	// Duplicate delivery returns original run_id and does not spawn a second run.
	code2, f2 := post(`{"delivery":"evt-100","msg":"hello"}`)
	if code2 != http.StatusAccepted || f2.ID != f1.ID || !f2.Duplicate {
		t.Fatalf("duplicate delivery: code=%d fired=%+v (want run_id=%d duplicate=true)", code2, f2, f1.ID)
	}
	// The answer says what became of that run, not what it was when it fired.
	if f2.Status != "ok" {
		t.Fatalf("duplicate delivery after the run finished: status %q, want ok", f2.Status)
	}
	if rs := f.runs("dedupe"); len(rs) != 1 {
		t.Fatalf("got %d runs after duplicate, want 1", len(rs))
	}

	// Distinct delivery key spawns a new run.
	code3, f3 := post(`{"delivery":"evt-101","msg":"world"}`)
	if code3 != http.StatusAccepted || f3.ID == f1.ID || f3.Duplicate {
		t.Fatalf("distinct delivery: code=%d fired=%+v", code3, f3)
	}
	f.waitRuns("dedupe", 2)

	// After 24h TTL expires, the original key may fire again.
	f.clock.Advance(24*time.Hour + time.Minute)
	code4, f4 := post(`{"delivery":"evt-100","msg":"again"}`)
	if code4 != http.StatusAccepted || f4.ID == f1.ID || f4.Duplicate {
		t.Fatalf("post-TTL delivery: code=%d fired=%+v", code4, f4)
	}
	f.waitRuns("dedupe", 3)
}

func TestWebhookDedupeByHeaderAndConcurrent(t *testing.T) {
	f := newFixture(t, map[string]string{
		"hdr.yaml": `
name: Header dedupe
on:
  webhook:
    path: /hooks/hdr
    dedupe: ${trigger.headers['webhook-id']}
steps:
  - name: ok
    command:
      argv: [echo, hi]
`,
	})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	// Fire 5 concurrent identical deliveries: exactly 1 run should be created.
	const n = 5
	results := make([]Fired, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/hooks/hdr", bytes.NewBufferString(`{"a":1}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Webhook-Id", "msg_abc123")
			rec := httptest.NewRecorder()
			f.svc.Hooks().ServeHTTP(rec, req)
			if rec.Code != http.StatusAccepted {
				t.Errorf("status %d", rec.Code)
				return
			}
			_ = json.NewDecoder(rec.Body).Decode(&results[idx])
		}(i)
	}
	wg.Wait()
	f.waitRuns("hdr", 1)

	firstID := results[0].ID
	if firstID == 0 {
		t.Fatalf("expected non-zero run_id, got %+v", results)
	}
	dups := 0
	for _, r := range results {
		if r.ID != firstID {
			t.Errorf("mismatched run_id %d, want %d", r.ID, firstID)
		}
		if r.Duplicate {
			dups++
		}
	}
	if dups != n-1 {
		t.Errorf("got %d duplicates, want %d", dups, n-1)
	}

	// Missing header proceeds without deduplication.
	req := httptest.NewRequest(http.MethodPost, "/hooks/hdr", bytes.NewBufferString(`{"a":2}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.svc.Hooks().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("missing header status %d", rec.Code)
	}
	f.waitRuns("hdr", 2)
}

func TestPollCursorItemPaginationAndRestart(t *testing.T) {
	var mu sync.Mutex
	var requested []string
	allEvents := []map[string]any{
		{"id": 1, "name": "one"},
		{"id": 2, "name": "two"},
		{"id": 3, "name": "three"},
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after := r.URL.Query().Get("after")
		mu.Lock()
		requested = append(requested, after)
		var afterID int
		fmt.Sscanf(after, "%d", &afterID)
		var page []map[string]any
		for _, e := range allEvents {
			if e["id"].(int) > afterID {
				page = append(page, e)
			}
		}
		hasMore := false
		if len(page) > 2 {
			page = page[:2]
			hasMore = true
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"events":   page,
			"has_more": hasMore,
		})
	}))
	defer ts.Close()

	wfYAML := fmt.Sprintf(`
name: Paginated events
on:
  poll:
    url: %s/events?after=${cursor}
    every: 1m
    items: ${response.body.events}
    cursor:
      start: "0"
      next: ${item.id}
      more: ${response.body.has_more}
steps:
  - name: ok
    command:
      argv: [echo, "${trigger.item.name}"]
`, ts.URL)

	f := newFixture(t, map[string]string{"feed.yaml": wfYAML})
	f.svc.Start()
	// First poll should paginate across page 1 (items 1,2) and page 2 (item 3).
	f.waitRuns("feed", 3)
	f.svc.Stop(time.Second)

	mu.Lock()
	gotFirst := append([]string(nil), requested...)
	allEvents = append(allEvents, map[string]any{"id": 4, "name": "four"})
	mu.Unlock()
	if len(gotFirst) != 2 || gotFirst[0] != "0" || gotFirst[1] != "2" {
		t.Fatalf("first poll cursors = %v, want [0 2]", gotFirst)
	}

	// Simulate restart: new Service on the same DB resumes from cursor "3".
	f.svc = f.service()
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	f.waitRuns("feed", 4)
	mu.Lock()
	gotAll := append([]string(nil), requested...)
	mu.Unlock()
	if len(gotAll) < 3 || gotAll[2] != "3" {
		t.Fatalf("after restart cursors = %v, want 3rd request after=3", gotAll)
	}
}

func TestPollCursorBackpressureResumesAtItem(t *testing.T) {
	resetGate()
	var mu sync.Mutex
	var requested []string
	allEvents := []map[string]any{
		{"id": 10, "name": "a"},
		{"id": 11, "name": "b"},
		{"id": 12, "name": "c"},
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after := r.URL.Query().Get("after")
		mu.Lock()
		requested = append(requested, after)
		var afterID int
		fmt.Sscanf(after, "%d", &afterID)
		var page []map[string]any
		for _, e := range allEvents {
			if e["id"].(int) > afterID {
				page = append(page, e)
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"events": page})
	}))
	defer ts.Close()

	wfYAML := fmt.Sprintf(`
name: Backpressure cursor
overlap: skip
on:
  poll:
    url: %s/events?after=${cursor}
    every: 1m
    items: ${response.body.events}
    cursor:
      start: "0"
      next: ${item.id}
steps:
  - name: hold
    block:
      label: "${trigger.item.name}"
`, ts.URL)

	f := newFixture(t, map[string]string{"bp.yaml": wfYAML})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	// Item 10 enters gate; items 11 and 12 hit ErrBusy (overlap: skip) so cursor stops at "10".
	if got := <-gate.entered; got != "a" {
		t.Fatalf("entered %q, want a", got)
	}
	waitFor(t, "cursor persisted at 10", func() bool {
		v, ok, _ := f.db.PollCursor("bp", "${item.id}")
		return ok && v == "10"
	})

	waitFor(t, "poll 1 recorded", func() bool {
		return pollLastTime(f.svc, "bp").Equal(f.clock.Now()) && f.clock.pending() >= 1
	})
	release()
	f.waitRuns("bp", 1)
	waitFor(t, "runner idle", func() bool { return f.svc.Runner().Running() == 0 })

	// Next poll resumes from after=10 and fires item 11 ("b"); item 12 hits ErrBusy.
	resetGate()
	f.clock.Advance(time.Minute)
	if got := <-gate.entered; got != "b" {
		t.Fatalf("poll 2 entered %q, want b", got)
	}
	waitFor(t, "poll 2 recorded", func() bool {
		return pollLastTime(f.svc, "bp").Equal(f.clock.Now()) && f.clock.pending() >= 1
	})
	release()
	f.waitRuns("bp", 2)

	mu.Lock()
	got := append([]string(nil), requested...)
	mu.Unlock()
	if len(got) < 2 || got[0] != "0" || got[1] != "10" {
		t.Fatalf("requested cursors = %v, want [0 10 ...]", got)
	}
}

func TestPollCursorResponseLevel(t *testing.T) {
	var mu sync.Mutex
	var requested []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := r.URL.Query().Get("cursor")
		mu.Lock()
		requested = append(requested, cur)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch cur {
		case "":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events":      []map[string]any{{"id": 1}},
				"next_cursor": "tok-2",
				"has_more":    true,
			})
		case "tok-2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events":      []map[string]any{{"id": 2}},
				"next_cursor": "tok-3",
				"has_more":    false,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events":      []map[string]any{},
				"next_cursor": "",
				"has_more":    false,
			})
		}
	}))
	defer ts.Close()

	wfYAML := fmt.Sprintf(`
name: Token cursor
on:
  poll:
    url: %s/events?cursor=${cursor}
    every: 1m
    items: ${response.body.events}
    cursor:
      next: ${response.body.next_cursor}
      more: ${response.body.has_more}
steps:
  - name: ok
    command:
      argv: [echo, "${trigger.item.id}"]
`, ts.URL)

	f := newFixture(t, map[string]string{"tok.yaml": wfYAML})
	f.svc.Start()
	f.waitRuns("tok", 2)
	f.svc.Stop(time.Second)

	// Verify persisted cursor is tok-3.
	v, ok, err := f.db.PollCursor("tok", "${response.body.next_cursor}")
	if err != nil || !ok || v != "tok-3" {
		t.Fatalf("persisted cursor: v=%q ok=%v err=%v", v, ok, err)
	}
	mu.Lock()
	got := append([]string(nil), requested...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "" || got[1] != "tok-2" {
		t.Fatalf("requested cursors = %v, want [\"\" \"tok-2\"]", got)
	}
}

func TestPollCursorResponseOnlyOverlapSkipNoDuplicates(t *testing.T) {
	resetGate()
	var mu sync.Mutex
	var requested []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := r.URL.Query().Get("after")
		mu.Lock()
		requested = append(requested, cur)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if cur == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":       []map[string]any{{"id": 1}, {"id": 2}, {"id": 3}},
				"next_cursor": "p2",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items":       []map[string]any{},
			"next_cursor": cur,
		})
	}))
	defer ts.Close()

	wfYAML := fmt.Sprintf(`
name: Response cursor overlap skip
overlap: skip
on:
  poll:
    url: %s/feed.json?after=${cursor}
    every: 1m
    items: ${response.body.items}
    cursor:
      next: ${response.body.next_cursor}
steps:
  - name: hold
    block:
      label: "item-${trigger.item.id}"
`, ts.URL)

	f := newFixture(t, map[string]string{"feed.yaml": wfYAML})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	// Poll 1 fires item 1; items 2 and 3 hit overlap: skip so cursor does not move yet.
	if got := <-gate.entered; got != "item-1" {
		t.Fatalf("poll 1 entered %q, want item-1", got)
	}
	waitFor(t, "poll 1 sleeping", func() bool { return f.clock.pending() >= 1 })
	release()
	f.waitRuns("feed", 1)
	waitFor(t, "runner idle after poll 1", func() bool { return f.svc.Runner().Running() == 0 })
	if v, ok, _ := f.db.PollCursor("feed", "${response.body.next_cursor}"); ok {
		t.Fatalf("cursor moved early to %q before page finished", v)
	}

	// Poll 2 skips item 1 (already fired) and fires item 2; item 3 hits overlap: skip.
	resetGate()
	f.clock.Advance(time.Minute)
	if got := <-gate.entered; got != "item-2" {
		t.Fatalf("poll 2 entered %q, want item-2", got)
	}
	waitFor(t, "poll 2 sleeping", func() bool { return f.clock.pending() >= 1 })
	release()
	f.waitRuns("feed", 2)
	waitFor(t, "runner idle after poll 2", func() bool { return f.svc.Runner().Running() == 0 })
	if v, ok, _ := f.db.PollCursor("feed", "${response.body.next_cursor}"); ok {
		t.Fatalf("cursor moved early to %q after item 2", v)
	}

	// Poll 3 skips items 1 and 2, fires item 3, and advances the cursor to p2.
	resetGate()
	f.clock.Advance(time.Minute)
	if got := <-gate.entered; got != "item-3" {
		t.Fatalf("poll 3 entered %q, want item-3", got)
	}
	waitFor(t, "poll 3 sleeping", func() bool { return f.clock.pending() >= 1 })
	release()
	f.waitRuns("feed", 3)
	waitFor(t, "runner idle after poll 3", func() bool { return f.svc.Runner().Running() == 0 })
	waitFor(t, "cursor persisted at p2", func() bool {
		v, ok, _ := f.db.PollCursor("feed", "${response.body.next_cursor}")
		return ok && v == "p2"
	})

	// Poll 4 fetches p2 (empty) and fires no extra runs.
	f.clock.Advance(time.Minute)
	waitFor(t, "poll 4 requested p2", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(requested) >= 4 && requested[3] == "p2"
	})
	if rs := f.runs("feed"); len(rs) != 3 {
		t.Fatalf("got %d runs, want 3 (items 1, 2, 3 each once)", len(rs))
	}
}

func TestPollCursorResponseOnlyChangingField(t *testing.T) {
	resetGate()
	var mu sync.Mutex
	var reqCount int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := r.URL.Query().Get("after")
		mu.Lock()
		reqCount++
		n := reqCount
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if cur == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": 1, "views": n},
					{"id": 2, "views": n},
					{"id": 3, "views": n},
				},
				"next_cursor": "p2",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}, "next_cursor": cur})
	}))
	defer ts.Close()

	wfYAML := fmt.Sprintf(`
name: Changing field feed
overlap: skip
on:
  poll:
    url: %s/feed.json?after=${cursor}
    every: 1m
    items: ${response.body.items}
    cursor:
      next: ${response.body.next_cursor}
steps:
  - name: hold
    block:
      label: "item-${trigger.item.id}"
`, ts.URL)

	f := newFixture(t, map[string]string{"changing.yaml": wfYAML})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	for i, want := range []string{"item-1", "item-2", "item-3"} {
		if i > 0 {
			resetGate()
			f.clock.Advance(time.Minute)
		}
		if got := <-gate.entered; got != want {
			t.Fatalf("poll %d entered %q, want %s", i+1, got, want)
		}
		waitFor(t, fmt.Sprintf("poll %d recorded", i+1), func() bool {
			return pollLastTime(f.svc, "changing").Equal(f.clock.Now()) && f.clock.pending() >= 1
		})
		release()
		f.waitRuns("changing", i+1)
		waitFor(t, "runner idle", func() bool { return f.svc.Runner().Running() == 0 })
	}

	waitFor(t, "cursor moved to p2", func() bool {
		v, ok, _ := f.db.PollCursor("changing", "${response.body.next_cursor}")
		return ok && v == "p2"
	})
	if rs := f.runs("changing"); len(rs) != 3 {
		t.Fatalf("got %d runs, want 3", len(rs))
	}
}

func TestPollCursorResponseOnlyIdenticalItems(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := r.URL.Query().Get("after")
		next := "1"
		switch cur {
		case "":
			next = "1"
		case "1":
			next = "2"
		case "2":
			next = "3"
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}, "next_cursor": cur})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items":       []map[string]any{{"type": "ping"}, {"type": "ping"}},
			"next_cursor": next,
		})
	}))
	defer ts.Close()

	wfYAML := fmt.Sprintf(`
name: Identical items
on:
  poll:
    url: %s/pings?after=${cursor}
    every: 1m
    items: ${response.body.items}
    cursor:
      next: ${response.body.next_cursor}
steps:
  - name: ok
    stop: "${trigger.item.type}"
`, ts.URL)

	f := newFixture(t, map[string]string{"pings.yaml": wfYAML})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	f.waitRuns("pings", 2)
	waitFor(t, "poll 1 recorded", func() bool {
		return pollLastTime(f.svc, "pings").Equal(f.clock.Now()) && f.clock.pending() >= 1
	})
	f.clock.Advance(time.Minute)
	f.waitRuns("pings", 4)
	waitFor(t, "poll 2 recorded", func() bool {
		return pollLastTime(f.svc, "pings").Equal(f.clock.Now()) && f.clock.pending() >= 1
	})
	f.clock.Advance(time.Minute)
	f.waitRuns("pings", 6)
}

func TestPollCursorResponseOnly250ItemsQueue(t *testing.T) {
	items := make([]map[string]any, 250)
	for i := range items {
		items[i] = map[string]any{"n": i + 1}
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := r.URL.Query().Get("after")
		w.Header().Set("Content-Type", "application/json")
		if cur == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "next_cursor": "done"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}, "next_cursor": cur})
	}))
	defer ts.Close()

	wfYAML := fmt.Sprintf(`
name: Big page
overlap: queue
on:
  poll:
    url: %s/big?after=${cursor}
    every: 1m
    items: ${response.body.items}
    cursor:
      next: ${response.body.next_cursor}
steps:
  - name: ok
    stop: "n"
`, ts.URL)

	f := newFixture(t, map[string]string{"big.yaml": wfYAML}).withQueue(100)
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	// Poll 1 fires up to 101 items (1 active + 100 queued); advance until cursor reaches "done".
	for step := 0; step < 5; step++ {
		waitFor(t, fmt.Sprintf("poll %d recorded", step+1), func() bool {
			return pollLastTime(f.svc, "big").Equal(f.clock.Now()) && f.clock.pending() >= 1
		})
		waitFor(t, "runner idle", func() bool { return f.svc.Runner().Running() == 0 })
		if v, ok, _ := f.db.PollCursor("big", "${response.body.next_cursor}"); ok && v == "done" {
			break
		}
		f.clock.Advance(time.Minute)
	}
	rs := f.waitRuns("big", 250)
	seen := make(map[int64]bool, 250)
	for _, r := range rs {
		m, _ := r.Payload.(map[string]any)
		it, _ := m["item"].(map[string]any)
		n, _ := it["n"].(int64)
		if n < 1 || n > 250 || seen[n] {
			t.Fatalf("unexpected or duplicate item n=%d (payload=%v)", n, r.Payload)
		}
		seen[n] = true
	}
}

func pollLastTime(svc *Service, slug string) time.Time {
	for _, l := range svc.Loaded() {
		if l.Workflow != nil && l.Workflow.Slug == slug {
			return l.Health.LastPoll
		}
	}
	return time.Time{}
}

func TestWebhookDedupeSkippedNotStored(t *testing.T) {
	resetGate()
	f := newFixture(t, map[string]string{
		"dedupe.yaml": `
name: Dedupe skip
overlap: skip
on:
  webhook:
    path: /hooks/dedupe-skip
    dedupe: ${trigger.headers['webhook-id']}
steps:
  - name: hold
    block:
      label: "${trigger.headers['webhook-id']}"
`,
	})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	post := func(id string) (int, Fired) {
		req := httptest.NewRequest(http.MethodPost, "/hooks/dedupe-skip", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Webhook-Id", id)
		rec := httptest.NewRecorder()
		f.svc.Hooks().ServeHTTP(rec, req)
		var out Fired
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return rec.Code, out
	}

	// evt-1 starts running and blocks on gate.
	code1, f1 := post("evt-1")
	if code1 != http.StatusAccepted || f1.Status != "running" || f1.Duplicate {
		t.Fatalf("evt-1: code=%d fired=%+v", code1, f1)
	}
	if got := <-gate.entered; got != "evt-1" {
		t.Fatalf("entered %q, want evt-1", got)
	}

	// While evt-1 is running, evt-2 is skipped; its dedupe key must NOT be stored.
	code2, f2 := post("evt-2")
	if code2 != http.StatusAccepted || f2.Status != "skipped" || f2.Duplicate {
		t.Fatalf("evt-2 while busy: code=%d fired=%+v", code2, f2)
	}

	// Finish evt-1.
	release()
	f.waitRuns("dedupe", 2) // run 1 (ok) + run 2 (skipped)
	waitFor(t, "runner idle", func() bool { return f.svc.Runner().Running() == 0 })

	// Retry evt-2: it must start a new run, not return the skipped run as duplicate.
	resetGate()
	code3, f3 := post("evt-2")
	if code3 != http.StatusAccepted || f3.Status != "running" || f3.Duplicate || f3.ID == f2.ID {
		t.Fatalf("evt-2 retry: code=%d fired=%+v (skipped run was %d)", code3, f3, f2.ID)
	}
	if got := <-gate.entered; got != "evt-2" {
		t.Fatalf("retry entered %q, want evt-2", got)
	}
	release()
	f.waitRuns("dedupe", 3)

	// A duplicate of evt-2 now that it ran returns the running/finished run as duplicate.
	code4, f4 := post("evt-2")
	if code4 != http.StatusAccepted || !f4.Duplicate || f4.ID != f3.ID {
		t.Fatalf("evt-2 duplicate after run: code=%d fired=%+v (want id=%d duplicate=true)", code4, f4, f3.ID)
	}
}

func TestWebhookCredentialHeadersMaskedInHistory(t *testing.T) {
	f := newFixture(t, map[string]string{
		"cred.yaml": `
name: Credential headers
on:
  webhook:
    path: /hooks/cred
steps:
  - name: check
    if: ${trigger.headers['x-api-key'] == 'key-98765'}
    stop: saw key
`,
	})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	req := httptest.NewRequest(http.MethodPost, "/hooks/cred", strings.NewReader(`{"ok":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "key-98765")
	req.Header.Set("X-Auth-Token", "auth-tok-1")
	req.Header.Set("X-Amz-Security-Token", "amz-tok-2")
	req.Header.Set("X-Csrf-Token", "csrf-tok-3")
	req.Header.Set("Stripe-Signature", "sig-val-4")
	req.Header.Set("X-Custom-Secret", "sec-val-5")
	req.Header.Set("X-Gitlab-Token", "gl-tok-6")
	req.Header.Set("X-Idempotency-Key", "idem-7")
	req.Header.Set("Authorization", "Bearer dropped-auth")
	rec := httptest.NewRecorder()
	f.svc.Hooks().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var fired Fired
	if err := json.NewDecoder(rec.Body).Decode(&fired); err != nil {
		t.Fatalf("decode: %v", err)
	}
	f.waitRuns("cred", 1)

	run, err := f.db.Get(fired.ID)
	if err != nil {
		t.Fatalf("db.Get: %v", err)
	}
	if len(run.Steps) != 1 || run.Steps[0].Status != "ok" {
		t.Fatalf("step did not see runtime x-api-key: steps=%+v", run.Steps)
	}

	payloadMap, ok := run.Payload.(map[string]any)
	if !ok {
		t.Fatalf("payload is %T, want map", run.Payload)
	}
	hdrs, ok := payloadMap["headers"].(map[string]any)
	if !ok {
		t.Fatalf("payload.headers is %T, want map", payloadMap["headers"])
	}
	const wantMask = "•••• (not stored)"
	for _, name := range []string{
		"x-api-key",
		"x-auth-token",
		"x-amz-security-token",
		"x-csrf-token",
		"stripe-signature",
		"x-custom-secret",
		"x-gitlab-token",
	} {
		if got := hdrs[name]; got != wantMask {
			t.Errorf("stored header %q = %q, want %q", name, got, wantMask)
		}
	}
	if got := hdrs["x-idempotency-key"]; got != "idem-7" {
		t.Errorf("stored header x-idempotency-key = %q, want idem-7", got)
	}
	if _, exists := hdrs["authorization"]; exists {
		t.Errorf("stored header authorization should be dropped, got %q", hdrs["authorization"])
	}

	raw, _ := json.Marshal(run.Payload)
	for _, leaked := range []string{"key-98765", "auth-tok-1", "amz-tok-2", "csrf-tok-3", "sig-val-4", "sec-val-5", "gl-tok-6", "dropped-auth"} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("stored payload leaked %q: %s", leaked, raw)
		}
	}
}

func TestWebhookMaskedHeadersAndQueryRedactedInRunAndPatterns(t *testing.T) {
	f := newFixture(t, map[string]string{
		"cred2.yaml": `
name: Credential headers and query
on:
  webhook:
    path: /hooks/cred2
steps:
  - name: use
    if: ${trigger.headers['x-api-key'].startsWith('key-') && size(trigger.headers['x-api-key']) == 9 && trigger.query.token.startsWith('qtok-') && size(trigger.query.token) == 11}
    stop: "used ${trigger.headers['x-api-key']} and ${trigger.query.token}"
`,
	})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	target := "/hooks/cred2?token=qtok-123456&access_token=qacc-123456&api_key=qapi-123456&apikey=qapikey-12345&secret=qsec-123456&signature=qsig-123456&sig=qshort-12345&page=2"
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"ok":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "key-98765")
	req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef1234")
	req.Header.Set("Authorization-X", "authx-secret-val")
	req.Header.Set("My-Api-Key", "my-apikey-val1")
	req.Header.Set("X-Apikey", "x-apikey-val2")
	rec := httptest.NewRecorder()
	f.svc.Hooks().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var fired Fired
	if err := json.NewDecoder(rec.Body).Decode(&fired); err != nil {
		t.Fatalf("decode: %v", err)
	}
	f.waitRuns("cred2", 1)

	run, err := f.db.Get(fired.ID)
	if err != nil {
		t.Fatalf("db.Get: %v", err)
	}
	if len(run.Steps) != 1 || run.Steps[0].Status != "ok" {
		t.Fatalf("step did not see runtime header+query: steps=%+v", run.Steps)
	}

	payloadMap := run.Payload.(map[string]any)
	hdrs := payloadMap["headers"].(map[string]any)
	query := payloadMap["query"].(map[string]any)
	const wantMask = "•••• (not stored)"
	for _, name := range []string{"x-api-key", "x-hub-signature-256", "authorization-x", "my-api-key", "x-apikey"} {
		if got := hdrs[name]; got != wantMask {
			t.Errorf("stored header %q = %q, want %q", name, got, wantMask)
		}
	}
	for _, name := range []string{"token", "access_token", "api_key", "apikey", "secret", "signature", "sig"} {
		if got := query[name]; got != wantMask {
			t.Errorf("stored query %q = %q, want %q", name, got, wantMask)
		}
	}
	if got := query["page"]; got != "2" {
		t.Errorf("stored query page = %q, want 2", got)
	}

	// Masked values must appear nowhere in the entire stored run (payload, step input, output, error).
	wholeRun, _ := json.Marshal(run)
	for _, leaked := range []string{
		"key-98765", "sha256=deadbeef1234", "authx-secret-val", "my-apikey-val1", "x-apikey-val2",
		"qtok-123456", "qacc-123456", "qapi-123456", "qapikey-12345", "qsec-123456", "qsig-123456", "qshort-12345",
	} {
		if strings.Contains(string(wholeRun), leaked) {
			t.Errorf("stored run leaked %q: %s", leaked, wholeRun)
		}
	}
}

func TestWebhookMaskedValueRedactedInLogsAndNotification(t *testing.T) {
	gotNotify := make(chan string, 1)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		select {
		case gotNotify <- string(b):
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	// A closed server gives a deterministic dial error whose message includes the URL (and query key).
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	sec := secrets.Map{"notify_sig": "whsec_dGVzdC1zaWduaW5nLWtleS0zMi1ieXRlcw=="}
	cfg := config.Config{
		Notifications: []config.Notification{{
			URL:       sink.URL,
			SecretRef: "notify_sig",
			Events:    []string{"run.failed"},
		}},
	}
	base, err := notify.With(context.Background(), cfg, sec)
	if err != nil {
		t.Fatalf("notify.With: %v", err)
	}

	wfYAML := fmt.Sprintf(`
name: Boom hook
on:
  webhook:
    path: /hooks/boom
steps:
  - name: boom
    http:
      url: "%s/x?k=${trigger.headers['x-api-key']}"
`, deadURL)
	f := newFixture(t, map[string]string{"hk.yaml": wfYAML})
	f.svc = New(Options{
		Dir:       filepath.Join(f.dir, "workflows"),
		DB:        f.db,
		MCP:       mcp.NewManager(nil, sec),
		Log:       NewLogger(f.log, secrets.NewRedactor(sec)),
		Secrets:   sec,
		Clock:     f.clock,
		ScanEvery: time.Hour,
		Base:      base,
	})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	req := httptest.NewRequest(http.MethodPost, "/hooks/boom", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "key-98765XYZ")
	rec := httptest.NewRecorder()
	f.svc.Hooks().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	f.waitRuns("hk", 1)

	var body string
	select {
	case body = <-gotNotify:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for run.failed notification")
	}
	// The notification is sent before the runner logs the run's last line.
	waitFor(t, "the finished log line", func() bool { return strings.Contains(f.log.String(), "event=finished") })

	if strings.Contains(f.log.String(), "key-98765XYZ") {
		t.Errorf("serve log leaked masked header value:\n%s", f.log.String())
	}
	if !strings.Contains(f.log.String(), "•••• (not stored)") {
		t.Errorf("serve log missing placeholder:\n%s", f.log.String())
	}
	if strings.Contains(body, "key-98765XYZ") {
		t.Errorf("notification body leaked masked header value:\n%s", body)
	}
	if !strings.Contains(body, "•••• (not stored)") {
		t.Errorf("notification body missing placeholder:\n%s", body)
	}
}

func TestWebhookMaskedHeaderDoesNotBlankUnrelatedPayload(t *testing.T) {
	f := newFixture(t, map[string]string{
		"app.yaml": `
name: Unrelated payload
on:
  webhook:
    path: /hooks/app
steps:
  - name: ok
    stop: done
`,
	})
	f.svc.Start()
	defer f.svc.Stop(time.Second)

	req := httptest.NewRequest(http.MethodPost, "/hooks/app", strings.NewReader(`{"a":"application form"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "application")
	rec := httptest.NewRecorder()
	f.svc.Hooks().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var fired Fired
	if err := json.NewDecoder(rec.Body).Decode(&fired); err != nil {
		t.Fatalf("decode: %v", err)
	}
	f.waitRuns("app", 1)

	run, err := f.db.Get(fired.ID)
	if err != nil {
		t.Fatalf("db.Get: %v", err)
	}
	p := run.Payload.(map[string]any)
	hdrs := p["headers"].(map[string]any)
	bodyMap := p["body"].(map[string]any)
	if hdrs["x-api-key"] != "•••• (not stored)" {
		t.Errorf("x-api-key = %q, want masked", hdrs["x-api-key"])
	}
	if hdrs["content-type"] != "application/json" {
		t.Errorf("content-type = %q, want application/json", hdrs["content-type"])
	}
	if bodyMap["a"] != "application form" {
		t.Errorf("body.a = %q, want application form", bodyMap["a"])
	}
	if p["raw_body"] != `{"a":"application form"}` {
		t.Errorf("raw_body = %q, want untouched JSON", p["raw_body"])
	}
}
