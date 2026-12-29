package api

import (
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

//go:embed openapi.json
var openapiSpec []byte

// OpenAPISpec returns the embedded OpenAPI 3.1.0 JSON specification bytes.
func OpenAPISpec() []byte { return openapiSpec }

func (h *Handler) handleOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(openapiSpec)
}

// HandleLLMsTxt serves GET /llms.txt with zero PII and zero instance secrets/workflow names.
func (h *Handler) HandleLLMsTxt(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	fmt.Fprintf(w, `# OnQ

Self-hosted workflow automation in one binary.

## Agent & API Discovery
- Service metadata: /.well-known/onq.json
- OpenAPI 3.1 spec: /api/v1/openapi.json
- Instance handbook (requires Bearer token with read scope): /api/v1/skill.md
- Streamable HTTP MCP server (requires Bearer token): POST /mcp

## Authentication
Send Authorization: Bearer <token> using a scoped token created with "onq tokens create" or on /tokens.
Scopes: read, run, edit, admin.
`)
}

// HandleWellKnown serves GET /.well-known/onq.json with zero PII and zero secret/workflow names.
func (h *Handler) HandleWellKnown(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeJSON(w, http.StatusOK, map[string]any{
		"name":    "onq",
		"version": h.opts.Version,
		"api": map[string]any{
			"base":    "/api/v1",
			"openapi": "/api/v1/openapi.json",
			"skill":   "/api/v1/skill.md",
			"events":  "/api/v1/events",
		},
		"mcp": map[string]any{
			"endpoint":  "/mcp",
			"transport": "streamable-http",
			"enabled":   h.opts.Auth != nil && h.opts.Auth.Enabled(),
		},
		"auth": map[string]any{
			"schemes": []string{"bearer"},
			"scopes":  []string{"read", "run", "edit", "admin"},
		},
	})
}

func (h *Handler) handleHealth(w http.ResponseWriter, _ *http.Request, _ tokens.Principal) {
	sh := h.opts.Service.Health()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"version":     h.opts.Version,
		"workflows":   sh.Workflows,
		"paused":      sh.Paused,
		"invalid":     sh.Invalid,
		"poll_errors": sh.PollErrors,
		"running":     h.opts.Service.Runner().Running(),
	})
}

func (h *Handler) handleListSecrets(w http.ResponseWriter, _ *http.Request, _ tokens.Principal) {
	names := []string{}
	if h.opts.Service != nil {
		names = h.opts.Service.Secrets().Names()
	}
	if names == nil {
		names = []string{}
	}
	sort.Strings(names)
	// Names ONLY. Secret values are never returned.
	writeJSON(w, http.StatusOK, map[string]any{"secrets": names})
}

func (h *Handler) handleListMCPServers(w http.ResponseWriter, _ *http.Request, _ tokens.Principal) {
	out := ListMCPServers(h.opts.MCPServers, h.redactor())
	writeJSON(w, http.StatusOK, map[string]any{"servers": out})
}

type MCPServerSummary struct {
	Name      string   `json:"name"`
	Transport string   `json:"transport"`
	Command   []string `json:"command,omitempty"`
	URL       string   `json:"url,omitempty"`
}

// ListMCPServers returns the sorted, redacted configuration for REST and MCP.
func ListMCPServers(servers map[string]config.MCPServer, red *secrets.Redactor) []MCPServerSummary {
	names := slices.Sorted(maps.Keys(servers))
	out := make([]MCPServerSummary, 0, len(names))
	for _, n := range names {
		s := servers[n]
		cmd := make([]string, len(s.Command))
		for i, c := range s.Command {
			cmd[i] = red.String(c)
		}
		out = append(out, MCPServerSummary{
			Name:      n,
			Transport: s.Transport(),
			Command:   cmd,
			URL:       red.String(s.URL),
		})
	}
	return out
}

func (h *Handler) handleListMCPTools(w http.ResponseWriter, r *http.Request, _ tokens.Principal) {
	name := r.PathValue("name")
	if _, ok := h.opts.MCPServers[name]; !ok {
		writeProblem(w, http.StatusNotFound, "NOT_FOUND", "MCP server not found", fmt.Sprintf("MCP server %q is not configured", name), nil)
		return
	}
	if h.opts.MCP == nil {
		writeProblem(w, http.StatusServiceUnavailable, "UNAVAILABLE", "MCP manager unavailable", "MCP client manager is not available", nil)
		return
	}
	tools, err := h.opts.MCP.Tools(r.Context(), name)
	if err != nil {
		writeProblem(w, http.StatusBadGateway, "MCP_ERROR", "Failed to list MCP tools", h.redactor().String(err.Error()), nil)
		return
	}
	type toolItem struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		InputSchema map[string]any `json:"input_schema,omitempty"`
	}
	red := h.redactor()
	list := make([]toolItem, 0, len(tools))
	for _, t := range tools {
		list = append(list, toolItem{
			Name:        t.Name,
			Description: red.String(t.Description),
			InputSchema: t.InputSchema,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"server": name, "tools": list})
}

