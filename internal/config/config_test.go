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
	if c.ListenAddr() != DefaultListen || c.Runs() != DefaultMaxRuns || c.Queue() != DefaultMaxQueue || c.Grace() != DefaultShutdownGrace {
		t.Errorf("defaults %q %d %s", c.ListenAddr(), c.Runs(), c.Grace())
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, FileName), []byte("listen: 0.0.0.0:9000\nmax_runs: 2\nmax_queue: 5\nshutdown_grace: 1m\ntrust_proxy: true\n"), 0o644)
	c, err := Load(dir)
	if err != nil || c.ListenAddr() != "0.0.0.0:9000" || c.Runs() != 2 || c.Queue() != 5 || c.Grace().String() != "1m0s" || !c.TrustProxy {
		t.Errorf("loaded %+v %v", c, err)
	}
}
