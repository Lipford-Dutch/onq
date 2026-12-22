package secrets

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A scanner holding the secrets file open for a moment does not fail a set.
func TestSetInFileRetriesSharingViolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := SetInFile(path, "first", "value-one-long"); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(path) // no delete sharing, as an indexer might
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	time.AfterFunc(40*time.Millisecond, func() { held.Close() })
	if err := SetInFile(path, "second", "value-two-long"); err != nil {
		t.Fatal(err)
	}
	f, err := OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := f.Get("second"); v != "value-two-long" {
		t.Fatalf("second = %q", v)
	}
}
