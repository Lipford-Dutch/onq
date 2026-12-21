package cli

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/exit"
)

func init() { Register("help", runHelp) }

// runHelp prints the usage text, or with a command name that command's.
func runHelp(c *Context) int {
	w := c.Env.Stdout
	if len(c.Args) > 0 && !strings.HasPrefix(c.Args[0], "-") {
		return commandHelp(c, c.Args[0])
	}
	fmt.Fprintln(w, "OnQ: self-hosted workflow automation. When this happens, do that.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Usage: onq [--data <dir>] [--json] <command> [arguments]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	width := 0
	for _, s := range specs {
		width = max(width, len(s.usage))
	}
	for _, s := range specs {
		fmt.Fprintf(w, "  %-*s  %s\n", width, s.usage, s.summary)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Global flags:")
	fmt.Fprintln(w, "  --data <dir>        data folder (default: $ONQ_DATA, then onq under the user data directory)")
	fmt.Fprintln(w, "  --url <url>         remote OnQ server URL (default: $ONQ_URL)")
	fmt.Fprintln(w, "  --token-env <var>   env var holding bearer token (default: ONQ_TOKEN)")
	fmt.Fprintln(w, "  --profile <name>    connection profile in ~/.config/onq/config.yaml")
	fmt.Fprintln(w, "  --json              machine-readable output, never colored")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "A workflow is named by its slug (the file name without .yaml) or a path.")
	fmt.Fprintln(w, "The format: docs/FORMAT.md. Secrets come from ONQ_SECRET_<NAME> variables.")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Exit codes: %s\n", exitCodes())
	return exit.OK
}

func exitCodes() string {
	codes := []struct {
		n    int
		what string
	}{
		{exit.OK, "ok"}, {exit.Error, "error"}, {exit.Usage, "usage"},
		{exit.NotFound, "not found"}, {exit.Invalid, "validation failed"}, {exit.RunFailed, "run failed"},
		{exit.TimedOut, "timed out"}, {exit.Interrupted, "interrupted"},
	}
	parts := make([]string, len(codes))
	for i, c := range codes {
		parts[i] = fmt.Sprintf("%d %s", c.n, c.what)
	}
	return strings.Join(parts, ", ")
}

// commandHelp prints one command's usage line, its summary and its flags.
func commandHelp(c *Context, name string) int {
	sp, ok := commandSpec(name)
	if !ok {
		c.writeCLIError(0, "USAGE", fmt.Sprintf("unknown command %q; run \"onq help\" for the commands", name))
		return exit.Usage
	}
	w := c.Env.Stdout
	fmt.Fprintf(w, "Usage: onq %s\n\n%s\n", sp.usage, sp.summary)
	if name == "help" || name == "version" {
		return exit.OK
	}
	// The command's own --help lists its flags; drop its first line.
	var flags bytes.Buffer
	env := c.Env
	env.Stdout, env.Stderr = &flags, &flags
	Run([]string{name, "--help"}, env)
	text := flags.String()
	if i := strings.IndexByte(text, '\n'); i >= 0 && strings.HasPrefix(text, "Usage of ") {
		text = text[i+1:]
	}
	if strings.TrimSpace(text) != "" {
		fmt.Fprintf(w, "\nFlags:\n%s", text)
	}
	return exit.OK
}
