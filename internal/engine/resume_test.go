package engine

import (
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func TestCheckReuseRefusesNotStoredPlaceholder(t *testing.T) {
	prior := []StepResult{
		{
			Name:   "use",
			Kind:   "command",
			Status: out.OK,
			Output: map[string]any{"stdout": "hdr=" + secrets.Mask + " (not stored)\n"},
		},
		{
			Name:   "boom",
			Kind:   "http",
			Status: out.Failed,
		},
	}
	err := CheckReuse("boom", prior)
	if err == nil {
		t.Fatal("expected CheckReuse to refuse reused output containing not-stored placeholder")
	}
	if !strings.Contains(err.Error(), `"use"`) || !strings.Contains(err.Error(), "a credential header was not stored") {
		t.Fatalf("unexpected error: %v", err)
	}
}
