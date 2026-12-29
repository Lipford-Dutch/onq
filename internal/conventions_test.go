package internal_test

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"testing"
)

// Keep existing batch names grandfathered, but group new tests by behavior.
func TestBehaviorNamedTestFiles(t *testing.T) {
	batch := regexp.MustCompile(`(^|_)(review|round|p0|polish)[0-9]*_test\.go$`)
	for _, root := range []string{".", "../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !batch.MatchString(d.Name()) {
				return err
			}
			switch filepath.ToSlash(path) {
			case "engine/engine_p0_test.go", "triggers/p0_test.go", "workflow/workflow_p0_test.go",
				"web/p0_test.go", "web/polish_test.go":
			default:
				t.Errorf("%s: name the test file for the behavior it covers", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
