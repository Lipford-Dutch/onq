package triggers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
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

	release()
	f.waitRuns("bp", 1)

	// Next poll resumes from after=10 and fires item 11 ("b").
	f.clock.Advance(time.Minute)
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
