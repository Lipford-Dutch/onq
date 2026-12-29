package triggers

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
