package workflow

import (
	"os"
	"path/filepath"
	"testing"

	yaml "go.yaml.in/yaml/v4"
)

// TestFixturesAreWhatTheyClaim checks that only bad-yaml.yaml fails to parse
// as YAML; the other invalid files are wrong in the format, not the syntax.
func TestFixturesAreWhatTheyClaim(t *testing.T) {
	parses := func(path string) bool {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		return yaml.Unmarshal(b, &v) == nil
	}
	dir := filepath.Join("..", "..", "testdata", "workflows")

	valid, _ := filepath.Glob(filepath.Join(dir, "valid", "*.yaml"))
	if len(valid) == 0 {
		t.Fatal("no valid fixture")
	}
	for _, f := range valid {
		if !parses(f) {
			t.Errorf("%s should parse", f)
		}
	}

	invalid, _ := filepath.Glob(filepath.Join(dir, "invalid", "*.yaml"))
	if len(invalid) < 6 {
		t.Fatalf("want at least 6 invalid fixtures, have %d", len(invalid))
	}
	for _, f := range invalid {
		want := filepath.Base(f) != "bad-yaml.yaml"
		if got := parses(f); got != want {
			t.Errorf("%s parses = %v, want %v", f, got, want)
		}
	}
}
