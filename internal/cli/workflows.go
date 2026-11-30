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
			fmt.Fprintf(c.Env.Stderr, "onq: no workflow %q (looked for %s)\n", arg, path)
			return "", exit.NotFound
		}
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return "", exit.Error
	}
	return path, exit.OK
}

// workflowFiles lists the workflow files in the data folder, sorted.
func (c *Context) workflowFiles() ([]string, int) {
	dir := filepath.Join(c.DataDir(), workflowsDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(c.Env.Stderr, "onq: no workflows folder at %s; create a data folder with: onq init <dir>\n", dir)
		return nil, exit.NotFound
	}
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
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
