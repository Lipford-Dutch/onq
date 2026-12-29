package internal_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Analyze both binaries without tests so test-only callers cannot hide unused code.
func TestProductionReachability(t *testing.T) {
	const format = `{{range .Funcs}}{{$.Name}}.{{.Name}}{{"\n"}}{{end}}`
	cmd := exec.CommandContext(t.Context(), "go", "tool", "deadcode", "-f", format, "./cmd/...", "./internal/web/devserver")
	cmd.Dir = ".."
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("deadcode: %v\n%s", err, output)
	}
	for _, name := range strings.Fields(string(output)) {
		if name != "users.SetTestCost" { // Used by tests across packages to reduce password hashing cost.
			t.Errorf("unreachable from production: %s", name)
		}
	}
}
