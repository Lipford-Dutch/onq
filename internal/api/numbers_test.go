package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/store"
)

const idWF = `name: ID
on:
  webhook:
    path: /hooks/id
steps:
  - name: say
    command:
      argv: [echo, "ID ${trigger.body.id}"]
`

func addWorkflow(t *testing.T, env *testEnv, slug, text string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"slug": slug, "text": text})
	if w := env.do("POST", "/api/v1/workflows", env.adminToken, string(body), nil); w.Code/100 != 2 {
		t.Fatalf("adding %s: %d %s", slug, w.Code, w.Body)
	}
}

// A whole number past 2^53 in a payload reaches the workflow, the answer
// and the run history digit for digit.
func TestPayloadKeepsWholeNumbersExact(t *testing.T) {
	const big = "9007199254740993"
	env := newTestEnv(t)
	addWorkflow(t, env, "id", idWF)
	for _, path := range []string{"/api/v1/workflows/id/run", "/api/v1/workflows/id/dry-run", "/api/v1/runs/1/rerun"} {
		w := env.do("POST", path, env.adminToken, `{"payload":{"body":{"id":`+big+`}},"wait":true}`, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ID "+big) || !strings.Contains(w.Body.String(), `"id":`+big) {
			t.Errorf("%s answers %d without the exact number: %s", path, w.Code, w.Body)
		}
	}
	for _, id := range []string{"1", "2"} {
		w := env.do("GET", "/api/v1/runs/"+id, env.adminToken, "", nil)
		if !strings.Contains(w.Body.String(), `"payload":{"body":{"id":`+big+`}}`) || !strings.Contains(w.Body.String(), "ID "+big) {
			t.Errorf("run %s in history: %s", id, w.Body)
		}
	}
}

// What a run's payload accepted and how it read before is unchanged: 3.0 and
// 1e2 are whole numbers, null and nothing are {}, and a second value or a
// number no float64 holds is refused.
func TestPayloadForms(t *testing.T) {
	env := newTestEnv(t)
	addWorkflow(t, env, "id", strings.Replace(idWF, "${trigger.body.id}", "${trigger.body.id + 1}", 1))
	const run = "/api/v1/workflows/id/run"
	for id, want := range map[string]string{"3.0": "ID 4", "1e2": "ID 101", "-7": "ID -6",
		"9007199254740993.0": "ID 9007199254740994", "9.007199254740993e15": "ID 9007199254740994"} {
		w := env.do("POST", run, env.adminToken, `{"payload":{"body":{"id":`+id+`}},"wait":true}`, nil)
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("id %s: no %q in %s", id, want, w.Body)
		}
	}
	for _, body := range []string{"", "{}", `{"payload":null}`} {
		w := env.do("POST", "/api/v1/workflows/id/dry-run", env.adminToken, body, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"payload":{}`) {
			t.Errorf("body %q answers %d: %s", body, w.Code, w.Body)
		}
	}
	for _, body := range []string{`{"payload":{}} {}`, `{"payload":{}}}`, `{"payload":{"n":1e400}}`} {
		if w := env.do("POST", run, env.adminToken, body, nil); w.Code != http.StatusBadRequest {
			t.Errorf("body %q answers %d, want 400: %s", body, w.Code, w.Body)
		}
	}
}

// A new payload for a rerun is as exact, however the number is written.
func TestRerunPayloadKeepsWholeNumbersExact(t *testing.T) {
	env := newTestEnv(t)
	addWorkflow(t, env, "id", idWF)
	raw, err := sql.Open("sqlite", filepath.Join(env.dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if w := env.do("POST", "/api/v1/workflows/id/run", env.adminToken, `{"payload":{"body":{"id":1}},"wait":true}`, nil); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for id, want := range map[string]string{
		"9007199254740993":        "9007199254740993",
		"-9007199254740993":       "-9007199254740993",
		"9007199254740993.0":      "9007199254740993",
		"9.007199254740993e15":    "9007199254740993",
		"1000000000000000128.0":   "1000000000000000128",
		"1.000000000000000128e18": "1000000000000000128",
		"-9223372036854775808.0":  "-9223372036854775808",
	} {
		w := env.do("POST", "/api/v1/runs/1/rerun", env.adminToken, `{"all":true,"payload":{"body":{"nested":[{"n":`+id+`}],"id":`+id+`}},"wait":true}`, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ID "+want) || !strings.Contains(w.Body.String(), `"n":`+want+`}`) {
			t.Errorf("%s: %d without the exact number: %s", id, w.Code, w.Body)
		}
		var stored string
		if err := raw.QueryRow("SELECT payload FROM runs ORDER BY id DESC LIMIT 1").Scan(&stored); err != nil || !strings.Contains(stored, `"n":`+want+`}`) {
			t.Errorf("%s is stored as %s (%v)", id, stored, err)
		}
	}
}
