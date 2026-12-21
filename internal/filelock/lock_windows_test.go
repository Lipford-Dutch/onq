//go:build windows

package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLockNonLockErrorReturnsImmediately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets")
	// A directory at path+".lock" makes os.OpenFile fail with a non-lock error.
	if err := os.MkdirAll(path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	prev := Timeout
	Timeout = 2 * time.Second
	t.Cleanup(func() { Timeout = prev })

	start := time.Now()
	unlock, err := Lock(path)
	if unlock != nil {
		unlock()
	}
	if err == nil {
		t.Fatal("expected Lock to fail when lock path is a directory")
	}
	if errors.Is(err, ErrBusy) {
		t.Fatalf("expected non-busy error, got ErrBusy: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("Lock retried non-lock error for %v", elapsed)
	}
}
