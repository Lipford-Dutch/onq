package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/tokens"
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
	servers := map[string]config.MCPServer{"fs": {Command: []string{"true"}}}
	baseURL, reader, stop := startScopedAPIServer(t, dir, secrets.Map{}, servers, nil, tokens.CreateOptions{Name: "rd", Scopes: []tokens.Scope{tokens.ScopeRead}})
	defer stop()
	run := func(args ...string) (int, string) {
		env := map[string]string{"ONQ_TOKEN": reader, "XDG_CONFIG_HOME": dir, "HOME": dir}
		code, stdout, stderr := runEnv(t, env, append([]string{"--url", baseURL}, args...)...)
		return code, stdout + stderr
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
