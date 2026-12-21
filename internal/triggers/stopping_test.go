package triggers_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/triggers"
)

// TestWebhookWhileStoppingIs503 checks that a webhook arriving after serve
// began stopping is told to try again (503 with Retry-After), not that no
// workflow listens on its path (404), which a sender may take as final.
func TestWebhookWhileStoppingIs503(t *testing.T) {
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	os.MkdirAll(wfDir, 0o755)
	os.WriteFile(filepath.Join(wfDir, "a.yaml"), []byte("name: A\non:\n  webhook: {path: /hooks/a}\nsteps:\n  - name: s\n    stop: ok\n"), 0o644)
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db})
	svc.Start()
	post := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		svc.Hooks().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
		return rec
	}
	if rec := post("/hooks/nothing"); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown path while running: %d", rec.Code)
	}
	svc.Stop(time.Second)
	rec := post("/hooks/a")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "stopping") {
		t.Fatalf("a webhook while stopping: %d Retry-After %q %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
}
