package steps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/mcp"
)

func init() { Register("mcp", MCP{}) }

// MCP is the mcp step kind: call a tool on a server named in config.yaml.
// The servers come from the mcp.Manager in the run's context.
type MCP struct{}

var mcpFields = map[string]Field{
	"server":        {Type: Text, Required: true},
	"tool":          {Type: Text, Required: true},
	"arguments":     {Type: Map},
	"allow_failure": {Type: Bool},
}

// Check validates an mcp step's config: server and tool are written out,
// arguments is a map.
func (MCP) Check(cfg *Node) []FieldError {
	errs := CheckMap(cfg, mcpFields)
	if cfg.Kind != MapNode {
		return errs
	}
	for _, k := range []string{"server", "tool"} {
		if n, ok := cfg.Map[k]; ok && n.Expr != nil {
			errs = append(errs, errorf(k, n.Line, "cannot hold an expression; write the %s's name", k))
		}
	}
	if n, ok := cfg.Map["allow_failure"]; ok && n.Expr != nil {
		errs = append(errs, errorf("allow_failure", n.Line, "cannot hold an expression; write true or false"))
	}
	return errs
}

// Outputs declares what an mcp step gives.
func (MCP) Outputs() map[string]Type {
	return map[string]Type{"content": List, "text": Text, "structured": Any, "is_error": Bool}
}

// Run calls the tool. A result the tool marks as an error fails the step
// with the tool's text as the error.
func (MCP) Run(ctx context.Context, raw any) (any, error) {
	in, err := asInput(raw)
	if err != nil {
		return nil, err
	}
	server, err := in.text("server")
	if err != nil {
		return nil, err
	}
	tool, err := in.text("tool")
	if err != nil {
		return nil, err
	}
	allowFailure, err := in.boolean("allow_failure")
	if err != nil {
		return nil, err
	}
	var args map[string]any
	if v, ok := in.m["arguments"]; ok && v != nil {
		if args, ok = v.(map[string]any); !ok {
			return nil, fmt.Errorf("arguments: must be a map, got %s", typeWord(v))
		}
	}
	m := mcp.FromContext(ctx)
	if m == nil {
		return nil, errors.New("no MCP servers are set up for this run")
	}
	res, err := m.Call(ctx, server, tool, args)
	if err != nil {
		return nil, err
	}
	content, err := DecodeJSON(bytes.NewReader(res.Content))
	if err != nil {
		return nil, fmt.Errorf("MCP server %q: reading the content: %v", server, err)
	}
	var structured any
	if res.Structured != nil {
		if structured, err = DecodeJSON(bytes.NewReader(res.Structured)); err != nil {
			return nil, fmt.Errorf("MCP server %q: reading the structured content: %v", server, err)
		}
	}
	out := map[string]any{"content": content, "text": res.Text, "structured": structured, "is_error": res.IsError}
	if res.IsError && !allowFailure {
		if res.Text == "" {
			return out, fmt.Errorf("tool %q reported an error with no text", tool)
		}
		return out, errors.New(res.Text)
	}
	return out, nil
}

// Link checks the step against config.yaml: the server is there and the
// secrets it uses are defined. Online, it also asks the server for the
// tool and checks the arguments against the tool's input schema.
func (MCP) Link(ctx context.Context, cfg *Node, online bool) []FieldError {
	m := mcp.FromContext(ctx)
	if m == nil || cfg.Kind != MapNode {
		return nil
	}
	sn, ok := cfg.Map["server"]
	if !ok {
		return nil
	}
	server, lit := sn.Literal()
	if !lit {
		return nil
	}
	if _, ok := m.Server(server); !ok {
		names := m.Names()
		if len(names) == 0 {
			return []FieldError{errorf("server", sn.Line, "MCP server %q is not in %s; add it under mcp_servers", server, config.FileName)}
		}
		return []FieldError{errorf("server", sn.Line, "MCP server %q is not in %s%s; the servers are %s", server, config.FileName, Suggest(server, names), JoinWords(names, "and"))}
	}
	var errs []FieldError
	for _, s := range m.MissingSecrets(server) {
		errs = append(errs, errorf("server", sn.Line, "MCP server %q uses secret %q, which is not defined", server, s))
	}
	tn, ok := cfg.Map["tool"]
	if !online || len(errs) > 0 || !ok {
		return errs
	}
	tool, lit := tn.Literal()
	if !lit {
		return nil
	}
	tools, err := m.Tools(ctx, server)
	if err != nil {
		return []FieldError{errorf("server", sn.Line, "%v", err)}
	}
	var names []string
	for _, t := range tools {
		names = append(names, t.Name)
		if t.Name == tool {
			return checkArguments(cfg, t.InputSchema)
		}
	}
	return []FieldError{errorf("tool", tn.Line, "MCP server %q has no tool %q%s; its tools are %s", server, tool, Suggest(tool, names), JoinWords(names, "and"))}
}

// checkArguments checks the literal parts of arguments against a JSON
// Schema object: required names present, no unknown name when the schema
// forbids them, and types where they are known before a run.
func checkArguments(cfg *Node, schema map[string]any) []FieldError {
	args, ok := cfg.Map["arguments"]
	if ok && (args.Kind != MapNode || args.Expr != nil) {
		return nil // one expression for the whole map; checked when it runs
	}
	line := cfg.Line
	var keys []string
	if ok {
		line, keys = args.Line, args.Keys
	}
	props, _ := schema["properties"].(map[string]any)
	var names []string
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)
	var errs []FieldError
	if req, ok := schema["required"].([]any); ok {
		for _, r := range req {
			if name, ok := r.(string); ok && !containsKey(keys, name) {
				errs = append(errs, errorf("arguments", line, "argument %q is required", name))
			}
		}
	}
	closed := schema["additionalProperties"] == false
	for _, k := range keys {
		n := args.Map[k]
		p, known := props[k].(map[string]any)
		if !known {
			if closed {
				errs = append(errs, errorf("arguments."+k, n.Line, "unknown argument %q%s; the tool takes %s", k, Suggest(k, names), JoinWords(names, "and")))
			}
			continue
		}
		if t, ok := schemaType(p["type"]); ok {
			errs = append(errs, CheckType("arguments."+k, n, t)...)
		}
	}
	return errs
}

// schemaType maps a JSON Schema type to a Type. A list of types, or a type
// OnQ does not know, is not checked.
func schemaType(v any) (Type, bool) {
	s, ok := v.(string)
	if !ok {
		return Any, false
	}
	switch s {
	case "string":
		return Text, true
	case "integer", "number":
		return Float, true
	case "boolean":
		return Bool, true
	case "object":
		return Map, true
	case "array":
		return List, true
	}
	return Any, false
}

func containsKey(keys []string, k string) bool {
	for _, e := range keys {
		if e == k {
			return true
		}
	}
	return false
}
