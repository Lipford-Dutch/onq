package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/notify"
)

func TestRunLifecycle(t *testing.T) {
	skipWithoutShell(t)
	dir := dataDir(t)
	events := make(chan notify.Event, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event notify.Event
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
			t.Error(err)
		}
		events <- event
	}))
	defer srv.Close()
	cfg := "notifications:\n  - url: " + srv.URL + "\n    secret_ref: signing\n    events: [run.started, run.failed, run.succeeded]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"ONQ_SECRET_SIGNING": whsec, "ONQ_SECRET_API_TOKEN": "sample-value"}
	for _, tc := range []struct {
		slug, event string
		code        int
	}{{"command-fails", "run.failed", exit.RunFailed}, {"secret-echo", "run.succeeded", exit.OK}} {
		code, _, stderr := runEnv(t, env, "--data", dir, "run", tc.slug)
		if code != tc.code {
			t.Fatalf("%d: %s", code, stderr)
		}
		if len(events) != 2 {
			t.Fatalf("got %d events", len(events))
		}
		a, b := <-events, <-events
		if b.Type == "run.started" {
			a, b = b, a
		}
		if a.Type != "run.started" || a.RunID == 0 || a.RunID != b.RunID || a.Finished != nil || b.Finished == nil || b.Type != tc.event || b.Workflow != tc.slug || b.Started.IsZero() {
			t.Fatalf("%+v %+v", a, b)
		}
		if tc.code == exit.RunFailed && (b.FailedStep == "" || b.Error == "") {
			t.Fatalf("missing failure details: %+v", b)
		}
	}
}
