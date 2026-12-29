package cli

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
)

func TestRemoteCLIAndTokensCommands(t *testing.T) {
	srvDir := t.TempDir()
	wfDir := filepath.Join(srvDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secretVal := "remote-cli-secret-7733"
	wfYAML := `name: Remote Hello
on:
  webhook:
    path: /hooks/rhello
steps:
  - name: say
    command:
      argv: [echo, "val=${secrets.my_secret}"]
`
	if err := os.WriteFile(filepath.Join(wfDir, "rhello.yaml"), []byte(wfYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(srvDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sec := secrets.Map{"my_secret": secretVal}
	svc := triggers.New(triggers.Options{Dir: wfDir, DB: db, Secrets: sec})
	svc.Start()
	defer svc.Stop(2 * time.Second)
	files := wfiles.New(wfiles.Options{
		Dir:     wfDir,
		Secrets: func() (secrets.Store, error) { return sec, nil },
	})
	tokLive, err := tokens.OpenLive(filepath.Join(srvDir, tokens.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var adminPlain string
	_, err = tokLive.Update(func(s *tokens.Set) error {
		_, adminPlain, err = s.Add(tokens.CreateOptions{Name: "cli-admin", Scopes: []tokens.Scope{tokens.ScopeAdmin}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	apiH := api.New(api.Options{
		Version:    "0.3.0-test",
		DB:         db,
		Service:    svc,
		Files:      files,
		MCPServers: map[string]config.MCPServer{},
		Agents:     map[string]config.Agent{"a1": {URL: "http://127.0.0.1:11434/v1", Model: "llama3.2"}},
		Tokens:     tokLive,
		Auth:       &tokens.Authenticator{Live: tokLive},
	})
	ts := httptest.NewServer(apiH)
	defer ts.Close()

	// Write profile config (mode 0600)
	cfgHome := t.TempDir()
	profDir := filepath.Join(cfgHome, "onq")
	os.MkdirAll(profDir, 0o700)
	profFile := filepath.Join(profDir, "config.yaml")
	profYAML := "default_profile: prod\nprofiles:\n  prod:\n    url: " + ts.URL + "\n    token_env: MY_ONQ_TOK\n"
	os.WriteFile(profFile, []byte(profYAML), 0o600)

	runCLI := func(args ...string) (int, string, string) {
		var outBuf, errBuf bytes.Buffer
		env := Env{
			Stdout: &outBuf,
			Stderr: &errBuf,
			Getenv: func(k string) string {
				switch k {
				case "XDG_CONFIG_HOME":
					return cfgHome
				case "MY_ONQ_TOK":
					return adminPlain
				}
				return ""
			},
		}
		code := Run(args, env)
		return code, outBuf.String(), errBuf.String()
	}

	// list via --profile
	code, outStr, errStr := runCLI("--profile", "prod", "list", "--json")
	if code != exit.OK || !strings.Contains(outStr, `"rhello"`) {
		t.Fatalf("remote list: code=%d out=%s err=%s", code, outStr, errStr)
	}

	// secrets list: names only, zero values
	code, outStr, errStr = runCLI("--profile", "prod", "secrets", "list")
	if code != exit.OK || strings.TrimSpace(outStr) != "my_secret" {
		t.Fatalf("remote secrets list: code=%d out=%q err=%s", code, outStr, errStr)
	}
	if strings.Contains(outStr, secretVal) {
		t.Fatal("secret value leaked in remote secrets list")
	}

	// agents list & mcp list
	if code, outStr, errStr = runCLI("--profile", "prod", "agents", "list", "--json"); code != exit.OK || !strings.Contains(outStr, `"a1"`) {
		t.Fatalf("remote agents list: code=%d out=%s err=%s", code, outStr, errStr)
	}
	if code, outStr, errStr = runCLI("--profile", "prod", "mcp", "list", "--json"); code != exit.OK {
		t.Fatalf("remote mcp list: code=%d out=%s err=%s", code, outStr, errStr)
	}

	// run, runs, show, logs (verify secret redacted)
	code, outStr, errStr = runCLI("--profile", "prod", "run", "rhello", "--json")
	if code != exit.OK || strings.Contains(outStr, secretVal) {
		t.Fatalf("remote run: code=%d out=%s err=%s", code, outStr, errStr)
	}
	var runResp struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal([]byte(outStr), &runResp)
	if runResp.ID <= 0 {
		t.Fatalf("expected id > 0, got %s", outStr)
	}

	if code, outStr, errStr = runCLI("--profile", "prod", "runs", "--json"); code != exit.OK || !strings.Contains(outStr, `"rhello"`) {
		t.Fatalf("remote runs: code=%d out=%s err=%s", code, outStr, errStr)
	}
	if code, outStr, errStr = runCLI("--profile", "prod", "show", "1", "--json"); code != exit.OK || strings.Contains(outStr, secretVal) {
		t.Fatalf("remote show: code=%d out=%s err=%s", code, outStr, errStr)
	}
	if code, outStr, errStr = runCLI("--profile", "prod", "logs", "--json"); code != exit.OK || !strings.Contains(outStr, `"run.finished"`) || strings.Contains(outStr, secretVal) {
		t.Fatalf("remote logs: code=%d out=%s err=%s", code, outStr, errStr)
	}

	// pause & resume
	if code, _, errStr = runCLI("--profile", "prod", "pause", "rhello"); code != exit.OK {
		t.Fatalf("remote pause: code=%d err=%s", code, errStr)
	}
	if code, _, errStr = runCLI("--profile", "prod", "resume", "rhello"); code != exit.OK {
		t.Fatalf("remote resume: code=%d err=%s", code, errStr)
	}

	// pull & push
	localCopy := filepath.Join(t.TempDir(), "pulled.yaml")
	// A remote secret alone cannot satisfy local validation.
	localEnv := map[string]string{"XDG_CONFIG_HOME": cfgHome, "MY_ONQ_TOK": adminPlain, "ONQ_DATA": t.TempDir()}
	pull := []string{"--profile", "prod", "pull", "rhello", "--out", localCopy, "--json"}
	code, _, errStr = runEnv(t, localEnv, pull...)
	var problem cliErrorJSON
	if code != exit.Invalid || json.Unmarshal([]byte(errStr), &problem) != nil ||
		problem.Code != "VALIDATION_FAILED" || !strings.Contains(problem.Detail, "secret \"my_secret\" is not defined") {
		t.Fatalf("missing local secret: code=%d err=%s", code, errStr)
	}
	localEnv["ONQ_SECRET_MY_SECRET"] = "local-test-value"
	if code, _, errStr = runEnv(t, localEnv, pull...); code != exit.OK {
		t.Fatalf("remote pull: code=%d err=%s", code, errStr)
	}
	if code, _, errStr = runCLI("--profile", "prod", "push", localCopy, "--slug", "rhello-copy"); code != exit.OK {
		t.Fatalf("remote push: code=%d err=%s", code, errStr)
	}

	// tokens create, list, revoke remotely
	code, outStr, errStr = runCLI("--profile", "prod", "tokens", "create", "ci-runner", "--scopes", "read,run", "--json")
	if code != exit.OK || !strings.Contains(outStr, "onq_tk_") {
		t.Fatalf("remote tokens create: code=%d out=%s err=%s", code, outStr, errStr)
	}
	if code, outStr, errStr = runCLI("--profile", "prod", "tokens", "list", "--json"); code != exit.OK || !strings.Contains(outStr, `"ci-runner"`) {
		t.Fatalf("remote tokens list: code=%d out=%s err=%s", code, outStr, errStr)
	}
	if code, _, errStr = runCLI("--profile", "prod", "tokens", "revoke", "ci-runner"); code != exit.OK {
		t.Fatalf("remote tokens revoke: code=%d err=%s", code, errStr)
	}
}
