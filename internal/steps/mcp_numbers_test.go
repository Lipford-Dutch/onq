package steps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/mcp"
)

// A tool's structured content keeps whole numbers past 2^53 exact, and 3.0
// and 1e2 still read as whole numbers.
func TestMCPStructuredNumbers(t *testing.T) {
	s := sdk.NewServer(&sdk.Implementation{Name: "numbers", Version: "1"}, nil)
	var raw json.RawMessage
	s.AddTool(&sdk.Tool{Name: "get", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{}, StructuredContent: raw}, nil
		})
	ts := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil))
	defer ts.Close()
	m := mcp.NewManager(map[string]config.MCPServer{"n": {URL: ts.URL}}, nil)
	defer m.Close()
	raw = json.RawMessage(`{"id":9007199254740993,"list":[-9007199254740993,3.0,1e2,9007199254740993.0,9.007199254740993e15,1.5,18446744073709551615]}`)
	out, err := MCP{}.Run(mcp.WithManager(context.Background(), m), map[string]any{"server": "n", "tool": "get"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": int64(9007199254740993),
		"list": []any{int64(-9007199254740993), int64(3), int64(100), int64(9007199254740993), int64(9007199254740993), 1.5, 18446744073709551615.0}}
	if got := out.(map[string]any)["structured"]; !reflect.DeepEqual(got, want) {
		t.Errorf("structured is %#v\nwant %#v", got, want)
	}
}
