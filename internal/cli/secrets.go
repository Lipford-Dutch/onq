package cli

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func init() { Register("secrets", runSecrets) }

const secretsUsage = "secrets set <name> | secrets list | secrets rm <name>"

// runSecrets manages the secrets file. A value is read from standard input,
// never from an argument, so it stays out of shell history and ps.
func runSecrets(c *Context) int {
	parseName := "secrets"
	if len(c.Args) > 0 && (c.Args[0] == "set" || c.Args[0] == "rm" || c.Args[0] == "list") {
		parseName = "secrets " + c.Args[0]
		if (c.Args[0] == "set" || c.Args[0] == "rm") && !hasHelpFlag(c.Args[1:]) {
			if code, refused := c.refuseRemoteForArgs(parseName, c.Args[1:]); refused {
				return code
			}
		}
	}
	args, err := c.Parse(parseName, nil)
	if err != nil || len(args) == 0 {
		return usage(c, secretsUsage)
	}
	switch {
	case args[0] == "set" && len(args) == 2:
		return secretsSet(c, args[1])
	case args[0] == "list" && len(args) == 1:
		return secretsList(c)
	case args[0] == "rm" && len(args) == 2:
		return secretsRemove(c, args[1])
	}
	return usage(c, secretsUsage)
}

func secretsSet(c *Context, name string) int {
	if code, refused := c.refuseRemote("secrets set"); refused {
		return code
	}
	if !secrets.ValidName(name) {
		fmt.Fprintf(c.Env.Stderr, "onq: secret %s: %v\n", name, secrets.CheckEntry(name, "x"))
		return exit.Usage
	}
	path := c.secretsPath()
	if _, err := secrets.OpenFile(path); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	in := c.Env.Stdin
	if in == nil {
		in = strings.NewReader("")
	}
	var value string
	var err error
	if c.Env.StdinTerminal {
		// Typed: one line. The terminal shows it; pipe it in to keep it off screen.
		fmt.Fprintf(c.Env.Stderr, "Value for %s (shown as you type; pipe it in to keep it off screen): ", name)
		value, err = bufio.NewReader(in).ReadString('\n')
		if err == io.EOF {
			err = nil
		}
	} else {
		var b []byte
		b, err = io.ReadAll(in)
		value = string(b)
	}
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: reading the value: %v\n", err)
		return exit.Error
	}
	// One trailing line end is how echo and a typed line finish, not part of the value.
	value = strings.TrimSuffix(strings.TrimSuffix(value, "\n"), "\r")
	if err := secrets.SetInFile(path, name, value); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: secret %s: %v\n", name, err)
		if !secrets.ValidName(name) {
			return exit.Usage
		}
		return exit.Error
	}
	fmt.Fprintf(c.Env.Stdout, "secret %s set in %s\n", name, path)
	if c.Env.Getenv(secrets.EnvName(name)) != "" {
		fmt.Fprintf(c.Env.Stderr, "onq: %s is set in the environment, and the environment wins over the file\n", secrets.EnvName(name))
	}
	return exit.OK
}

// secretsList prints the name of every secret, from the file and the
// environment; never a value.
func secretsList(c *Context) int {
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		return c.remoteSecretsList(rc)
	}
	s, code := c.Secrets()
	if code != exit.OK {
		return code
	}
	names := s.Names()
	if c.JSON {
		c.writeJSON(map[string]any{"secrets": names})
		return exit.OK
	}
	if len(names) == 0 {
		fmt.Fprintln(c.Env.Stdout, "No secrets yet. Add one with: onq secrets set <name>")
		return exit.OK
	}
	for _, n := range names {
		fmt.Fprintln(c.Env.Stdout, n)
	}
	return exit.OK
}

func secretsRemove(c *Context, name string) int {
	if code, refused := c.refuseRemote("secrets rm"); refused {
		return code
	}
	path := c.secretsPath()
	ok, err := secrets.RemoveFromFile(path, name)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if !ok {
		msg := fmt.Sprintf("onq: no secret %q in %s", name, path)
		if c.Env.Getenv(secrets.EnvName(name)) != "" {
			msg += fmt.Sprintf("; it comes from the environment, so unset %s", secrets.EnvName(name))
		}
		fmt.Fprintln(c.Env.Stderr, msg)
		return exit.NotFound
	}
	fmt.Fprintf(c.Env.Stdout, "secret %s removed from %s\n", name, path)
	return exit.OK
}