func (h *Handler) handleListAgents(w http.ResponseWriter, _ *http.Request, _ tokens.Principal) {
	out := ListAgents(h.opts.Agents, h.redactor())
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

type AgentSummary struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Protocol string   `json:"protocol,omitempty"`
	Command  []string `json:"command,omitempty"`
	URL      string   `json:"url,omitempty"`
	Model    string   `json:"model,omitempty"`
}

// ListAgents returns the sorted, redacted configuration for REST and MCP.
func ListAgents(agents map[string]config.Agent, red *secrets.Redactor) []AgentSummary {
	names := slices.Sorted(maps.Keys(agents))
	out := make([]AgentSummary, 0, len(names))
	for _, n := range names {
		a := agents[n]
		cmd := make([]string, len(a.Command))
		for i, c := range a.Command {
			cmd[i] = red.String(c)
		}
		out = append(out, AgentSummary{
			Name:     n,
			Kind:     a.Kind(),
			Protocol: a.Protocol,
			Command:  cmd,
			URL:      red.String(a.URL),
			Model:    a.Model,
		})
	}
	return out
}

func (h *Handler) handleListTokens(w http.ResponseWriter, _ *http.Request, _ tokens.Principal) {
	if h.opts.Tokens == nil {
		writeJSON(w, http.StatusOK, map[string]any{"tokens": []tokens.Token{}})
		return
	}
	list := h.opts.Tokens.Current().List()
	if list == nil {
		list = []tokens.Token{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": list})
}

func (h *Handler) handleCreateToken(w http.ResponseWriter, r *http.Request, p tokens.Principal) {
	if h.opts.Tokens == nil {
		writeProblem(w, http.StatusServiceUnavailable, "UNAVAILABLE", "Token store unavailable", "token management is not enabled", nil)
		return
	}
	var body struct {
		Name      string         `json:"name"`
		Scopes    []tokens.Scope `json:"scopes"`
		Workflows []string       `json:"workflows"`
		ExpiresAt string         `json:"expires_at"`
	}
	if err := h.decodeBody(r, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, "INVALID_JSON", "Invalid JSON", err.Error(), nil)
		return
	}
	var exp *time.Time
	if strings.TrimSpace(body.ExpiresAt) != "" {
		t, err := time.Parse(time.RFC3339, body.ExpiresAt)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid expires_at", "expires_at must be RFC3339", nil)
			return
		}
		exp = &t
	}
	var created tokens.Token
	var plaintext string
	_, err := h.opts.Tokens.Update(func(s *tokens.Set) error {
		var err error
		created, plaintext, err = s.Add(tokens.CreateOptions{
			Name:      body.Name,
			Scopes:    body.Scopes,
			Workflows: body.Workflows,
			ExpiresAt: exp,
			CreatedBy: p.FiredBy(),
			Now:       h.opts.Now(),
		})
		return err
	})
	if err != nil {
		if errors.Is(err, tokens.ErrExists) {
			writeProblem(w, http.StatusConflict, "ALREADY_EXISTS", "Token exists", err.Error(), nil)
			return
		}
		writeProblem(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Invalid token", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":     created,
		"plaintext": plaintext,
	})
}

func (h *Handler) handleRevokeToken(w http.ResponseWriter, r *http.Request, _ tokens.Principal) {
	if h.opts.Tokens == nil {
		writeProblem(w, http.StatusServiceUnavailable, "UNAVAILABLE", "Token store unavailable", "token management is not enabled", nil)
		return
	}
	id := r.PathValue("id")
	var revoked tokens.Token
	_, err := h.opts.Tokens.Update(func(s *tokens.Set) error {
		var err error
		revoked, err = s.Revoke(id)
		return err
	})
	if errors.Is(err, tokens.ErrNotFound) {
		writeProblem(w, http.StatusNotFound, "NOT_FOUND", "Token not found", fmt.Sprintf("no token %q", id), nil)
		return
	}
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "INTERNAL", "Failed to revoke token", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      revoked.ID,
		"name":    revoked.Name,
		"revoked": true,
	})
}

