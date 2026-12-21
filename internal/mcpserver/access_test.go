package mcpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

// TestAllowListOverHTTP checks that a token limited to workflow a gets its
// runs on the first page of list_runs when b ran more recently, and that a
// run of b is not found, in the words used for a run that does not exist.
func TestAllowListOverHTTP(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "workflows"), 0o755)
	db, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	add := func(wf string) int64 {
		id, err := db.Recorder(nil, store.Meta{Trigger: "api"}).Skipped(wf, map[string]any{}, time.Now(), "test")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := add("a")
	var hidden int64
	for range 25 {
		hidden = add("b")
	}
	last := add("a")
	db.Close()

	b := NewFolderBackend(FolderOptions{DataDir: data})
	live, err := tokens.OpenLive(filepath.Join(data, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var plain string
	if _, err := live.Update(func(s *tokens.Set) error {
		_, plain, err = s.Add(tokens.CreateOptions{Name: "rda", Scopes: []tokens.Scope{tokens.ScopeRun}, Workflows: []string{"a"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(NewHTTPHandler(b, HTTPOptions{Auth: &tokens.Authenticator{Live: live}}))
	defer ts.Close()
	call := func(name string, args map[string]any) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		req, _ := http.NewRequest("POST", ts.URL, strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+plain)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return string(out)
	}

	got := call("list_runs", map[string]any{"limit": 20})
	if !strings.Contains(got, fmt.Sprintf(`\"id\":%d`, first)) || !strings.Contains(got, fmt.Sprintf(`\"id\":%d`, last)) || strings.Contains(got, `\"workflow\":\"b\"`) {
		t.Fatalf("list_runs for an a-only token: %s", got)
	}

	for _, tool := range []string{"read_run", "rerun", "cancel_run"} {
		h := strings.ReplaceAll(call(tool, map[string]any{"id": hidden}), fmt.Sprint(hidden), "ID")
		a := strings.ReplaceAll(call(tool, map[string]any{"id": 999999}), "999999", "ID")
		if h != a || !strings.Contains(h, "no run ID") || strings.Contains(h, `\"b\"`) {
			t.Errorf("%s: hidden %s, absent %s", tool, h, a)
		}
	}
}
