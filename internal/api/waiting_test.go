package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/store/storetest"
)

// A rerun that has not started yet is not resumed over REST, not even from
// its first step by name; all runs it from the beginning.
func TestRerunNotStartedAPI(t *testing.T) {
	env := newTestEnv(t)
	if err := os.WriteFile(filepath.Join(env.dir, "workflows", "send.yaml"), []byte(storetest.Send), 0o600); err != nil {
		t.Fatal(err)
	}
	env.svc.Scan()
	path := fmt.Sprintf("/api/v1/runs/%d/rerun", storetest.WaitingSend(t, env.db, "send"))
	for _, body := range []string{`{}`, `{"from_step":"send"}`} {
		w := env.do("POST", path, env.adminToken, body, nil)
		var problem struct{ Detail string }
		if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
			t.Fatal(err)
		}
		if w.Code != 422 || problem.Detail != storetest.NotStarted+"all: true re-runs every step" {
			t.Errorf("rerun %s: %d %s", body, w.Code, w.Body)
		}
	}
	if n := storetest.Count(t, env.db); n != "1 runs" {
		t.Errorf("%s after the refusals", n)
	}
	if w := env.do("POST", path, env.adminToken, `{"all":true,"wait":true}`, nil); w.Code != 200 {
		t.Errorf("rerun all: %d %s", w.Code, w.Body)
	}
}
