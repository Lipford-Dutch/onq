package steps

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/mcp/mcpfake"
)

// mcpContext returns a context whose Manager has the HTTP fake as "fake".
func mcpContext(t *testing.T) context.Context {
	t.Helper()
	ts := httptest.NewServer((&mcpfake.Fake{}).Handler())
	t.Cleanup(ts.Close)
	m := mcp.NewManager(map[string]config.MCPServer{"fake": {URL: ts.URL}}, nil)
	t.Cleanup(func() { m.Close() })
	return mcp.WithManager(context.Background(), m)
}

func TestMCPRun(t *testing.T) {
	ctx := mcpContext(t)
	cases := []struct {
		name    string
		in      map[string]any
		want    map[string]any
		wantErr string
	}{
		{"echo", map[string]any{"server": "fake", "tool": "echo", "arguments": map[string]any{"text": "hi", "times": int64(2)}},
			map[string]any{"content": []any{map[string]any{"type": "text", "text": "hi hi"}}, "text": "hi hi", "structured": nil, "is_error": false}, ""},
		{"structured", map[string]any{"server": "fake", "tool": "structured", "arguments": map[string]any{"n": int64(3)}},
			map[string]any{"content": []any{map[string]any{"type": "text", "text": `{"n":3,"double":6}`}}, "text": `{"n":3,"double":6}`, "structured": map[string]any{"n": int64(3), "double": int64(6)}, "is_error": false}, ""},
		{"tool error", map[string]any{"server": "fake", "tool": "fail"},
			map[string]any{"content": []any{map[string]any{"type": "text", "text": "the tool failed on purpose"}}, "text": "the tool failed on purpose", "structured": nil, "is_error": true}, "the tool failed on purpose"},
		{"tool error allow_failure", map[string]any{"server": "fake", "tool": "fail", "allow_failure": true},
			map[string]any{"content": []any{map[string]any{"type": "text", "text": "the tool failed on purpose"}}, "text": "the tool failed on purpose", "structured": nil, "is_error": true}, ""},
		{"arguments not a map", map[string]any{"server": "fake", "tool": "echo", "arguments": "x"}, nil, "arguments: must be a map, got text"},
		{"unknown server", map[string]any{"server": "nope", "tool": "echo"}, nil, `MCP server "nope" is not in config.yaml`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := MCP{}.Run(ctx, c.in)
			if c.wantErr != "" {
				if err == nil || err.Error() != c.wantErr && !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("error %v, want %q", err, c.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if c.want != nil && !reflect.DeepEqual(out, c.want) {
				t.Errorf("output %#v\nwant %#v", out, c.want)
			}
		})
	}
	if _, err := (MCP{}).Run(context.Background(), map[string]any{"server": "fake", "tool": "echo"}); err == nil || !strings.Contains(err.Error(), "no MCP servers") {
		t.Errorf("without a manager: %v", err)
	}
}

func TestMCPCheck(t *testing.T) {
	expr := &Node{Kind: ScalarNode, Value: "${x}", Expr: struct{}{}, ExprType: Text, Line: 3}
	cases := []struct {
		name string
		cfg  *Node
		want []string
	}{
		{"ok", mapNode("server", lit("fake"), "tool", lit("echo")), nil},
		{"not a map", lit("fake"), []string{": must be a map"}},
		{"no tool", mapNode("server", lit("fake")), []string{"tool: is required"}},
		{"tool expression", mapNode("server", lit("fake"), "tool", expr), []string{"tool: cannot hold an expression; write the tool's name"}},
		{"arguments list", mapNode("server", lit("fake"), "tool", lit("echo"), "arguments", &Node{Kind: ListNode}), []string{"arguments: must be a map, not a list"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, e := range (MCP{}).Check(c.cfg) {
				got = append(got, e.Field+": "+e.Message)
			}
			if len(got) != len(c.want) {
				t.Fatalf("errors %q, want %q", got, c.want)
			}
			for i := range got {
				if !strings.HasPrefix(got[i], c.want[i]) {
					t.Errorf("error %q, want %q", got[i], c.want[i])
				}
			}
		})
	}
}

func lit(s string) *Node { return &Node{Kind: ScalarNode, Value: s, Line: 2} }

// mapNode builds a map node from key, value pairs.
func mapNode(kv ...any) *Node {
	n := &Node{Kind: MapNode, Map: map[string]*Node{}, Line: 1}
	for i := 0; i < len(kv); i += 2 {
		k := kv[i].(string)
		n.Keys = append(n.Keys, k)
		n.Map[k] = kv[i+1].(*Node)
	}
	return n
}
