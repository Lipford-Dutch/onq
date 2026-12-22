package wfiles

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lipford-Dutch/onq/internal/fsutil"
)

func TestRenameRetriesSharingViolation(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "temp"), filepath.Join(dir, "workflow.yaml")
	if err := os.WriteFile(from, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	// os.Create does not share deletion. Simulate an indexer releasing its handle.
	defer held.Close()
	time.AfterFunc(40*time.Millisecond, func() { held.Close() })
	if err := fsutil.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(to)
	if err != nil || string(b) != "new" {
		t.Fatalf("replacement: %q %v", b, err)
	}
}