func (h *Handler) handleSkillMD(w http.ResponseWriter, _ *http.Request, p tokens.Principal) {
	var b strings.Builder
	red := h.redactor()
	fmt.Fprintf(&b, "# OnQ Instance Handbook (v%s)\n\n", h.opts.Version)
	b.WriteString("Use this guide to inspect, author, validate, and run OnQ workflows on this instance.\n\n")
	b.WriteString("## Endpoints\n")
	b.WriteString("- REST API: `/api/v1` (OpenAPI 3.1: `/api/v1/openapi.json`)\n")
	b.WriteString("- MCP Streamable HTTP: `POST /mcp`\n")
	b.WriteString("- Event stream (pull or SSE): `GET /api/v1/events?after=<seq>`\n\n")

	b.WriteString("## Your Token\n")
	writeTokenLimits(&b, p)

	b.WriteString("\n## Workflows on This Instance\n")
	loaded := h.opts.Service.Loaded()
	wfCount := 0
	for _, l := range loaded {
		slug := workflow.Slug(l.File)
		if !p.AllowsWorkflow(slug) {
			continue
		}
		wfCount++
		state := "enabled"
		name := slug
		trig := ""
		if l.Workflow != nil {
			if !l.Workflow.Enabled() {
				state = "paused"
			}
			name = red.String(l.Workflow.Name)
			trig = l.Workflow.Trigger.Kind
		}
		fmt.Fprintf(&b, "- `%s` (%s, trigger: %s, %s)\n", slug, name, trig, state)
	}
	if wfCount == 0 {
		b.WriteString("- *(none yet)*\n")
	}

	b.WriteString("\n## Available Secret Names (values are never exposed)\n")
	secNames := h.opts.Service.Secrets().Names()
	sort.Strings(secNames)
	if len(secNames) == 0 {
		b.WriteString("- *(none configured)*\n")
	} else {
		for _, n := range secNames {
			fmt.Fprintf(&b, "- `${secrets.%s}`\n", n)
		}
	}

	b.WriteString("\n## Configured MCP Servers\n")
	if len(h.opts.MCPServers) == 0 {
		b.WriteString("- *(none configured)*\n")
	} else {
		names := slices.Sorted(maps.Keys(h.opts.MCPServers))
		for _, n := range names {
			fmt.Fprintf(&b, "- `%s` (%s) — inspect tools at `GET /api/v1/mcp-servers/%s/tools`\n", n, h.opts.MCPServers[n].Transport(), n)
		}
	}

	b.WriteString("\n## Configured Agents\n")
	if len(h.opts.Agents) == 0 {
		b.WriteString("- *(none configured)*\n")
	} else {
		names := slices.Sorted(maps.Keys(h.opts.Agents))
		for _, n := range names {
			a := h.opts.Agents[n]
			fmt.Fprintf(&b, "- `%s` (%s", n, a.Kind())
			if a.Model != "" {
				fmt.Fprintf(&b, ", model: %s", a.Model)
			}
			b.WriteString(")\n")
		}
	}

	b.WriteString("\n## Workflow Format\n\n")
	b.WriteString(FormatGuide(h.docsURL()))

	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}

func (h *Handler) docsURL() string {
	if h.opts.DocsURL == "" {
		return config.DefaultDocsURL
	}
	return h.opts.DocsURL
}

// writeTokenLimits says what p may do, and what a workflow list limits.
func writeTokenLimits(b *strings.Builder, p tokens.Principal) {
	scopes := make([]string, len(p.Scopes))
	for i, s := range p.Scopes {
		scopes[i] = string(s)
	}
	fmt.Fprintf(b, "- Scopes: %s. `read` reads and validates; `run` also runs, reruns and cancels, and starts configured MCP servers (`GET /api/v1/mcp-servers/{name}/tools`, validating with `online: true`); `edit` also writes, deletes, pauses and resumes workflows; `admin` also manages tokens.\n", code(scopes))
	list := p.WorkflowFilter()
	if list == nil {
		b.WriteString("- Workflows: all.\n")
		return
	}
	fmt.Fprintf(b, "- Workflows: only %s. Any other workflow, and its runs, answers 404 as if it did not exist; lists and the event stream leave them out (events of no workflow stay). Creating a workflow outside the list is refused (403), and so is writing an `on.run` trigger that watches a workflow outside it, or every workflow.\n", code(list))
}
