// Package cli holds command dispatch, the global flags and the usage text.
// A command lives in its own file and registers itself in init.
package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"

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
	helped       bool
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
	fs := flag.NewFlagSet("onq "+name, flag.ContinueOnError)
	fs.SetOutput(c.Env.Stderr)
	fs.Usage = func() {}

	// Bind global flags to fresh zero-valued vars so flag.PrintDefaults never
	// prints a caller's earlier flag or environment value as "(default ...)".
	var dataFlag, urlFlag, tokenEnvFlag, profileFlag string
	var jsonFlag bool
	fs.StringVar(&dataFlag, "data", "", "data folder")
	fs.BoolVar(&jsonFlag, "json", false, "machine-readable output")
	if commandAcceptsRemote(name) {
		fs.StringVar(&urlFlag, "url", "", "remote OnQ server URL (default: $ONQ_URL)")
		fs.StringVar(&tokenEnvFlag, "token-env", "", "env var holding bearer token (default: ONQ_TOKEN)")
		fs.StringVar(&profileFlag, "profile", "", "named connection profile in ~/.config/onq/config.yaml")
	}
	if define != nil {
		define(fs)
	}

	var pos []string
	args := c.Args
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				c.helped = true
				fs.SetOutput(c.Env.Stdout)
				fmt.Fprintf(c.Env.Stdout, "Usage of onq %s:\n", name)
				fs.PrintDefaults()
				return nil, err
			}
			return nil, err
		}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "data":
				c.DataFlag = dataFlag
			case "json":
				c.JSON = jsonFlag
			case "url":
				c.URLFlag = urlFlag
			case "token-env":
				c.TokenEnvFlag = tokenEnvFlag
			case "profile":
				c.ProfileFlag = profileFlag
			}
		})
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func commandAcceptsRemote(name string) bool {
	switch name {
	case "runs prune", "secrets set", "secrets rm", "mcp serve":
		return false
	}
	base := name
	if i := strings.IndexByte(name, ' '); i >= 0 {
		base = name[:i]
	}
	sp, ok := commandSpec(base)
	return ok && sp.remote == modeRemote
}

// flagSet returns a flag set holding the global flags for top-level parsing.
func (c *Context) flagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(c.Env.Stderr)
	fs.StringVar(&c.DataFlag, "data", "", "data folder")
	fs.BoolVar(&c.JSON, "json", false, "machine-readable output")
	fs.StringVar(&c.URLFlag, "url", "", "remote OnQ server URL (default: $ONQ_URL)")
	fs.StringVar(&c.TokenEnvFlag, "token-env", "", "env var holding bearer token (default: ONQ_TOKEN)")
	fs.StringVar(&c.ProfileFlag, "profile", "", "named connection profile in ~/.config/onq/config.yaml")
	return fs
}

// Run dispatches args (without the program name) and returns the exit code.
func Run(args []string, env Env) int {
	origStderr := env.Stderr
	var errBuf bytes.Buffer
	captureErr := hasJSONFlag(args)
	if captureErr {
		env.Stderr = &errBuf
	}
	code := runDispatch(args, env)
	if captureErr {
		flushJSONStderr(origStderr, errBuf.String(), code)
	}
	return code
}

func runDispatch(args []string, env Env) int {
	c := &Context{Env: env}
	fs := c.flagSet("onq")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return runHelp(c)
		}
		c.writeCLIError(0, "USAGE", fmt.Sprintf("%v; run \"onq help\" for usage", err))
		return exit.Usage
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return runHelp(c)
	}
	name := rest[0]
	c.Args = rest[1:]
	sp, ok := commandSpec(name)
	if !ok {
		c.writeCLIError(0, "USAGE", fmt.Sprintf("unknown command %q; run \"onq help\" for the commands", name))
		return exit.Usage
	}
	if !hasHelpFlag(c.Args) {
		if code, bad := c.checkTargetConflict(c.Args); bad {
			return code
		}
		if sp.remote == modeLocalOnly {
			if code, refused := c.refuseRemoteForArgs(name, c.Args); refused {
				return code
			}
		}
	}
	run, ok := implemented[name]
	if !ok {
		c.writeCLIError(0, "NOT_IMPLEMENTED", fmt.Sprintf("%s: not implemented yet", name))
		return exit.Error
	}
	return run(c)
}

func hasJSONFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--json" || a == "-json" || a == "--json=true" || a == "-json=true" {
			return true
		}
	}
	return false
}

func flushJSONStderr(w io.Writer, raw string, code int) {
	if w == nil || raw == "" {
		return
	}
	trimmed := strings.TrimSpace(raw)
	if code == exit.OK {
		_, _ = io.WriteString(w, raw)
		return
	}
	// If already a single JSON object (e.g. from writeCLIError or remoteErr), pass through.
	if strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed)) {
		_, _ = io.WriteString(w, trimmed+"\n")
		return
	}
	detail := strings.TrimPrefix(trimmed, "onq: ")
	b, err := json.Marshal(cliErrorJSON{
		Code:   exitCodeName(code),
		Detail: detail,
	})
	if err != nil {
		_, _ = io.WriteString(w, raw)
		return
	}
	_, _ = io.WriteString(w, string(b)+"\n")
}

func exitCodeName(code int) string {
	switch code {
	case exit.Usage:
		return "USAGE"
	case exit.NotFound:
		return "NOT_FOUND"
	case exit.Invalid:
		return "INVALID"
	case exit.RunFailed:
		return "RUN_FAILED"
	case exit.TimedOut:
		return "TIMED_OUT"
	case exit.Interrupted:
		return "INTERRUPTED"
	default:
		return "ERROR"
	}
}

func hasHelpFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-h" || a == "--help" || a == "-help" {
			return true
		}
	}
	return false
}
