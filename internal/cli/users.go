package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/users"
)

func init() { Register("users", runUsers) }

const usersUsage = "users add <name> [--role <role>] [--display <name>] | users list [--json] | users rm <name> | users passwd <name> | users role <name> <role>"

// runUsers manages the web UI's accounts in users.yaml. A password is
// read from the terminal without echo, or from standard input when it is
// not a terminal; never from an argument.
func runUsers(c *Context) int {
	var role, display string
	args, err := c.Parse("users", func(fs *flag.FlagSet) {
		fs.StringVar(&role, "role", "", "the account's role: viewer, editor or admin (default: admin for the first account, else viewer)")
		fs.StringVar(&display, "display", "", "the name the web UI shows")
	})
	if err != nil || len(args) == 0 {
		return usage(c, usersUsage)
	}
	if (role != "" || display != "") && args[0] != "add" {
		return usage(c, usersUsage)
	}
	switch {
	case args[0] == "add" && len(args) == 2:
		return usersAdd(c, args[1], users.Role(role), display)
	case args[0] == "list" && len(args) == 1:
		return usersList(c)
	case args[0] == "rm" && len(args) == 2:
		return usersChange(c, args[1], "removed", func(s *users.Set) error { return s.Remove(args[1]) })
	case args[0] == "passwd" && len(args) == 2:
		return usersPasswd(c, args[1])
	case args[0] == "role" && len(args) == 3:
		r := users.Role(args[2])
		if err := users.CheckRole(r); err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
			return exit.Usage
		}
		return usersChange(c, args[1], "now has the role "+args[2], func(s *users.Set) error { return s.SetRole(args[1], r) })
	}
	return usage(c, usersUsage)
}

// usersPath is the accounts file in the data folder.
func (c *Context) usersPath() string { return filepath.Join(c.DataDir(), users.FileName) }

func usersAdd(c *Context, name string, role users.Role, display string) int {
	if err := users.CheckName(name); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Usage
	}
	if role != "" {
		if err := users.CheckRole(role); err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
			return exit.Usage
		}
	}
	// Check before asking for a password, so a typo costs no typing.
	s, err := users.Load(c.usersPath())
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if _, ok := s.Get(name); ok {
		fmt.Fprintf(c.Env.Stderr, "onq: account %s: %v\n", name, users.ErrExists)
		return exit.Error
	}
	password, code := c.readPassword(name)
	if code != exit.OK {
		return code
	}
	var got users.Role
	_, err = users.Update(c.usersPath(), func(s *users.Set) error {
		got = role
		if got == "" {
			got = users.Viewer
			if s.Len() == 0 {
				got = users.Admin
			}
		}
		return s.Add(name, display, got, password)
	})
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: account %s: %v\n", name, err)
		return exit.Error
	}
	fmt.Fprintf(c.Env.Stdout, "account %s added as %s to %s\n", name, got, c.usersPath())
	return exit.OK
}

func usersPasswd(c *Context, name string) int {
	s, err := users.Load(c.usersPath())
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if _, ok := s.Get(name); !ok {
		return c.noAccount(name)
	}
	password, code := c.readPassword(name)
	if code != exit.OK {
		return code
	}
	return usersChange(c, name, "has a new password; its sessions in the web UI have ended",
		func(s *users.Set) error { return s.SetPassword(name, password) })
}

// usersChange makes one change and says what happened.
func usersChange(c *Context, name, done string, change func(*users.Set) error) int {
	_, err := users.Update(c.usersPath(), change)
	switch {
	case errors.Is(err, users.ErrNotFound):
		return c.noAccount(name)
	case err != nil:
		fmt.Fprintf(c.Env.Stderr, "onq: account %s: %v\n", name, err)
		return exit.Error
	}
	fmt.Fprintf(c.Env.Stdout, "account %s %s\n", name, done)
	return exit.OK
}

func (c *Context) noAccount(name string) int {
	fmt.Fprintf(c.Env.Stderr, "onq: no account %q in %s; onq users list lists them\n", name, c.usersPath())
	return exit.NotFound
}

// userJSON is one account in users list --json: never the password hash.
type userJSON struct {
	Name    string `json:"name"`
	Display string `json:"display"`
	Role    string `json:"role"`
}

func usersList(c *Context) int {
	s, err := users.Load(c.usersPath())
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if c.JSON {
		list := []userJSON{}
		for _, a := range s.List() {
			list = append(list, userJSON{Name: a.Name, Display: a.Display, Role: string(a.Role)})
		}
		c.writeJSON(map[string]any{"users": list})
		return exit.OK
	}
	if s.Len() == 0 {
		fmt.Fprintln(c.Env.Stdout, "No accounts yet. Add the first with: onq users add <name>")
		return exit.OK
	}
	nw := len("NAME")
	for _, a := range s.List() {
		nw = max(nw, len(a.Name))
	}
	fmt.Fprintf(c.Env.Stdout, "%-*s  %-6s  %s\n", nw, "NAME", "ROLE", "DISPLAY")
	for _, a := range s.List() {
		line := fmt.Sprintf("%-*s  %-6s  %s", nw, a.Name, a.Role, a.Display)
		fmt.Fprintln(c.Env.Stdout, strings.TrimRight(line, " "))
	}
	return exit.OK
}

// readPassword reads a new password: twice from the terminal without echo,
// or once from standard input (one trailing line end is dropped).
func (c *Context) readPassword(name string) (string, int) {
	if c.Env.StdinTerminal && c.Env.ReadPassword != nil {
		fmt.Fprintf(c.Env.Stderr, "Password for %s: ", name)
		first, err := c.Env.ReadPassword()
		fmt.Fprintln(c.Env.Stderr)
		if err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: reading the password: %v\n", err)
			return "", exit.Error
		}
		if err := users.CheckPassword(first); err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
			return "", exit.Error
		}
		fmt.Fprint(c.Env.Stderr, "Again: ")
		again, err := c.Env.ReadPassword()
		fmt.Fprintln(c.Env.Stderr)
		if err != nil {
			fmt.Fprintf(c.Env.Stderr, "onq: reading the password: %v\n", err)
			return "", exit.Error
		}
		if first != again {
			fmt.Fprintln(c.Env.Stderr, "onq: the two passwords differ; nothing was changed")
			return "", exit.Error
		}
		return first, exit.OK
	}
	if c.Env.StdinTerminal {
		fmt.Fprintln(c.Env.Stderr, "onq: this terminal cannot hide a password; pipe it in instead: onq users add <name> < password-file")
		return "", exit.Error
	}
	in := c.Env.Stdin
	if in == nil {
		in = strings.NewReader("")
	}
	const maxBytes = 4*users.MaxPassword + 2
	b, err := io.ReadAll(io.LimitReader(in, maxBytes))
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: reading the password: %v\n", err)
		return "", exit.Error
	}
	if len(b) == maxBytes {
		fmt.Fprintf(c.Env.Stderr, "onq: the password is longer than %d characters\n", users.MaxPassword)
		return "", exit.Error
	}
	p := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if strings.ContainsAny(p, "\r\n") {
		fmt.Fprintln(c.Env.Stderr, "onq: the password is more than one line; give one line on standard input")
		return "", exit.Error
	}
	if err := users.CheckPassword(p); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return "", exit.Error
	}
	return p, exit.OK
}
