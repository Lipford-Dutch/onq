package cli

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
)

func init() { Register("init", runInit) }

//go:embed sample/hello.yaml
var sampleWorkflow []byte

// sampleConfig sets a sensible 90-day retention default for new installs;
// every other key is commented out and optional (see docs/FORMAT.md).
const sampleConfig = `# OnQ settings. Every key is optional; docs/FORMAT.md describes them.
# Changes need a restart of onq serve.
#
# listen: 127.0.0.1:8377        # where onq serve listens
# max_runs: 8                   # runs executing at once
# max_queue: 100                # firings of one workflow that may wait
# shutdown_grace: 30s           # how long running steps get when serve stops
#
# Keep run history for 90 days on new installs. Remove or comment out
# retention to keep runs forever.
retention:
  max_age: 90d
#
# MCP servers that mcp steps may call:
# mcp_servers:
#   everything:
#     command: [npx, -y, "@modelcontextprotocol/server-everything"]
`

// runInit creates a data folder: config.yaml and workflows/hello.yaml.
func runInit(c *Context) int {
	args, err := c.Parse("init", nil)
	if err != nil || len(args) != 1 {
		return usage(c, "init <dir>")
	}
	dir := args[0]
	cfg := filepath.Join(dir, config.FileName)
	if _, err := os.Stat(cfg); err == nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %s is already a data folder (it has %s)\n", dir, config.FileName)
		return exit.Error
	}
	wfDir := filepath.Join(dir, workflowsDir)
	sample := filepath.Join(wfDir, "hello.yaml")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if err := writeNew(cfg, []byte(sampleConfig)); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if err := writeNew(sample, sampleWorkflow); err != nil && !errors.Is(err, os.ErrExist) {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	w := c.Env.Stdout
	fmt.Fprintf(w, "Created %s with a sample workflow, %s.\n", dir, sample)
	// With ONQ_DATA already naming this folder, --data is not needed.
	if env := c.Env.Getenv("ONQ_DATA"); env != "" && sameDir(env, dir) {
		fmt.Fprintln(w, "Try it: onq run hello")
	} else {
		fmt.Fprintf(w, "Try it: onq --data %s run hello\n", dir)
	}
	return exit.OK
}

// writeNew writes a file that must not exist yet.
func writeNew(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// sameDir reports whether a and b name one folder.
func sameDir(a, b string) bool {
	x, err1 := filepath.Abs(a)
	y, err2 := filepath.Abs(b)
	return err1 == nil && err2 == nil && filepath.Clean(x) == filepath.Clean(y)
}
