package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/mcpserver"
	"github.com/Lipford-Dutch/onq/internal/secrets"
)

func init() { Register("mcp", runMCP) }

// mcpManager loads config.yaml and returns a Manager for its MCP servers.
// It prints why and returns exit.Invalid when config.yaml is wrong.
func (c *Context) mcpManager(sec secrets.Store) (*mcp.Manager, int) {
	cfg, err := config.Load(c.DataDir())
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return nil, exit.Invalid
	}
	return mcp.NewManager(cfg.MCPServers, sec), exit.OK
}

// mcpServerJSON is one server in `mcp list --json`.
type mcpServerJSON struct {
	Name      string   `json:"name"`
	Transport string   `json:"transport"` // stdio or http
	Command   []string `json:"command"`   // stdio; secrets as written, never their values
	URL       string   `json:"url"`       // http
}

// mcpToolJSON is one tool in `mcp list <server> --json`.
type mcpToolJSON struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Arguments   []mcpArgument `json:"arguments"`
}

type mcpArgument struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // the JSON Schema type: string, integer, ...; "any" when not given
	Required    bool   `json:"required"`
	Description string `json:"description"`
}

// runMCP lists the configured MCP servers, one server's tools, or runs OnQ
// itself as an MCP server over stdio.
func runMCP(c *Context) int {
	const line = "mcp list [<server>] [--json] | mcp serve"
	args, err := c.Parse("mcp", nil)
	if err != nil || len(args) < 1 {
		return usage(c, line)
	}
	if args[0] == "serve" {
		if len(args) != 1 {
			return usage(c, "mcp serve")
		}
		return runMCPServe(c)
	}
	if len(args) > 2 || args[0] != "list" {
		return usage(c, line)
	}
	sec, code := c.Secrets()
	if code != exit.OK {
		return code
	}
	m, code := c.mcpManager(sec)
	if code != exit.OK {
		return code
	}
	defer m.Close()
	if len(args) == 1 {
		return mcpListServers(c, m)
	}
	name := args[1]
	if _, ok := m.Server(name); !ok {
		fmt.Fprintf(c.Env.Stderr, "onq: MCP server %q is not in %s\n", name, config.FileName)
		return exit.NotFound
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	tools, err := m.Tools(ctx, name)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	list := []mcpToolJSON{}
	for _, t := range tools {
		list = append(list, mcpToolJSON{Name: t.Name, Description: t.Description, Arguments: arguments(t.InputSchema)})
	}
	if c.JSON {
		c.writeJSON(map[string]any{"server": name, "tools": list})
		return exit.OK
	}
	if len(list) == 0 {
		fmt.Fprintf(c.Env.Stdout, "MCP server %q offers no tools.\n", name)
		return exit.OK
	}
	w := c.Env.Stdout
	for i, t := range list {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, t.Name)
		if t.Description != "" {
			fmt.Fprintf(w, "  %s\n", oneLine(t.Description))
		}
		if len(t.Arguments) == 0 {
			fmt.Fprintln(w, "  no arguments")
			continue
		}
		var b strings.Builder
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, a := range t.Arguments {
			req := "optional"
			if a.Required {
				req = "required"
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", a.Name, a.Type, req, oneLine(a.Description))
		}
		tw.Flush()
		for _, line := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
			fmt.Fprintln(w, strings.TrimRight(line, " "))
		}
	}
	return exit.OK
}

func mcpListServers(c *Context, m *mcp.Manager) int {
	list := []mcpServerJSON{}
	for _, n := range m.Names() {
		s, _ := m.Server(n)
		cmd := s.Command
		if cmd == nil {
			cmd = []string{}
		}
		list = append(list, mcpServerJSON{Name: n, Transport: s.Transport(), Command: cmd, URL: s.URL})
	}
	if c.JSON {
		c.writeJSON(map[string]any{"servers": list})
		return exit.OK
	}
	if len(list) == 0 {
		fmt.Fprintf(c.Env.Stdout, "No MCP servers yet. Add them under mcp_servers in %s.\n", config.FileName)
		return exit.OK
	}
	tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SERVER\tTRANSPORT\tSTARTS")
	for _, s := range list {
		target := s.URL
		if s.Transport == "stdio" {
			target = strings.Join(s.Command, " ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Name, s.Transport, target)
	}
	tw.Flush()
	return exit.OK
}

// arguments reads the arguments from a tool's input schema, sorted by name.
func arguments(schema map[string]any) []mcpArgument {
	props, _ := schema["properties"].(map[string]any)
	required := map[string]bool{}
	if req, ok := schema["required"].([]any); ok {
		for _, r := range req {
			if s, ok := r.(string); ok {
				required[s] = true
			}
		}
	}
	args := []mcpArgument{}
	for name, p := range props {
		pm, _ := p.(map[string]any)
		desc, _ := pm["description"].(string)
		args = append(args, mcpArgument{Name: name, Type: schemaTypeName(pm["type"]), Required: required[name], Description: desc})
	}
	sort.Slice(args, func(i, j int) bool { return args[i].Name < args[j].Name })
	return args
}

// runMCPServe serves OnQ's workflows and run history as an MCP server over
// stdio (stdin/stdout). Nothing except protocol frames is written to stdout;
// errors go to stderr. Runs behave like `onq run` and `onq rerun` and may run
// beside a live `onq serve` on the same data folder.
func runMCPServe(c *Context) int {
	if _, code := c.workflowFiles(); code != exit.OK {
		return code
	}
	if _, err := config.Load(c.DataDir()); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Invalid
	}
	if _, code := c.Secrets(); code != exit.OK {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	backend := mcpserver.NewFolderBackend(mcpserver.FolderOptions{
		DataDir:     c.DataDir(),
		LoadSecrets: c.loadSecrets,
		Clock:       c.clock(),
		RunContext:  ctx,
		StepContext: func(sctx context.Context, sec secrets.Store) (context.Context, func(), error) {
			outCtx, m, err := c.loadStepContext(sctx, sec)
			if err != nil {
				return nil, nil, err
			}
			return outCtx, func() { m.Close() }, nil
		},
	})
	srv := mcpserver.NewServer(backend, c.Env.Version)
	transport := &sdk.IOTransport{
		Reader: io.NopCloser(c.Env.Stdin),
		Writer: nopWriteCloser{c.Env.Stdout},
	}
	err := srv.Run(ctx, transport)
	backend.Wait()
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(c.Env.Stderr, "onq: mcp serve: %v\n", err)
		return exit.Error
	}
	return exit.OK
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// schemaTypeName prints a JSON Schema type: "string", "string or null", "any".
func schemaTypeName(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var parts []string
		for _, e := range t {
			if s, ok := e.(string); ok {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " or ")
		}
	}
	return "any"
}
