package internal_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Analyze both binaries without tests so test-only callers cannot hide unused code.
func TestProductionReachability(t *testing.T) {
	const format = `{{range .Funcs}}{{$.Path}}.{{.Name}}{{"\n"}}{{end}}`
	cmd := exec.CommandContext(t.Context(), "go", "tool", "deadcode", "-f", format, "./cmd/...", "./internal/web/devserver")
	cmd.Dir = ".."
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("deadcode: %v\n%s", err, output)
	}
	for _, name := range strings.Fields(string(output)) {
		switch strings.TrimPrefix(name, "github.com/Lipford-Dutch/onq/internal/") {
		case "api.OpenAPISpec", "out.Printer.Color", "out.FirstUnsafe",
			"secrets.File.Path", "store.DB.Path", "store.SchemaVersion",
			"tokens.Live.Path", "tokens.Principal.Allows",
			"wfiles.Store.Delete", "wfiles.Store.DeleteContext",
			"workflow.checkCron", "workflow.ParseCron":
			t.Errorf("unreachable from production: %s", name)
		}
	}
}
