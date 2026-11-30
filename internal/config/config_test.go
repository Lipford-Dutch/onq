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
		{"unknown key", "listen: :8080\n", "listen"},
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
