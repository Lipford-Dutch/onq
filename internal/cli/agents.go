package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/notify"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
)

func init() { Register("agents", runAgents) }

// loadStepContext loads config.yaml and returns ctx carrying what steps need
// from it: a Manager for its MCP servers, and its agents.
func (c *Context) loadStepContext(ctx context.Context, sec secrets.Store) (context.Context, *mcp.Manager, error) {
	cfg, err := config.Load(c.DataDir())
	if err != nil {
		return nil, nil, err
	}
	ctx = steps.WithUploadDir(ctx, filepath.Join(c.DataDir(), "uploads"))
	ctx, err = notify.With(ctx, cfg, sec)
	if err != nil {
		return nil, nil, err
	}
	m := mcp.NewManager(cfg.MCPServers, sec)
	return steps.WithAgents(mcp.WithManager(ctx, m), cfg.Agents), m, nil
}

// stepContext loads config.yaml and returns ctx carrying what steps need
// from it: a Manager for its MCP servers, and its agents. It prints why and
// returns exit.Invalid when config.yaml is wrong.
func (c *Context) stepContext(ctx context.Context, sec secrets.Store) (context.Context, *mcp.Manager, int) {
	sctx, m, err := c.loadStepContext(ctx, sec)
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return nil, nil, exit.Invalid
	}
	return sctx, m, exit.OK
}

// agentJSON is one agent in `agents list --json`. Secrets show as written
// (${secrets.<name>}), never their values; env, headers and the key are
// left out.
type agentJSON struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`    // command or url
	Command []string `json:"command"` // command
	URL     string   `json:"url"`     // url
	Model   string   `json:"model"`   // url
}

// runAgents lists the agents in config.yaml.
func runAgents(c *Context) int {
	const line = "agents list [--json]"
	args, err := c.Parse("agents", nil)
	if err != nil || len(args) != 1 || args[0] != "list" {
		return usage(c, line)
	}
	if rc, isRemote, code := c.remoteClient(); code != exit.OK {
		return code
	} else if isRemote {
		return c.remoteAgentsList(rc)
	}
	cfg, err := config.Load(c.DataDir())
	if err != nil {
		c.writeCLIError(0, "INVALID", err.Error())
		return exit.Invalid
	}
	list := []agentJSON{}
	for _, n := range sortedNames(cfg.Agents) {
		a := cfg.Agents[n]
		cmd := a.Command
		if cmd == nil {
			cmd = []string{}
		}
		list = append(list, agentJSON{Name: n, Kind: a.Kind(), Command: cmd, URL: a.URL, Model: a.Model})
	}
	return c.printAgents(list, false)
}

func (c *Context) printAgents(list []agentJSON, remote bool) int {
	if c.JSON {
		c.writeJSON(map[string]any{"agents": list})
		return exit.OK
	}
	if len(list) == 0 {
		fmt.Fprintf(c.Env.Stdout, "No agents yet. OnQ needs none; to use one in an agent step, add it under agents in %s.\n", config.FileName)
		return exit.OK
	}
	tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tKIND\tRUNS\tMODEL")
	for _, a := range list {
		target, model := a.URL, a.Model
		if a.Kind == "command" {
			target, model = strings.Join(a.Command, " "), "-"
		}
		if remote {
			a.Name, a.Kind, target, model = column(a.Name), column(a.Kind), column(target), out.Line(model)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.Name, a.Kind, target, model)
	}
	tw.Flush()
	return exit.OK
}

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
