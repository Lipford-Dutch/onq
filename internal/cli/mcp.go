package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/mcpserver"
	"github.com/Lipford-Dutch/onq/internal/out"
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
	parseName := "mcp"
	if len(c.Args) > 0 && (c.Args[0] == "serve" || c.Args[0] == "list") {
		parseName = "mcp " + c.Args[0]
		if c.Args[0] == "serve" && !hasHelpFlag(c.Args[1:]) {
			if code, refused := c.refuseRemoteForArgs(parseName, c.Args[1:]); refused {
				return code
			}
		}
	}
	args, err := c.Parse(parseName, nil)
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
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		srv := ""
		if len(args) == 2 {
			srv = args[1]
		}
		return c.remoteMCPList(rc, srv)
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
		c.writeCLIError(0, "NOT_FOUND", fmt.Sprintf("MCP server %q is not in %s", name, config.FileName))
		return exit.NotFound
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	tools, err := m.Tools(ctx, name)
	if err != nil {
		c.writeCLIError(0, "ERROR", err.Error())
		return exit.Error
	}
	list := []mcpToolJSON{}
	for _, t := range tools {
		list = append(list, mcpToolJSON{Name: t.Name, Description: t.Description, Arguments: arguments(t.InputSchema)})
	}
	return c.printMCPTools(name, list)
}

func (c *Context) printMCPTools(name string, list []mcpToolJSON) int {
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
		fmt.Fprintln(w, out.Line(t.Name))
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
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", column(a.Name), column(a.Type), req, oneLine(a.Description))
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
	return c.printMCPServers(list, false)
}

func (c *Context) printMCPServers(list []mcpServerJSON, remote bool) int {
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
		if remote {
			s.Name, s.Transport = column(s.Name), column(s.Transport)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Name, s.Transport, out.Line(target))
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
	if code, refused := c.refuseRemote("mcp serve"); refused {
		return code
	}
	if _, code := c.workflowFiles(); code != exit.OK {
		return code
	}
	cfg, err := config.Load(c.DataDir())
	if err != nil {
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
	if cfg.GitCommitOnSave {
		backend.Files().EnableGit(c.Env.Stderr)
	}
	srv := mcpserver.NewServer(backend, c.Env.Version)
	frames := &stdioFrames{out: c.Env.Stdout}
	transport := &drainingTransport{
		inner: &sdk.IOTransport{
			Reader: frames.reader(c.Env.Stdin),
			Writer: frames.writer(),
		},
	}
	err = srv.Run(ctx, transport)
	backend.Wait()
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(c.Env.Stderr, "onq: mcp serve: %v\n", err)
		return exit.Error
	}
	return exit.OK
}

// drainingTransport wraps an MCP transport so that EOF or a read error on
// stdin waits for responses to every JSON-RPC request already read before
// closing the connection.
type drainingTransport struct {
	inner sdk.Transport
}

func (t *drainingTransport) Connect(ctx context.Context) (sdk.Connection, error) {
	conn, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	idle := make(chan struct{})
	close(idle)
	return &drainingConn{
		Connection: conn,
		pending:    map[jsonrpc.ID]int{},
		idle:       idle,
	}, nil
}

type drainingConn struct {
	sdk.Connection
	mu      sync.Mutex
	pending map[jsonrpc.ID]int
	idle    chan struct{} // closed whenever len(pending) == 0 or closed
	closed  bool
}

func (c *drainingConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if err != nil {
		c.mu.Lock()
		idle := c.idle
		closed := c.closed
		c.mu.Unlock()
		if !closed {
			select {
			case <-idle:
			case <-ctx.Done():
			}
		}
		return nil, err
	}
	if req, ok := msg.(*jsonrpc.Request); ok && req.ID.IsValid() {
		c.mu.Lock()
		if !c.closed {
			if len(c.pending) == 0 {
				c.idle = make(chan struct{})
			}
			// The SDK answers a repeated in-flight id once, so count it once.
			c.pending[req.ID] = 1
		}
		c.mu.Unlock()
	}
	return msg, nil
}

func (c *drainingConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	err := c.Connection.Write(ctx, msg)
	if resp, ok := msg.(*jsonrpc.Response); ok && resp.ID.IsValid() {
		c.mu.Lock()
		if n := c.pending[resp.ID]; n > 1 {
			c.pending[resp.ID] = n - 1
		} else if n == 1 {
			delete(c.pending, resp.ID)
			if len(c.pending) == 0 && !c.closed {
				close(c.idle)
			}
		}
		c.mu.Unlock()
	}
	return err
}

func (c *drainingConn) Close() error {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		if len(c.pending) > 0 {
			c.pending = nil
			close(c.idle)
		}
	}
	c.mu.Unlock()
	return c.Connection.Close()
}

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
