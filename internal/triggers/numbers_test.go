package triggers

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/store"
)

// A webhook's JSON body keeps the digits of a whole number, however it is
// written, in the text a step gets and in the stored run.
func TestWebhookBodyNumbers(t *testing.T) {
	f := newFixture(t, map[string]string{"id.yaml": `
name: ID
on: {webhook: {path: /hooks/id}}
steps:
  - name: say
    command: {argv: [echo, "ID ${trigger.body.list[0].id}."]}
`})
	f.svc.Start()
	defer f.svc.Stop(time.Second)
	raw, err := sql.Open("sqlite", filepath.Join(f.dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	n := 0
	for in, want := range map[string]string{
		"9007199254740993":        "9007199254740993",
		"-9007199254740993":       "-9007199254740993",
		"9007199254740993.0":      "9007199254740993",
		"9.007199254740993e15":    "9007199254740993",
		"1000000000000000128.0":   "1000000000000000128",
		"1.000000000000000128e18": "1000000000000000128",
		"-9223372036854775808.0":  "-9223372036854775808",
		"3.0":                     "3",
	} {
		r := httptest.NewRequest("POST", "/hooks/id", strings.NewReader(`{"list":[{"id":`+in+`}]}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.svc.Hooks().ServeHTTP(w, r)
		if w.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s", in, w.Code, w.Body)
		}
		n++
		f.waitRuns("id", n)
		var payload, input, output string
		if err := raw.QueryRow("SELECT r.payload, s.input, s.output FROM runs r JOIN step_results s ON s.run_id = r.id ORDER BY r.id DESC LIMIT 1").Scan(&payload, &input, &output); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(payload, `{"id":`+want+`}`) || !strings.Contains(input, "ID "+want+".") || !strings.Contains(output, "ID "+want+".") {
			t.Errorf("%s: payload %s, input %s, output %s; want %s", in, payload, input, output, want)
		}
	}
}

// A polled item keeps the digits of a large id, so it is new next to the id
// that a float64 would round it to.
func TestPollItemNumbers(t *testing.T) {
	for _, in := range []string{"9007199254740993", "9007199254740993.0", "9.007199254740993e15"} {
		t.Run(in, func(t *testing.T) {
			src := &feed{}
			setIDs := func(ids ...string) {
				src.mu.Lock()
				defer src.mu.Unlock()
				src.items = nil
				for _, id := range ids {
					src.items = append(src.items, map[string]any{"id": json.RawMessage(id)})
				}
			}
			srv := httptest.NewServer(src)
			defer srv.Close()
			setIDs("9007199254740992")
			f := newFixture(t, map[string]string{"feed.yaml": strings.Replace(fmt.Sprintf(polled, srv.URL), `"${trigger.item.id}"`, `"ID ${trigger.item.id}."`, 1)})
			f.svc.Start()
			defer f.svc.Stop(time.Second)
			waitFor(t, "the first poll", func() bool { return src.hits.Load() == 1 && f.clock.pending() == 1 })
			setIDs("9007199254740992", in)
			f.clock.Advance(10 * time.Second)
			run, err := f.db.Get(f.waitRuns("feed", 1)[0].ID)
			if err != nil || run.Status != out.OK || len(run.Steps) != 1 {
				t.Fatalf("run %+v, %v", run, err)
			}
			if got := run.Payload.(map[string]any)["item"].(map[string]any)["id"]; got != int64(9007199254740993) {
				t.Errorf("trigger.item.id is %T %v", got, got)
			}
			if got := run.Steps[0].Output.(map[string]any)["stdout"]; strings.TrimSpace(fmt.Sprint(got)) != "ID 9007199254740993." {
				t.Errorf("the step printed %q", got)
			}
		})
	}
}
