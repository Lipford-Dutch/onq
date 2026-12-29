package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

// guideTable reads the first column (and the second) of the table under
// heading in docs/AGENTS-GUIDE.md.
func guideTable(t *testing.T, heading string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "AGENTS-GUIDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), "\n"+heading+"\n")
	if !ok {
		t.Fatalf("AGENTS-GUIDE.md has no %q", heading)
	}
	row := regexp.MustCompile("^\\| `([^`]+)` \\| ([^|]*)\\|")
	got := map[string]string{}
	started := false
	for _, line := range strings.Split(rest, "\n") {
		if !strings.HasPrefix(line, "|") {
			if started {
				break
			}
			continue
		}
		started = true
		if m := row.FindStringSubmatch(line); m != nil {
			got[m[1]] = strings.TrimSpace(m[2])
		}
	}
	return got
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestAgentsGuideListsTheServer checks that docs/AGENTS-GUIDE.md lists
// every tool, resource and prompt the MCP server has, and nothing else, and
// that the scope it gives each tool is the one the tool asks for.
func TestAgentsGuideListsTheServer(t *testing.T) {
	data := t.TempDir()
	cs := connectInMemory(t, testFolderBackend(FolderOptions{DataDir: data}))
	ctx := context.Background()

	var tools, resources, prompts []string
	args := map[string]map[string]any{} // each tool's required arguments, filled in
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		tools = append(tools, tool.Name)
		raw, _ := json.Marshal(tool.InputSchema)
		var schema struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Type any `json:"type"`
			} `json:"properties"`
		}
		_ = json.Unmarshal(raw, &schema)
		args[tool.Name] = map[string]any{}
		for _, k := range schema.Required {
			if schema.Properties[k].Type == "integer" {
				args[tool.Name][k] = 1
			} else {
				args[tool.Name][k] = "x"
			}
		}
	}
	for r, err := range cs.Resources(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		resources = append(resources, r.URI)
	}
	for r, err := range cs.ResourceTemplates(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		resources = append(resources, r.URITemplate)
	}
	for p, err := range cs.Prompts(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		prompts = append(prompts, p.Name)
	}
	docTools := guideTable(t, "### Tools")
	for _, c := range []struct {
		what   string
		server []string
		doc    []string
	}{
		{"tools", tools, keys(docTools)},
		{"resources", resources, keys(guideTable(t, "### Resources"))},
		{"prompts", prompts, keys(guideTable(t, "### Prompts"))},
	} {
		sort.Strings(c.server)
		if !slices.Equal(c.server, c.doc) {
			t.Errorf("%s: the server has %v, AGENTS-GUIDE.md lists %v", c.what, c.server, c.doc)
		}
	}

	// A read token gets past the scope check of exactly the tools the
	// guide marks read.
	e := newHTTPEnv(t, secrets.Map{})
	rd := e.token("rd", nil, tokens.ScopeRead)
	for name, scope := range docTools {
		_, errText := e.tool(rd, name, args[name])
		forbidden := strings.Contains(errText, "lacks required scope")
		if forbidden != (scope != "read") {
			t.Errorf("%s: the guide says %s; a read token gets %q", name, scope, errText)
		}
	}
}
