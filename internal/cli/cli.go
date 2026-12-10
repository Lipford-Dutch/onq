// Package cli holds command dispatch, the global flags and the usage text.
// A command lives in its own file and registers itself in init.
package cli

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"runtime"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

// Env is everything the CLI takes from the process, so tests can fake it.
type Env struct {
	Stdin         io.Reader // secrets set reads the value from here
	StdinTerminal bool      // stdin is a terminal
	// ReadPassword reads one line from the terminal without echo; nil
	// when there is none to read from.
	ReadPassword   func() (string, error)
	Stdout, Stderr io.Writer
	Getenv         func(string) string
	Environ        func() []string // KEY=value entries; secrets come from here
	Version        string
	Terminal       bool // stdout is a terminal
}

// Context is what a command receives.
type Context struct {
	Args         []string // arguments after the command name
	DataFlag     string   // --data, empty when not given
	JSON         bool     // --json
	URLFlag      string   // --url, remote OnQ server base URL
	TokenEnvFlag string   // --token-env, env var name holding bearer token
	ProfileFlag  string   // --profile, named profile in ~/.config/onq/config.yaml
	Env          Env
}

// Out returns the printer for stdout; color follows DESIGN §7.
func (c *Context) Out() *out.Printer {
	return out.New(c.Env.Stdout, out.Options{
		Terminal: c.Env.Terminal,
		JSON:     c.JSON,
		NoColor:  c.Env.Getenv("NO_COLOR"),
	})
}

// DataDir resolves the data folder: --data, then ONQ_DATA, then the default.
func (c *Context) DataDir() string {
	if c.DataFlag != "" {
		return c.DataFlag
	}
	if v := c.Env.Getenv("ONQ_DATA"); v != "" {
		return v
	}
	return DefaultDataDir(runtime.GOOS, c.Env.Getenv)
}

// Secrets returns the secrets from the environment and the secrets file in
// the data folder; the environment wins. It prints why and returns an exit
// code other than OK when the file cannot be used.
func (c *Context) Secrets() (secrets.Store, int) {
	var environ []string
	if c.Env.Environ != nil {
		environ = c.Env.Environ()
	}
	s, warnings, err := secrets.Load(c.secretsPath(), environ)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return nil, exit.Error
	}
	for _, w := range warnings {
		fmt.Fprintf(c.Env.Stderr, "onq: %s\n", w)
	}
	return s, exit.OK
}

// secretsPath is the secrets file in the data folder.
func (c *Context) secretsPath() string { return filepath.Join(c.DataDir(), secrets.FileName) }

// Parse parses the command's arguments with the global flags plus any the
// command defines, and returns the positional arguments. Flags and
// positionals may be mixed.
func (c *Context) Parse(name string, define func(*flag.FlagSet)) ([]string, error) {
	fs := c.flagSet("onq " + name)
	if define != nil {
		define(fs)
	}
	var pos []string
	args := c.Args
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// flagSet returns a flag set holding the global flags.
func (c *Context) flagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(c.Env.Stderr)
	fs.StringVar(&c.DataFlag, "data", c.DataFlag, "data folder")
	fs.BoolVar(&c.JSON, "json", c.JSON, "machine-readable output")
	fs.StringVar(&c.URLFlag, "url", c.URLFlag, "remote OnQ server URL (default: $ONQ_URL)")
	fs.StringVar(&c.TokenEnvFlag, "token-env", c.TokenEnvFlag, "env var holding bearer token (default: ONQ_TOKEN)")
	fs.StringVar(&c.ProfileFlag, "profile", c.ProfileFlag, "named connection profile in ~/.config/onq/config.yaml")
	return fs
}

// Run dispatches args (without the program name) and returns the exit code.
func Run(args []string, env Env) int {
	c := &Context{Env: env}
	fs := c.flagSet("onq")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return runHelp(c)
		}
		fmt.Fprintf(env.Stderr, "onq: %v\nRun \"onq help\" for usage.\n", err)
		return exit.Usage
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return runHelp(c)
	}
	name := rest[0]
	c.Args = rest[1:]
	if !isCommand(name) {
		fmt.Fprintf(env.Stderr, "onq: unknown command %q\nRun \"onq help\" for the commands.\n", name)
		return exit.Usage
	}
	run, ok := implemented[name]
	if !ok {
		fmt.Fprintf(env.Stderr, "onq: %s: not implemented yet\n", name)
		return exit.Error
	}
	return run(c)
}
