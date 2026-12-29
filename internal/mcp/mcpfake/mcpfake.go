// Package mcpfake is a small MCP server for tests: a few tools with known
// behaviour, served over stdio by the fakemcp program or over streamable
// HTTP by Handler.
package mcpfake

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TokenHeader is the header the needs_header tool wants.
const TokenHeader = "X-Fake-Token"

// Fake counts what its servers see.
type Fake struct {
	// OnHandshake, when set, is called once per client connection: the
	// SDK's client opens every connection with server/discover, then falls
	// back to initialize where needed (over HTTP it sends both).
	OnHandshake func()
	// OnSleep, when set, is called when the sleep tool starts to sleep.
	OnSleep func()
	// Exit, when set, is what the exit tool calls; without it the tool fails.
	Exit func()

	mu         sync.Mutex
	handshakes int
	lastToken  string
	flakyCalls int
}

// Handshakes is how many sessions were started.
func (f *Fake) Handshakes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.handshakes
}

// LastToken is the TokenHeader value needs_header last saw.
func (f *Fake) LastToken() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastToken
}

// Handler serves the fake over streamable HTTP.
func (f *Fake) Handler() http.Handler {
	s := f.Server()
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil)
}

func schema(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func text(s string) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: s}}}
}

func toolError(s string) *sdk.CallToolResult {
	r := text(s)
	r.IsError = true
	return r
}

// Server returns the MCP server with the fake's tools.
func (f *Fake) Server() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "fakemcp", Version: "1"}, nil)
	s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			res, err := next(ctx, method, req)
			if method == "server/discover" {
				f.mu.Lock()
				f.handshakes++
				f.mu.Unlock()
				if f.OnHandshake != nil {
					f.OnHandshake()
				}
			}
			return res, err
		}
	})
	str := map[string]any{"type": "string", "description": "some text"}
	s.AddTool(&sdk.Tool{Name: "echo", Description: "Returns the text it is given.",
		InputSchema: schema(map[string]any{"text": str, "times": map[string]any{"type": "integer"}}, "text")},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var in struct {
				Text  string `json:"text"`
				Times int    `json:"times"`
			}
			if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
				return toolError(err.Error()), nil
			}
			out := in.Text
			for i := 1; i < in.Times; i++ {
				out += " " + in.Text
			}
			return text(out), nil
		})
	s.AddTool(&sdk.Tool{Name: "structured", Description: "Returns structured content: n and its double.",
		InputSchema: schema(map[string]any{"n": map[string]any{"type": "integer"}}, "n")},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var in struct {
				N int `json:"n"`
			}
			if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
				return toolError(err.Error()), nil
			}
			r := text(fmt.Sprintf(`{"n":%d,"double":%d}`, in.N, 2*in.N))
			r.StructuredContent = map[string]any{"n": in.N, "double": 2 * in.N}
			return r, nil
		})
	s.AddTool(&sdk.Tool{Name: "fail", Description: "Always reports an error.", InputSchema: schema(nil)},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return toolError("the tool failed on purpose"), nil
		})
	s.AddTool(&sdk.Tool{Name: "sleep", Description: "Sleeps, ignoring cancellation.",
		InputSchema: schema(map[string]any{"seconds": map[string]any{"type": "number"}}, "seconds")},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var in struct {
				Seconds float64 `json:"seconds"`
			}
			json.Unmarshal(req.Params.Arguments, &in)
			if f.OnSleep != nil {
				f.OnSleep()
			}
			time.Sleep(time.Duration(in.Seconds * float64(time.Second)))
			return text("awake"), nil
		})
	s.AddTool(&sdk.Tool{Name: "needs_header", Description: "Fails unless the " + TokenHeader + " header is sent.", InputSchema: schema(nil)},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var tok string
			if req.Extra != nil {
				tok = req.Extra.Header.Get(TokenHeader)
			}
			f.mu.Lock()
			f.lastToken = tok
			f.mu.Unlock()
			if tok == "" {
				return toolError("the " + TokenHeader + " header is missing"), nil
			}
			return text(fmt.Sprintf("got a token of %d characters", len(tok))), nil
		})
	s.AddTool(&sdk.Tool{Name: "flaky", Description: "Reports an error on its first call, then works.", InputSchema: schema(nil)},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			f.mu.Lock()
			f.flakyCalls++
			n := f.flakyCalls
			f.mu.Unlock()
			if n == 1 {
				return toolError("not yet: try again"), nil
			}
			return text(fmt.Sprintf("worked on call %d", n)), nil
		})
	s.AddTool(&sdk.Tool{Name: "exit", Description: "Exits the server in the middle of the call.", InputSchema: schema(nil)},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			if f.Exit == nil {
				return toolError("this server cannot exit"), nil
			}
			f.Exit()
			return text("unreachable"), nil
		})
	return s
}

// Build compiles the fakemcp program into dir and returns its path. Tests
// call it once from TestMain.
func Build(dir string) (string, error) {
	bin := filepath.Join(dir, "fakemcp")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, "github.com/Lipford-Dutch/onq/internal/mcp/mcpfake/fakemcp")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building fakemcp: %v\n%s", err, out)
	}
	return bin, nil
}
