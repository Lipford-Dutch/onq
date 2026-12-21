package cli

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

// TestRemoteReadTokenStartsNoServers checks that `mcp list <server>` and
// `validate --online` with a read token are refused, and say why.
func TestRemoteReadTokenStartsNoServers(t *testing.T) {
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	os.MkdirAll(wfDir, 0o755)
	wf := "name: Hi\non:\n  webhook:\n    path: /hooks/hi\nsteps:\n  - name: say\n    command:\n      argv: [echo, hi]\n"
	if err := os.WriteFile(filepath.Join(wfDir, "hi.yaml"), []byte(wf), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db, Secrets: secrets.Map{}})
	svc.Start()
	defer svc.Stop(2 * time.Second)
	live, err := tokens.OpenLive(filepath.Join(dir, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var reader string
	if _, err := live.Update(func(s *tokens.Set) error {
		_, reader, err = s.Add(tokens.CreateOptions{Name: "rd", Scopes: []tokens.Scope{tokens.ScopeRead}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(api.New(api.Options{
		DB: db, Service: svc, Files: wfiles.New(wfiles.Options{Dir: wfDir}),
		MCPServers: map[string]config.MCPServer{"fs": {Command: []string{"true"}}},
		Tokens:     live, Auth: &tokens.Authenticator{Live: live},
	}))
	defer ts.Close()
	run := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := Run(append([]string{"--url", ts.URL}, args...), Env{Stdout: &out, Stderr: &errb, Getenv: func(k string) string {
			switch k {
			case "ONQ_TOKEN":
				return reader
			case "XDG_CONFIG_HOME", "HOME":
				return dir
			}
			return ""
		}})
		return code, out.String() + errb.String()
	}
	for _, c := range []struct {
		args []string
		why  string
	}{
		{[]string{"mcp", "list", "fs"}, api.WhyToolsNeedRun},
		{[]string{"validate", "hi", "--online"}, api.WhyOnlineNeedRun},
	} {
		code, got := run(c.args...)
		if code == 0 || !strings.Contains(got, c.why) || !strings.Contains(got, `"run"`) {
			t.Errorf("%v with a read token: exit %d, %s", c.args, code, got)
		}
	}
	if code, got := run("validate", "hi"); code != 0 {
		t.Errorf("validate offline with a read token: exit %d, %s", code, got)
	}
}
