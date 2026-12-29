// Package mcpserver exposes OnQ's workflows and run history as an MCP server,
// over stdio (`onq mcp serve`) and over stateless streamable HTTP (`POST /mcp`).
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/api"
	"github.com/Lipford-Dutch/onq/internal/config"
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/mcp"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/triggers"
	"github.com/Lipford-Dutch/onq/internal/wfiles"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

const (
	defaultRunsLimit = 20
	maxRunsLimit     = 100
)

// Backend supplies workflow files, execution and history to the MCP server.
// ServedBackend adapts a live `onq serve`; FolderBackend operates directly on
// a data folder for `onq mcp serve`.
type Backend interface {
	Files() *wfiles.Store
	ListWorkflows(ctx context.Context) ([]WorkflowSummary, error)
	AfterChange()
	RunWorkflow(ctx context.Context, slug string, payload any, rerun *Rerun) (RunResult, error)
	DryRun(ctx context.Context, slug string, payload any) (*engine.DryRunResult, error)
	ListRuns(f store.Filter) ([]store.Run, error)
	GetRun(id int64) (*store.Run, error)
	Redactor() (*secrets.Redactor, error)
	CancelRun(id int64, by string) (bool, error)
	WaitRun(ctx context.Context, runID int64, timeoutMS int) (*store.Run, bool)
	IdempotencyDB() (*store.DB, func(), error)
	SecretNames() ([]string, error)
	MCPServers() (map[string]config.MCPServer, error)
	ListMCPTools(ctx context.Context, server string) ([]mcp.Tool, error)
	Agents() (map[string]config.Agent, error)
	Health(version string) HealthInfo
	DocsURL() string
}

