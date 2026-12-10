package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	cases := []struct {
		name, body string
		wantErr    string
	}{
		{"missing", "", ""},
		{"empty", "# nothing yet\n", ""},
		{"empty map", "{}\n", ""},
		{"unknown key", "listn: :8080\n", "listn"},
		{"serve keys", "listen: 0.0.0.0:9000\nmax_runs: 2\nshutdown_grace: 1m\n", ""},
		{"bad max_runs", "max_runs: -1\n", "max_runs"},
		{"bad max_queue", "max_queue: -1\n", "max_queue"},
		{"bad grace", "shutdown_grace: soon\n", "shutdown_grace"},
		{"retention", "retention:\n  max_age: 30d\n  max_runs_per_workflow: 500\n", ""},
		{"retention hours", "retention: {max_age: 12h}\n", ""},
		{"bad retention age", "retention: {max_age: 1 month}\n", "retention.max_age"},
		{"retention age zero", "retention: {max_age: 0d}\n", "retention.max_age"},
		{"retention age negative", "retention: {max_age: -1h}\n", "retention.max_age"},
		{"bad retention runs", "retention: {max_runs_per_workflow: -1}\n", "retention.max_runs_per_workflow"},
		{"unknown retention key", "retention: {max_days: 3}\n", "max_days"},
		{"docs_url https", "docs_url: https://docs.example.com/onq/\n", ""},
		{"docs_url http", "docs_url: http://localhost:8000/\n", ""},
		{"bad docs_url scheme", "docs_url: javascript:alert(1)\n", "docs_url"},
		{"bad docs_url relative", "docs_url: /docs/\n", "docs_url"},
		{"bad docs_url host", "docs_url: https://\n", "docs_url"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.name != "missing" {
				if err := os.WriteFile(filepath.Join(dir, FileName), []byte(c.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := Load(dir)
			if c.wantErr == "" && err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Fatalf("error %v, want one naming %q", err, c.wantErr)
			}
		})
	}
}

func TestServeDefaults(t *testing.T) {
	var c Config
	if c.TrustProxy {
		t.Error("trust_proxy is on by default")
	}
	if c.Retention.On() || c.Retention.Age() != 0 {
		t.Error("retention is on by default")
	}
	if c.ListenAddr() != DefaultListen || c.Runs() != DefaultMaxRuns || c.Queue() != DefaultMaxQueue || c.Grace() != DefaultShutdownGrace || c.Docs() != DefaultDocsURL {
		t.Errorf("defaults %q %d %s %q", c.ListenAddr(), c.Runs(), c.Grace(), c.Docs())
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, FileName), []byte("listen: 0.0.0.0:9000\nmax_runs: 2\nmax_queue: 5\nshutdown_grace: 1m\ntrust_proxy: true\ndocs_url: https://docs.example.com/\n"), 0o644)
	c, err := Load(dir)
	if err != nil || c.ListenAddr() != "0.0.0.0:9000" || c.Runs() != 2 || c.Queue() != 5 || c.Grace().String() != "1m0s" || !c.TrustProxy || c.Docs() != "https://docs.example.com/" {
		t.Errorf("loaded %+v %v", c, err)
	}
}
