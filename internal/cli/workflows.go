package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

// workflowsDir is the folder in the data folder that holds workflow files.
const workflowsDir = "workflows"

// workflowPath turns a slug or a path into a file path. It returns an exit
// code and prints why when the workflow does not exist.
func (c *Context) workflowPath(arg string) (string, int) {
	path := arg
	if !strings.ContainsAny(arg, `/\`) && !strings.HasSuffix(arg, ".yaml") {
		path = filepath.Join(c.DataDir(), workflowsDir, arg+".yaml")
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.writeCLIError(0, "NOT_FOUND", fmt.Sprintf("no workflow %q (looked for %s)", arg, path))
			return "", exit.NotFound
		}
		c.writeCLIError(0, "ERROR", err.Error())
		return "", exit.Error
	}
	return path, exit.OK
}

// workflowFiles lists the workflow files in the data folder, sorted.
func (c *Context) workflowFiles() ([]string, int) {
	dir := filepath.Join(c.DataDir(), workflowsDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		c.writeCLIError(0, "NOT_FOUND", fmt.Sprintf("no workflows folder at %s; create a data folder with: onq init <dir>", dir))
		return nil, exit.NotFound
	}
	if err != nil {
		c.writeCLIError(0, "ERROR", err.Error())
		return nil, exit.Error
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(files)
	return files, exit.OK
}

// writeJSON prints v as one line of JSON.
func (c *Context) writeJSON(v any) {
	b, err := marshal(v)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return
	}
	fmt.Fprintln(c.Env.Stdout, string(b))
}