// WorkflowSummary matches `onq list --json`.
type WorkflowSummary struct {
	Slug    string `json:"slug"`
	File    string `json:"file"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Trigger string `json:"trigger"`
	Detail  string `json:"detail"`
	Steps   int    `json:"steps"`
	Valid   bool   `json:"valid"`
}

// RunResult is returned by run_workflow and rerun.
type RunResult struct {
	RunID     int64      `json:"run_id"`
	Workflow  string     `json:"workflow"`
	Status    string     `json:"status"`
	Error     string     `json:"error,omitempty"`
	RerunOf   *int64     `json:"rerun_of,omitempty"`
	Completed *bool      `json:"completed,omitempty"`
	Run       *RunDetail `json:"run,omitempty"`
}

// RunSummary matches `onq runs --json`.
type RunSummary struct {
	ID           int64   `json:"id"`
	Workflow     string  `json:"workflow"`
	WorkflowHash string  `json:"workflow_hash,omitempty"`
	Trigger      string  `json:"trigger"`
	Status       string  `json:"status"`
	Started      string  `json:"started"`
	Finished     *string `json:"finished"`
	DurationMS   *int64  `json:"duration_ms"`
	Error        string  `json:"error"`
	RerunOf      *int64  `json:"rerun_of"`
	FiredBy      string  `json:"fired_by,omitempty"`
}

// AttemptSummary matches one step attempt in `onq show --json`.
type AttemptSummary struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Attempt    int    `json:"attempt"`
	Attempts   int    `json:"attempts"`
	Stopped    bool   `json:"stopped"`
	Started    string `json:"started"`
	DurationMS int64  `json:"duration_ms"`
	Input      any    `json:"input,omitempty"`
	Output     any    `json:"output,omitempty"`
	Error      string `json:"error"`
}

// RunDetail matches `onq show --json`.
type RunDetail struct {
	RunSummary
	WorkflowYAML string           `json:"workflow_yaml,omitempty"`
	CancelledBy  any              `json:"cancelled_by,omitempty"` // a cancelled run only: who, or null when nobody is known
	Payload      any              `json:"payload,omitempty"`
	Steps        []AttemptSummary `json:"steps"`
}

// Tool input and output types.

type emptyInput struct{}

type listWorkflowsOutput struct {
	Workflows []WorkflowSummary `json:"workflows"`
}

type readWorkflowInput struct {
	Slug string `json:"slug" jsonschema:"Workflow slug (file name without .yaml)"`
}

type readWorkflowOutput struct {
	Slug string `json:"slug"`
	File string `json:"file"`
	Text string `json:"text"`
	Hash string `json:"hash"`
}

type validateWorkflowInput struct {
	Slug   string `json:"slug,omitempty" jsonschema:"Optional workflow slug used in error messages (without .yaml)"`
	Text   string `json:"text" jsonschema:"Workflow YAML text to validate"`
	Online bool   `json:"online,omitempty" jsonschema:"When true, also check MCP server tools and argument schemas online; this starts the servers and needs the run scope"`
}

type validateWorkflowOutput struct {
	OK       bool             `json:"ok"`
	File     string           `json:"file"`
	Errors   []workflow.Error `json:"errors"`
	Messages []string         `json:"messages"`
}

type writeWorkflowInput struct {
	Slug         string `json:"slug" jsonschema:"Workflow slug (file name without .yaml)"`
	Text         string `json:"text" jsonschema:"Complete workflow YAML text"`
	ExpectedHash string `json:"expected_hash,omitempty" jsonschema:"Optional SHA-256 hash from read_workflow; refuses to overwrite if the file changed on disk"`
}

type writeWorkflowOutput struct {
	Slug string            `json:"slug"`
	File string            `json:"file"`
	Hash string            `json:"hash"`
	Git  *wfiles.GitResult `json:"git,omitempty" jsonschema:"What git_commit_on_save did (committed with hash, skipped or failed with reason); absent when it is off"`
}

type deleteWorkflowInput struct {
	Slug string `json:"slug" jsonschema:"Workflow slug to delete (file name without .yaml)"`
}

type deleteWorkflowOutput struct {
	Slug    string            `json:"slug"`
	Deleted bool              `json:"deleted"`
	Git     *wfiles.GitResult `json:"git,omitempty" jsonschema:"What git_commit_on_save did; absent when it is off"`
}

type toggleWorkflowInput struct {
	Slug string `json:"slug" jsonschema:"Workflow slug (file name without .yaml)"`
}

type toggleWorkflowOutput struct {
	Slug    string            `json:"slug"`
	Enabled bool              `json:"enabled"`
	Hash    string            `json:"hash"`
	Git     *wfiles.GitResult `json:"git,omitempty" jsonschema:"What git_commit_on_save did; absent when it is off"`
}

type runWorkflowInput struct {
	Slug           string `json:"slug" jsonschema:"Workflow slug (file name without .yaml)"`
	Payload        any    `json:"payload,omitempty" jsonschema:"Optional JSON trigger payload (defaults to {})"`
	Wait           bool   `json:"wait,omitempty" jsonschema:"When true, wait for the run to complete up to wait_timeout_ms"`
	WaitTimeoutMS  int    `json:"wait_timeout_ms,omitempty" jsonschema:"Maximum time in milliseconds to wait when wait=true (default 30000)"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"Optional idempotency key (24h TTL) to prevent duplicate runs"`
}

type dryRunInput struct {
	Slug    string `json:"slug" jsonschema:"Workflow slug (file name without .yaml)"`
	Payload any    `json:"payload,omitempty" jsonschema:"Optional JSON trigger payload (defaults to {})"`
}

type listRunsInput struct {
	Workflow string `json:"workflow,omitempty" jsonschema:"Filter by workflow slug"`
	Status   string `json:"status,omitempty" jsonschema:"Filter by status: queued, running, ok, failed, skipped or cancelled"`
	FiredBy  string `json:"fired_by,omitempty" jsonschema:"Filter by who fired the run (e.g. token:name or account name)"`
	Before   int64  `json:"before,omitempty" jsonschema:"Only return runs with id less than this"`
	Cursor   string `json:"cursor,omitempty" jsonschema:"Pagination cursor from previous list_runs response"`
	Limit    int    `json:"limit,omitempty" jsonschema:"Maximum number of runs to return (default 20, max 100)"`
}

type listRunsOutput struct {
	Runs       []RunSummary `json:"runs"`
	NextCursor string       `json:"next_cursor,omitempty"`
	HasMore    bool         `json:"has_more"`
}

type readRunInput struct {
	ID        int64 `json:"id" jsonschema:"Run ID"`
	IncludeIO *bool `json:"include_io,omitempty" jsonschema:"Include payload and step input/output (default true)"`
}

type rerunInput struct {
	ID             int64  `json:"id" jsonschema:"Run ID to rerun"`
	FromStep       string `json:"from_step,omitempty" jsonschema:"Step to start at, reusing the stored outputs of the steps before it (default: the step that failed or was cancelled)"`
	All            bool   `json:"all,omitempty" jsonschema:"When true, run every step again (not with from_step)"`
	Payload        any    `json:"payload,omitempty" jsonschema:"Optional JSON payload to use instead of the run's stored (redacted) payload"`
	Wait           bool   `json:"wait,omitempty" jsonschema:"When true, wait for the rerun to complete"`
	WaitTimeoutMS  int    `json:"wait_timeout_ms,omitempty" jsonschema:"Maximum wait time in milliseconds when wait=true"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"Optional idempotency key (24h TTL)"`
}

type cancelRunInput struct {
	ID int64 `json:"id" jsonschema:"Run ID to cancel"`
}

type cancelRunOutput struct {
	RunID     int64 `json:"run_id"`
	Cancelled bool  `json:"cancelled"`
}

type testTriggerInput struct {
	Slug    string `json:"slug" jsonschema:"Workflow slug to test trigger for"`
	Payload any    `json:"payload,omitempty" jsonschema:"Sample JSON trigger payload to test"`
}

type testTriggerOutput struct {
	Slug    string   `json:"slug"`
	Trigger string   `json:"trigger"`
	Detail  string   `json:"detail"`
	Enabled bool     `json:"enabled"`
	Valid   bool     `json:"valid"`
	Errors  []string `json:"errors,omitempty"`
	Sample  any      `json:"sample_payload,omitempty"`
}

type listSecretsOutput struct {
	Secrets []string `json:"secrets"`
}

type mcpServerSummary struct {
	Name      string   `json:"name"`
	Transport string   `json:"transport"`
	Command   []string `json:"command,omitempty"`
	URL       string   `json:"url,omitempty"`
}

type listMCPServersOutput struct {
	Servers []mcpServerSummary `json:"servers"`
}

type listMCPToolsInput struct {
	Server string `json:"server" jsonschema:"Configured MCP server name"`
}

type mcpToolSummary struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

type listMCPToolsOutput struct {
	Server string           `json:"server"`
	Tools  []mcpToolSummary `json:"tools"`
}

type agentSummary struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Protocol string   `json:"protocol,omitempty"`
	Command  []string `json:"command,omitempty"`
	URL      string   `json:"url,omitempty"`
	Model    string   `json:"model,omitempty"`
}

type listAgentsOutput struct {
	Agents []agentSummary `json:"agents"`
}

func principalFor(ctx context.Context) tokens.Principal {
	if p, ok := tokens.PrincipalFrom(ctx); ok {
		return p
	}
	return tokens.AdminPrincipal("stdio")
}

func checkAccess(ctx context.Context, need tokens.Scope, slug string) error {
	p := principalFor(ctx)
	if !p.HasScope(need) {
		return codedError("FORBIDDEN", fmt.Sprintf("token %q lacks required scope %q", p.Name, need))
	}
	if slug != "" && !p.AllowsWorkflow(slug) {
		return codedError("FORBIDDEN", fmt.Sprintf("token %q is not allowed to access workflow %q", p.Name, slug))
	}
	return nil
}

// checkOnline refuses a token without the scope that starts configured MCP
// servers, saying why, in REST's words.
func checkOnline(ctx context.Context, why string) error {
	if p := principalFor(ctx); !p.HasScope(api.OnlineScope) {
		return codedError("FORBIDDEN", api.LacksScope(p, api.OnlineScope, why))
	}
	return nil
}

// checkWorkflow is checkAccess for a tool or resource that names one
// workflow: a workflow outside the token's list is not found, in the words
// used for one that does not exist; a missing scope is still forbidden.
func checkWorkflow(ctx context.Context, need tokens.Scope, slug string) error {
	if err := checkAccess(ctx, need, ""); err != nil {
		return err
	}
	if !principalFor(ctx).AllowsWorkflow(slug) {
		return friendlyFileError(slug, wfiles.ErrNotFound)
	}
	return nil
}

func codedError(code, msg string) error {
	return fmt.Errorf("[%s] %s", code, msg)
}

func boolPtr(v bool) *bool { return &v }

// NewServer constructs an MCP server wired to b with all 19 OnQ tools,
// 5 resources/templates, and 2 prompts registered.
func NewServer(b Backend, version string) *sdk.Server {
	if version == "" {
		version = "dev"
	}
	s := sdk.NewServer(&sdk.Implementation{Name: "onq", Version: version}, nil)

	readOnly := &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: boolPtr(false)}
	mutating := &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(false)}
	destructive := &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), IdempotentHint: false, OpenWorldHint: boolPtr(false)}
	executing := &sdk.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(false), IdempotentHint: false, OpenWorldHint: boolPtr(true)}

	// 1. list_workflows
	sdk.AddTool(s, &sdk.Tool{
		Name:        "list_workflows",
		Description: "List all workflow files in OnQ with their slug, name, enabled state, trigger, step count and validity.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, _ emptyInput) (*sdk.CallToolResult, listWorkflowsOutput, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, listWorkflowsOutput{}, err
		}
		list, err := b.ListWorkflows(ctx)
		if err != nil {
			return nil, listWorkflowsOutput{}, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, listWorkflowsOutput{}, err
		}
		p := principalFor(ctx)
		outList := make([]WorkflowSummary, 0, len(list))
		for _, item := range list {
			if !p.AllowsWorkflow(item.Slug) {
				continue
			}
			if red != nil {
				item.Name = red.String(item.Name)
				item.Detail = red.String(item.Detail)
			}
			outList = append(outList, item)
		}
		return nil, listWorkflowsOutput{Workflows: outList}, nil
	})

	// 2. read_workflow
	sdk.AddTool(s, &sdk.Tool{
		Name:        "read_workflow",
		Description: "Read a workflow file's YAML text and its SHA-256 hash by slug. Any literal secret values in the file are hidden in the returned text.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in readWorkflowInput) (*sdk.CallToolResult, readWorkflowOutput, error) {
		if err := checkWorkflow(ctx, tokens.ScopeRead, in.Slug); err != nil {
			return nil, readWorkflowOutput{}, err
		}
		f, err := b.Files().Read(in.Slug)
		if err != nil {
			return nil, readWorkflowOutput{}, friendlyFileError(in.Slug, err)
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, readWorkflowOutput{}, err
		}
		text := f.Text
		if red != nil {
			text = red.String(text)
		}
		return nil, readWorkflowOutput{Slug: f.Slug, File: f.File, Text: text, Hash: f.Hash}, nil
	})

	// 3. validate_workflow
	sdk.AddTool(s, &sdk.Tool{
		Name:        "validate_workflow",
		Description: "Validate workflow YAML text against OnQ's format, secrets and configured MCP servers (optionally online) without writing to disk.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in validateWorkflowInput) (*sdk.CallToolResult, validateWorkflowOutput, error) {
		if err := checkWorkflow(ctx, tokens.ScopeRead, in.Slug); err != nil {
			return nil, validateWorkflowOutput{}, err
		}
		if in.Online {
			if err := checkOnline(ctx, api.WhyOnlineNeedRun); err != nil {
				return nil, validateWorkflowOutput{}, err
			}
		}
		v, err := b.Files().ValidateOnline(ctx, in.Slug, in.Text, in.Online)
		if err != nil {
			return nil, validateWorkflowOutput{}, err
		}
		if red, rerr := b.Redactor(); rerr == nil && red != nil {
			for i := range v.Messages {
				v.Messages[i] = red.String(v.Messages[i])
			}
			for i := range v.Errors {
				v.Errors[i].Message = red.String(v.Errors[i].Message)
			}
		}
		return nil, validateWorkflowOutput{OK: v.OK, File: v.File, Errors: v.Errors, Messages: v.Messages}, nil
	})

	// 4. write_workflow
	sdk.AddTool(s, &sdk.Tool{
		Name:        "write_workflow",
		Description: "Create or replace a workflow file by slug. Refuses invalid YAML or a stale expected_hash without modifying disk.",
		Annotations: mutating,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in writeWorkflowInput) (*sdk.CallToolResult, writeWorkflowOutput, error) {
		if err := checkWorkflow(ctx, tokens.ScopeEdit, in.Slug); err != nil {
			return nil, writeWorkflowOutput{}, err
		}
		if msg := api.RunTriggerOutside(principalFor(ctx), in.Text); msg != "" {
			return nil, writeWorkflowOutput{}, codedError("FORBIDDEN", msg)
		}
		f, err := b.Files().Save(wfiles.WithActor(ctx, principalFor(ctx).FiredBy()), in.Slug, in.Text, in.ExpectedHash)
		if err != nil {
			return nil, writeWorkflowOutput{}, friendlyFileError(in.Slug, err)
		}
		b.AfterChange()
		return nil, writeWorkflowOutput{Slug: f.Slug, File: f.File, Hash: f.Hash, Git: api.GitOutcome(f.Git)}, nil
	})

	// 5. delete_workflow
	sdk.AddTool(s, &sdk.Tool{
		Name:        "delete_workflow",
		Description: "Delete a workflow file by slug. Its past runs remain in history.",
		Annotations: destructive,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in deleteWorkflowInput) (*sdk.CallToolResult, deleteWorkflowOutput, error) {
		if err := checkWorkflow(ctx, tokens.ScopeEdit, in.Slug); err != nil {
			return nil, deleteWorkflowOutput{}, err
		}
		g, err := b.Files().DeleteResult(wfiles.WithActor(ctx, principalFor(ctx).FiredBy()), in.Slug)
		if err != nil {
			return nil, deleteWorkflowOutput{}, friendlyFileError(in.Slug, err)
		}
		b.AfterChange()
		return nil, deleteWorkflowOutput{Slug: in.Slug, Deleted: true, Git: api.GitOutcome(g)}, nil
	})

	// 6. run_workflow
	sdk.AddTool(s, &sdk.Tool{
		Name:        "run_workflow",
		Description: "Run a workflow by slug with an optional JSON trigger payload, optional synchronous wait, and optional idempotency_key.",
		Annotations: executing,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in runWorkflowInput) (*sdk.CallToolResult, RunResult, error) {
		if err := checkWorkflow(ctx, tokens.ScopeRun, in.Slug); err != nil {
			return nil, RunResult{}, err
		}
		payload, err := decodePayload(in.Payload)
		if err != nil {
			return nil, RunResult{}, codedError("INVALID_ARGUMENT", fmt.Sprintf("payload is not valid JSON: %v", err))
		}
		scope, fp := api.RunIdempotency(in.Slug, principalFor(ctx), payload)
		res, err := idempotentRun(ctx, b, scope, in.IdempotencyKey, fp, RunResult{Workflow: in.Slug}, in.Wait, in.WaitTimeoutMS, func() (RunResult, error) {
			res, err := b.RunWorkflow(ctx, in.Slug, payload, nil)
			if err != nil {
				return RunResult{}, friendlyRunError(in.Slug, err)
			}
			return res, nil
		})
		return nil, res, err
	})

	// 7. list_runs
	sdk.AddTool(s, &sdk.Tool{
		Name:        "list_runs",
		Description: "List recent workflow runs, newest first, with optional workflow, status, fired_by, cursor/before and limit filters.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in listRunsInput) (*sdk.CallToolResult, listRunsOutput, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, in.Workflow); err != nil {
			return nil, listRunsOutput{}, err
		}
		if in.Status != "" && !validStatus(in.Status) {
			return nil, listRunsOutput{}, codedError("INVALID_ARGUMENT", fmt.Sprintf("unknown status %q; use queued, running, ok, failed, skipped or cancelled", in.Status))
		}
		before := in.Before
		if before == 0 && in.Cursor != "" {
			v, err := strconv.ParseInt(in.Cursor, 10, 64)
			if err != nil || v < 0 {
				return nil, listRunsOutput{}, codedError("INVALID_ARGUMENT", fmt.Sprintf("invalid cursor %q", in.Cursor))
			}
			before = v
		}
		limit := in.Limit
		if limit <= 0 {
			limit = defaultRunsLimit
		}
		if limit > maxRunsLimit {
			limit = maxRunsLimit
		}
		runs, err := b.ListRuns(store.Filter{
			Workflow:  in.Workflow,
			Status:    in.Status,
			FiredBy:   in.FiredBy,
			Before:    before,
			Limit:     limit + 1,
			Workflows: principalFor(ctx).WorkflowFilter(),
		})
		if err != nil {
			return nil, listRunsOutput{}, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, listRunsOutput{}, err
		}
		list := make([]RunSummary, 0, min(len(runs), limit))
		hasMore := false
		for _, r := range runs {
			if len(list) == limit {
				hasMore = true
				break
			}
			list = append(list, summarizeRun(r, red))
		}
		nextCursor := ""
		if hasMore && len(list) > 0 {
			nextCursor = strconv.FormatInt(list[len(list)-1].ID, 10)
		}
		return nil, listRunsOutput{Runs: list, NextCursor: nextCursor, HasMore: hasMore}, nil
	})

	// 8. read_run
	sdk.AddTool(s, &sdk.Tool{
		Name:        "read_run",
		Description: "Read one run and every attempt of its steps by run ID, with secrets redacted.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in readRunInput) (*sdk.CallToolResult, RunDetail, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, RunDetail{}, err
		}
		if in.ID <= 0 {
			return nil, RunDetail{}, codedError("INVALID_ARGUMENT", fmt.Sprintf("%d is not a run id; run ids are positive numbers, as list_runs lists them", in.ID))
		}
		run, err := b.GetRun(in.ID)
		if errors.Is(err, store.ErrNotFound) || err == nil && !principalFor(ctx).AllowsWorkflow(run.Workflow) {
			return nil, RunDetail{}, codedError("NOT_FOUND", fmt.Sprintf("no run %d; list_runs lists the runs there are", in.ID))
		}
		if err != nil {
			return nil, RunDetail{}, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, RunDetail{}, err
		}
		includeIO := true
		if in.IncludeIO != nil {
			includeIO = *in.IncludeIO
		}
		return nil, detailRun(run, red, includeIO), nil
	})

	// 9. rerun
	sdk.AddTool(s, &sdk.Tool{
		Name:        "rerun",
		Description: "Re-run a past run, as REST and `onq rerun` do: by default it resumes from the step that failed or was cancelled and reuses the stored outputs of the steps before it; from_step starts at another step, all runs every step. It refuses, with the reason, when a reused output was redacted or cut or the steps changed.",
		Annotations: executing,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in rerunInput) (*sdk.CallToolResult, RunResult, error) {
		if err := checkAccess(ctx, tokens.ScopeRun, ""); err != nil {
			return nil, RunResult{}, err
		}
		if in.ID <= 0 {
			return nil, RunResult{}, codedError("INVALID_ARGUMENT", fmt.Sprintf("%d is not a run id; run ids are positive numbers, as list_runs lists them", in.ID))
		}
		old, err := b.GetRun(in.ID)
		if errors.Is(err, store.ErrNotFound) || err == nil && !principalFor(ctx).AllowsWorkflow(old.Workflow) {
			return nil, RunResult{}, codedError("NOT_FOUND", fmt.Sprintf("no run %d; list_runs lists the runs there are", in.ID))
		}
		if err != nil {
			return nil, RunResult{}, err
		}
		if in.All && in.FromStep != "" {
			return nil, RunResult{}, codedError("INVALID_ARGUMENT", api.ErrRerunOptions.Error())
		}
		payload := old.Payload
		var newPayload any
		if in.Payload != nil {
			if payload, err = decodePayload(in.Payload); err != nil {
				return nil, RunResult{}, codedError("INVALID_ARGUMENT", fmt.Sprintf("payload is not valid JSON: %v", err))
			}
			newPayload = payload
		}
		scope, fp := api.RerunIdempotency(in.ID, principalFor(ctx), in.FromStep, in.All, newPayload)
		res, err := idempotentRun(ctx, b, scope, in.IdempotencyKey, fp, RunResult{Workflow: old.Workflow, RerunOf: &old.ID}, in.Wait, in.WaitTimeoutMS, func() (RunResult, error) {
			res, err := b.RunWorkflow(ctx, old.Workflow, payload, &Rerun{Old: old, From: in.FromStep, All: in.All})
			if err != nil {
				return RunResult{}, friendlyRunError(old.Workflow, err)
			}
			return res, nil
		})
		return nil, res, err
	})

	// 10. pause_workflow
	sdk.AddTool(s, &sdk.Tool{
		Name:        "pause_workflow",
		Description: "Pause a workflow by setting enabled: false in its YAML file and reloading triggers.",
		Annotations: mutating,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in toggleWorkflowInput) (*sdk.CallToolResult, toggleWorkflowOutput, error) {
		if err := checkWorkflow(ctx, tokens.ScopeEdit, in.Slug); err != nil {
			return nil, toggleWorkflowOutput{}, err
		}
		f, err := b.Files().Read(in.Slug)
		if err != nil {
			return nil, toggleWorkflowOutput{}, friendlyFileError(in.Slug, err)
		}
		saved, err := b.Files().Save(wfiles.WithActor(ctx, principalFor(ctx).FiredBy()), in.Slug, wfiles.SetEnabled(f.Text, false), f.Hash)
		if err != nil {
			return nil, toggleWorkflowOutput{}, friendlyFileError(in.Slug, err)
		}
		b.AfterChange()
		return nil, toggleWorkflowOutput{Slug: saved.Slug, Enabled: false, Hash: saved.Hash, Git: api.GitOutcome(saved.Git)}, nil
	})

	// 11. resume_workflow
	sdk.AddTool(s, &sdk.Tool{
		Name:        "resume_workflow",
		Description: "Resume a paused workflow by setting enabled: true in its YAML file and reloading triggers.",
		Annotations: mutating,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in toggleWorkflowInput) (*sdk.CallToolResult, toggleWorkflowOutput, error) {
		if err := checkWorkflow(ctx, tokens.ScopeEdit, in.Slug); err != nil {
			return nil, toggleWorkflowOutput{}, err
		}
		f, err := b.Files().Read(in.Slug)
		if err != nil {
			return nil, toggleWorkflowOutput{}, friendlyFileError(in.Slug, err)
		}
		saved, err := b.Files().Save(wfiles.WithActor(ctx, principalFor(ctx).FiredBy()), in.Slug, wfiles.SetEnabled(f.Text, true), f.Hash)
		if err != nil {
			return nil, toggleWorkflowOutput{}, friendlyFileError(in.Slug, err)
		}
		b.AfterChange()
		return nil, toggleWorkflowOutput{Slug: saved.Slug, Enabled: true, Hash: saved.Hash, Git: api.GitOutcome(saved.Git)}, nil
	})

	// 12. cancel_run
	sdk.AddTool(s, &sdk.Tool{
		Name:        "cancel_run",
		Description: "Cancel an active or queued run by run ID.",
		Annotations: mutating,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in cancelRunInput) (*sdk.CallToolResult, cancelRunOutput, error) {
		if err := checkAccess(ctx, tokens.ScopeRun, ""); err != nil {
			return nil, cancelRunOutput{}, err
		}
		if in.ID <= 0 {
			return nil, cancelRunOutput{}, codedError("INVALID_ARGUMENT", fmt.Sprintf("%d is not a valid run id", in.ID))
		}
		run, err := b.GetRun(in.ID)
		if errors.Is(err, store.ErrNotFound) || err == nil && !principalFor(ctx).AllowsWorkflow(run.Workflow) {
			return nil, cancelRunOutput{}, codedError("NOT_FOUND", fmt.Sprintf("no run %d", in.ID))
		}
		if err != nil {
			return nil, cancelRunOutput{}, err
		}
		cancelled, err := b.CancelRun(in.ID, principalFor(ctx).FiredBy())
		if err != nil {
			return nil, cancelRunOutput{}, err
		}
		return nil, cancelRunOutput{RunID: in.ID, Cancelled: cancelled}, nil
	})

	// 13. test_trigger
	sdk.AddTool(s, &sdk.Tool{
		Name:        "test_trigger",
		Description: "Inspect and validate a workflow's trigger configuration and sample payload without modifying disk or starting a run.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in testTriggerInput) (*sdk.CallToolResult, testTriggerOutput, error) {
		if err := checkWorkflow(ctx, tokens.ScopeRun, in.Slug); err != nil {
			return nil, testTriggerOutput{}, err
		}
		f, err := b.Files().Read(in.Slug)
		if err != nil {
			return nil, testTriggerOutput{}, friendlyFileError(in.Slug, err)
		}
		payload, err := decodePayload(in.Payload)
		if err != nil {
			return nil, testTriggerOutput{}, codedError("INVALID_ARGUMENT", fmt.Sprintf("payload is not valid JSON: %v", err))
		}
		v, err := b.Files().Validate(ctx, in.Slug, f.Text)
		if err != nil {
			return nil, testTriggerOutput{}, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, testTriggerOutput{}, err
		}
		res := testTriggerOutput{
			Slug:   in.Slug,
			Valid:  v.OK,
			Sample: red.Value(payload),
		}
		if v.Workflow != nil {
			res.Trigger = v.Workflow.Trigger.Kind
			res.Detail = red.String(v.Workflow.Trigger.Detail())
			res.Enabled = v.Workflow.Enabled()
		}
		for _, m := range v.Messages {
			res.Errors = append(res.Errors, red.String(m))
		}
		return nil, res, nil
	})

	// 14. list_secrets
	sdk.AddTool(s, &sdk.Tool{
		Name:        "list_secrets",
		Description: "List the names of secrets defined in OnQ. Secret values are never returned.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, _ emptyInput) (*sdk.CallToolResult, listSecretsOutput, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, listSecretsOutput{}, err
		}
		names, err := b.SecretNames()
		if err != nil {
			return nil, listSecretsOutput{}, err
		}
		if names == nil {
			names = []string{}
		}
		return nil, listSecretsOutput{Secrets: names}, nil
	})

	// 15. list_mcp_servers
	sdk.AddTool(s, &sdk.Tool{
		Name:        "list_mcp_servers",
		Description: "List configured MCP servers from config.yaml (with any secrets redacted).",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, _ emptyInput) (*sdk.CallToolResult, listMCPServersOutput, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, listMCPServersOutput{}, err
		}
		servers, err := b.MCPServers()
		if err != nil {
			return nil, listMCPServersOutput{}, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, listMCPServersOutput{}, err
		}
		names := make([]string, 0, len(servers))
		for n := range servers {
			names = append(names, n)
		}
		sort.Strings(names)
		outList := make([]mcpServerSummary, 0, len(names))
		for _, n := range names {
			srv := servers[n]
			cmd := make([]string, len(srv.Command))
			for i, c := range srv.Command {
				cmd[i] = red.String(c)
			}
			outList = append(outList, mcpServerSummary{
				Name:      n,
				Transport: srv.Transport(),
				Command:   cmd,
				URL:       red.String(srv.URL),
			})
		}
		return nil, listMCPServersOutput{Servers: outList}, nil
	})

	// 16. list_mcp_tools
	sdk.AddTool(s, &sdk.Tool{
		Name:        "list_mcp_tools",
		Description: "List tools and input schemas exposed by a configured MCP server. It starts the server, so it needs the run scope.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in listMCPToolsInput) (*sdk.CallToolResult, listMCPToolsOutput, error) {
		if err := checkOnline(ctx, api.WhyToolsNeedRun); err != nil {
			return nil, listMCPToolsOutput{}, err
		}
		if strings.TrimSpace(in.Server) == "" {
			return nil, listMCPToolsOutput{}, codedError("INVALID_ARGUMENT", "server name is required")
		}
		tools, err := b.ListMCPTools(ctx, in.Server)
		if err != nil {
			return nil, listMCPToolsOutput{}, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, listMCPToolsOutput{}, err
		}
		list := make([]mcpToolSummary, 0, len(tools))
		for _, t := range tools {
			list = append(list, mcpToolSummary{
				Name:        t.Name,
				Description: red.String(t.Description),
				InputSchema: t.InputSchema,
			})
		}
		return nil, listMCPToolsOutput{Server: in.Server, Tools: list}, nil
	})

	// 17. list_agents
	sdk.AddTool(s, &sdk.Tool{
		Name:        "list_agents",
		Description: "List configured agents from config.yaml that agent steps may invoke.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, _ emptyInput) (*sdk.CallToolResult, listAgentsOutput, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, listAgentsOutput{}, err
		}
		agents, err := b.Agents()
		if err != nil {
			return nil, listAgentsOutput{}, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, listAgentsOutput{}, err
		}
		names := make([]string, 0, len(agents))
		for n := range agents {
			names = append(names, n)
		}
		sort.Strings(names)
		outList := make([]agentSummary, 0, len(names))
		for _, n := range names {
			a := agents[n]
			cmd := make([]string, len(a.Command))
			for i, c := range a.Command {
				cmd[i] = red.String(c)
			}
			outList = append(outList, agentSummary{
				Name:     n,
				Kind:     a.Kind(),
				Protocol: a.Protocol,
				Command:  cmd,
				URL:      red.String(a.URL),
				Model:    a.Model,
			})
		}
		return nil, listAgentsOutput{Agents: outList}, nil
	})

	// 18. get_health
	sdk.AddTool(s, &sdk.Tool{
		Name:        "get_health",
		Description: "Return OnQ instance health, version, workflow counts, and active run count.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, _ emptyInput) (*sdk.CallToolResult, HealthInfo, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, HealthInfo{}, err
		}
		return nil, b.Health(version), nil
	})

	// 19. dry_run_workflow
	sdk.AddTool(s, &sdk.Tool{
		Name:        "dry_run_workflow",
		Description: "Preview a run of a workflow without running it: which steps would run, their resolved inputs (secrets redacted) and the if conditions, as REST POST /api/v1/workflows/{slug}/dry-run answers. Nothing is sent and no run is recorded.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in dryRunInput) (*sdk.CallToolResult, *engine.DryRunResult, error) {
		if err := checkWorkflow(ctx, tokens.ScopeRead, in.Slug); err != nil {
			return nil, nil, err
		}
		payload, err := decodePayload(in.Payload)
		if err != nil {
			return nil, nil, codedError("INVALID_ARGUMENT", fmt.Sprintf("payload is not valid JSON: %v", err))
		}
		res, err := b.DryRun(ctx, in.Slug, payload)
		if err != nil {
			return nil, nil, friendlyFileError(in.Slug, err)
		}
		return nil, res, nil
	})

	registerResources(s, b, version)
	registerPrompts(s, b)

	return s
}

func registerResources(s *sdk.Server, b Backend, version string) {
	s.AddResource(&sdk.Resource{
		URI:         "onq://workflows",
		Name:        "workflows",
		Description: "JSON list of workflows in this OnQ instance",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, err
		}
		list, err := b.ListWorkflows(ctx)
		if err != nil {
			return nil, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, err
		}
		p := principalFor(ctx)
		filtered := make([]WorkflowSummary, 0, len(list))
		for _, w := range list {
			if !p.AllowsWorkflow(w.Slug) {
				continue
			}
			if red != nil {
				w.Name = red.String(w.Name)
				w.Detail = red.String(w.Detail)
			}
			filtered = append(filtered, w)
		}
		raw, _ := json.MarshalIndent(map[string]any{"workflows": filtered}, "", "  ")
		return &sdk.ReadResourceResult{
			Contents: []*sdk.ResourceContents{{URI: req.Params.URI, MIMEType: "application/json", Text: string(raw)}},
		}, nil
	})

	s.AddResourceTemplate(&sdk.ResourceTemplate{
		URITemplate: "onq://workflows/{slug}",
		Name:        "workflow",
		Description: "YAML source of a single workflow (secrets redacted)",
		MIMEType:    "application/yaml",
	}, func(ctx context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		slug := strings.TrimPrefix(req.Params.URI, "onq://workflows/")
		if err := checkWorkflow(ctx, tokens.ScopeRead, slug); err != nil {
			return nil, err
		}
		f, err := b.Files().Read(slug)
		if err != nil {
			return nil, friendlyFileError(slug, err)
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, err
		}
		return &sdk.ReadResourceResult{
			Contents: []*sdk.ResourceContents{{URI: req.Params.URI, MIMEType: "application/yaml", Text: red.String(f.Text)}},
		}, nil
	})

	s.AddResourceTemplate(&sdk.ResourceTemplate{
		URITemplate: "onq://runs/{id}",
		Name:        "run",
		Description: "JSON details and step attempts of one run (secrets redacted)",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		idStr := strings.TrimPrefix(req.Params.URI, "onq://runs/")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || id <= 0 {
			return nil, codedError("INVALID_ARGUMENT", fmt.Sprintf("invalid run id %q", idStr))
		}
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, err
		}
		run, err := b.GetRun(id)
		if errors.Is(err, store.ErrNotFound) || err == nil && !principalFor(ctx).AllowsWorkflow(run.Workflow) {
			return nil, codedError("NOT_FOUND", fmt.Sprintf("no run %d", id))
		}
		if err != nil {
			return nil, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, err
		}
		raw, _ := json.MarshalIndent(detailRun(run, red, true), "", "  ")
		return &sdk.ReadResourceResult{
			Contents: []*sdk.ResourceContents{{URI: req.Params.URI, MIMEType: "application/json", Text: string(raw)}},
		}, nil
	})

	s.AddResource(&sdk.Resource{
		URI:         "onq://format",
		Name:        "format",
		Description: "The OnQ workflow format: every trigger, step kind and key, expressions and run statuses, with a link to the full format",
		MIMEType:    "text/markdown",
	}, func(ctx context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, err
		}
		text := "# OnQ workflow format\n\n" + api.FormatGuide(b.DocsURL())
		return &sdk.ReadResourceResult{
			Contents: []*sdk.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: text}},
		}, nil
	})

	s.AddResource(&sdk.Resource{
		URI:         "onq://capabilities",
		Name:        "capabilities",
		Description: "Live instance capabilities: secret names (no values), MCP servers, agents, and health",
		MIMEType:    "application/json",
	}, func(ctx context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, err
		}
		secNames, err := b.SecretNames()
		if err != nil {
			return nil, err
		}
		servers, err := b.MCPServers()
		if err != nil {
			return nil, err
		}
		agents, err := b.Agents()
		if err != nil {
			return nil, err
		}
		srvNames := make([]string, 0, len(servers))
		for n := range servers {
			srvNames = append(srvNames, n)
		}
		sort.Strings(srvNames)
		agNames := make([]string, 0, len(agents))
		for n := range agents {
			agNames = append(agNames, n)
		}
		sort.Strings(agNames)
		raw, _ := json.MarshalIndent(map[string]any{
			"health":      b.Health(version),
			"secrets":     secNames,
			"mcp_servers": srvNames,
			"agents":      agNames,
		}, "", "  ")
		return &sdk.ReadResourceResult{
			Contents: []*sdk.ResourceContents{{URI: req.Params.URI, MIMEType: "application/json", Text: string(raw)}},
		}, nil
	})
}

func registerPrompts(s *sdk.Server, b Backend) {
	s.AddPrompt(&sdk.Prompt{
		Name:        "create_workflow",
		Description: "Guide for designing, validating, and saving a new OnQ workflow",
		Arguments: []*sdk.PromptArgument{
			{Name: "goal", Description: "What the workflow should accomplish", Required: true},
			{Name: "trigger", Description: "Preferred trigger: schedule, webhook, poll, or run", Required: false},
		},
	}, func(ctx context.Context, req *sdk.GetPromptRequest) (*sdk.GetPromptResult, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, err
		}
		goal := req.Params.Arguments["goal"]
		trig := req.Params.Arguments["trigger"]
		if trig == "" {
			trig = "choose the best fit (schedule, webhook, poll, or run)"
		}
		secNames, _ := b.SecretNames()
		msg := fmt.Sprintf("Create an OnQ workflow for: %s\nTrigger: %s\nAvailable secret names: %v\n\nFirst inspect onq://format and onq://capabilities, draft valid YAML, call validate_workflow, then save with write_workflow.", goal, trig, secNames)
		return &sdk.GetPromptResult{
			Description: "Workflow creation instructions",
			Messages: []*sdk.PromptMessage{{
				Role:    "user",
				Content: &sdk.TextContent{Text: msg},
			}},
		}, nil
	})

	s.AddPrompt(&sdk.Prompt{
		Name:        "debug_failed_run",
		Description: "Diagnose a failed OnQ workflow run and propose a fix",
		Arguments: []*sdk.PromptArgument{
			{Name: "run_id", Description: "Numeric ID of the failed run", Required: true},
		},
	}, func(ctx context.Context, req *sdk.GetPromptRequest) (*sdk.GetPromptResult, error) {
		if err := checkAccess(ctx, tokens.ScopeRead, ""); err != nil {
			return nil, err
		}
		runID := req.Params.Arguments["run_id"]
		if id, err := strconv.ParseInt(runID, 10, 64); err != nil || id <= 0 {
			return nil, codedError("INVALID_ARGUMENT", fmt.Sprintf("run_id %q is not a run id; give the number of a run, as list_runs lists them", runID))
		}
		msg := fmt.Sprintf("Debug failed OnQ run #%s. Call read_run(id=%s) and read_workflow on its workflow slug, identify the failing step and root cause, and propose a validated YAML fix using validate_workflow.", runID, runID)
		return &sdk.GetPromptResult{
			Description: "Failed run debugging instructions",
			Messages: []*sdk.PromptMessage{{
				Role:    "user",
				Content: &sdk.TextContent{Text: msg},
			}},
		}, nil
	})
}

// idempotentRun fires a run through fire, under key when there is one:
// the key is claimed before the run is fired (store.ClaimIdempotency, as
// the REST API does), so two calls with one key start one run. A call that
// finds the key held answers with the stored result, or with the same run
// while the first call is still going. base holds a pending answer's
// workflow and rerun_of.
func idempotentRun(ctx context.Context, b Backend, scope, key, fp string, base RunResult, wait bool, waitMS int, fire func() (RunResult, error)) (RunResult, error) {
	var claim *store.IdempotencyClaim
	if key != "" {
		db, cleanup, err := b.IdempotencyDB()
		if err != nil {
			return RunResult{}, err
		}
		if db != nil {
			defer cleanup()
			var rec *store.IdempotencyRecord
			claim, rec, err = db.ClaimIdempotency(ctx, scope, key, fp, time.Now)
			switch {
			case errors.Is(err, store.ErrIdempotencyConflict), errors.Is(err, store.ErrIdempotencyInProgress):
				return RunResult{}, codedError("CONFLICT", strings.Replace(err.Error(), "idempotency key", "idempotency_key", 1))
			case err != nil:
				return RunResult{}, err
			case rec != nil:
				if id := rec.PendingRunID(); id > 0 {
					res := base
					res.RunID = id
					if run, err := b.GetRun(id); err == nil {
						res.Status = run.Status
					}
					return waitResult(ctx, b, res, wait, waitMS)
				}
				body, err := api.RedactRunReplay(rec.Response, b.Redactor)
				if err != nil {
					return RunResult{}, err
				}
				var cached RunResult
				dec := json.NewDecoder(bytes.NewReader(body))
				dec.UseNumber()
				if err := dec.Decode(&cached); err != nil {
					return RunResult{}, err
				}
				return cached, nil
			}
			defer claim.Release()
		}
	}
	res, err := fire()
	if err != nil {
		return RunResult{}, err
	}
	claim.Started(res.RunID)
	res, err = waitResult(ctx, b, res, wait, waitMS)
	if err != nil {
		return RunResult{}, err
	}
	if claim != nil {
		if raw, err := json.Marshal(res); err == nil {
			// The status REST answers, so either surface can replay it.
			status := http.StatusAccepted
			if res.Completed != nil && *res.Completed {
				status = http.StatusOK
			}
			claim.Finish(status, raw)
		}
	}
	return res, nil
}

// waitResult, with wait, waits for res's run to end and adds the outcome.
func waitResult(ctx context.Context, b Backend, res RunResult, wait bool, waitMS int) (RunResult, error) {
	if !wait {
		return res, nil
	}
	run, completed := b.WaitRun(ctx, res.RunID, waitMS)
	res.Completed = &completed
	if run != nil {
		red, err := b.Redactor()
		if err != nil {
			return RunResult{}, err
		}
		res.Status = run.Status
		if red != nil {
			res.Error = red.String(run.Error)
		} else {
			res.Error = run.Error
		}
		if completed {
			d := detailRun(run, red, true)
			res.Run = &d
		}
	}
	return res, nil
}

func decodePayload(v any) (any, error) {
	if v == nil {
		return map[string]any{}, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return steps.DecodeJSON(bytes.NewReader(b))
}

func validStatus(s string) bool {
	switch s {
	case out.Queued, out.Running, out.OK, out.Failed, out.Skipped, out.Cancelled:
		return true
	}
	return false
}

func utcTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func summarizeRun(r store.Run, red *secrets.Redactor) RunSummary {
	errText := r.Error
	if red != nil {
		errText = red.String(errText)
	}
	s := RunSummary{
		ID:           r.ID,
		Workflow:     r.Workflow,
		WorkflowHash: r.WorkflowHash,
		Trigger:      r.Trigger,
		Status:       r.Status,
		Started:      utcTime(r.Started),
		Error:        errText,
		FiredBy:      r.FiredBy,
	}
	if !r.Finished.IsZero() {
		f, ms := utcTime(r.Finished), r.Finished.Sub(r.Started).Milliseconds()
		s.Finished, s.DurationMS = &f, &ms
	}
	if r.RerunOf != 0 {
		s.RerunOf = &r.RerunOf
	}
	return s
}

func detailRun(run *store.Run, red *secrets.Redactor, includeIO bool) RunDetail {
	wfYAML := run.WorkflowYAML
	if red != nil && wfYAML != "" {
		wfYAML = red.String(wfYAML)
	}
	d := RunDetail{
		RunSummary:   summarizeRun(*run, red),
		WorkflowYAML: wfYAML,
		Steps:        make([]AttemptSummary, 0, len(run.Steps)),
	}
	if run.Status == out.Cancelled {
		d.CancelledBy = json.RawMessage("null")
		if run.CancelledBy != "" {
			d.CancelledBy = run.CancelledBy
		}
	}
	if includeIO {
		payload := run.Payload
		if red != nil {
			payload = red.Value(payload)
		}
		d.Payload = payload
	}
	for _, a := range run.Steps {
		errText := a.Error
		if red != nil {
			errText = red.String(errText)
		}
		as := AttemptSummary{
			Name:       a.Name,
			Kind:       a.Kind,
			Status:     a.Status,
			Attempt:    a.Attempt,
			Attempts:   a.Attempts,
			Stopped:    a.Stopped,
			Started:    utcTime(a.Started),
			DurationMS: a.Duration.Milliseconds(),
			Error:      errText,
		}
		if includeIO {
			inVal, outVal := a.Input, a.Output
			if red != nil {
				inVal = red.Value(inVal)
				outVal = red.Value(outVal)
			}
			as.Input, as.Output = inVal, outVal
		}
		d.Steps = append(d.Steps, as)
	}
	return d
}

func friendlyFileError(slug string, err error) error {
	var inv *wfiles.InvalidError
	if errors.As(err, &inv) {
		return codedError("VALIDATION_FAILED", inv.Error())
	}
	if errors.Is(err, wfiles.ErrConflict) {
		return codedError("CONFLICT", fmt.Sprintf("workflow %q changed on disk since it was read; read it again with read_workflow before writing", slug))
	}
	if errors.Is(err, wfiles.ErrNotFound) {
		return codedError("NOT_FOUND", fmt.Sprintf("no workflow %q; list_workflows lists the workflows there are", slug))
	}
	return err
}

func friendlyRunError(slug string, err error) error {
	if errors.Is(err, triggers.ErrStopping) {
		return codedError("UNAVAILABLE", "onq is stopping, so the run was not started")
	}
	var resume *api.ResumeError
	if errors.As(err, &resume) {
		return codedError("VALIDATION_FAILED", resume.Msg)
	}
	return friendlyFileError(slug, err)
}
