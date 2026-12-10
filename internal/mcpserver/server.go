// Package mcpserver exposes OnQ's workflows and run history as an MCP server,
// over stdio (`onq mcp serve`) and over stateless streamable HTTP (`POST /mcp`).
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/store"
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
	RunWorkflow(ctx context.Context, slug string, payload any, rerunOf int64) (RunResult, error)
	ListRuns(f store.Filter) ([]store.Run, error)
	GetRun(id int64) (*store.Run, error)
	// Redactor hides the secrets in what the tools return. When it fails,
	// they return its error and nothing else.
	Redactor() (*secrets.Redactor, error)
}

// WorkflowSummary matches `onq list --json`.
type WorkflowSummary struct {
	Slug    string `json:"slug"`
	File    string `json:"file"`
	Name    string `json:"name"`
	Trigger string `json:"trigger"`
	Detail  string `json:"detail"`
	Steps   int    `json:"steps"`
	Valid   bool   `json:"valid"`
}

// RunResult is returned by run_workflow and rerun.
type RunResult struct {
	RunID    int64  `json:"run_id"`
	Workflow string `json:"workflow"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
	RerunOf  *int64 `json:"rerun_of,omitempty"`
}

// RunSummary matches `onq runs --json`.
type RunSummary struct {
	ID         int64   `json:"id"`
	Workflow   string  `json:"workflow"`
	Trigger    string  `json:"trigger"`
	Status     string  `json:"status"`
	Started    string  `json:"started"`
	Finished   *string `json:"finished"`
	DurationMS *int64  `json:"duration_ms"`
	Error      string  `json:"error"`
	RerunOf    *int64  `json:"rerun_of"`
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
	Input      any    `json:"input"`
	Output     any    `json:"output"`
	Error      string `json:"error"`
}

// RunDetail matches `onq show --json`.
type RunDetail struct {
	RunSummary
	Payload any              `json:"payload"`
	Steps   []AttemptSummary `json:"steps"`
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
	Slug string `json:"slug,omitempty" jsonschema:"Optional workflow slug used in error messages (without .yaml)"`
	Text string `json:"text" jsonschema:"Workflow YAML text to validate"`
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
	Slug string `json:"slug"`
	File string `json:"file"`
	Hash string `json:"hash"`
}

type deleteWorkflowInput struct {
	Slug string `json:"slug" jsonschema:"Workflow slug to delete (file name without .yaml)"`
}

type deleteWorkflowOutput struct {
	Slug    string `json:"slug"`
	Deleted bool   `json:"deleted"`
}

type runWorkflowInput struct {
	Slug    string `json:"slug" jsonschema:"Workflow slug (file name without .yaml)"`
	Payload any    `json:"payload,omitempty" jsonschema:"Optional JSON trigger payload (defaults to {})"`
}

type listRunsInput struct {
	Workflow string `json:"workflow,omitempty" jsonschema:"Filter by workflow slug"`
	Status   string `json:"status,omitempty" jsonschema:"Filter by status: running, ok, failed or skipped"`
	Before   int64  `json:"before,omitempty" jsonschema:"Only return runs with id less than this"`
	Limit    int    `json:"limit,omitempty" jsonschema:"Maximum number of runs to return (default 20, max 100)"`
}

type listRunsOutput struct {
	Runs []RunSummary `json:"runs"`
}

type runIDInput struct {
	ID int64 `json:"id" jsonschema:"Run ID"`
}

// NewServer constructs an MCP server wired to b with all OnQ tools registered.
func NewServer(b Backend, version string) *sdk.Server {
	if version == "" {
		version = "dev"
	}
	s := sdk.NewServer(&sdk.Implementation{Name: "onq", Version: version}, nil)

	sdk.AddTool(s, &sdk.Tool{
		Name:        "list_workflows",
		Description: "List all workflow files in OnQ with their slug, name, trigger, step count and validity.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, _ emptyInput) (*sdk.CallToolResult, listWorkflowsOutput, error) {
		list, err := b.ListWorkflows(ctx)
		if err != nil {
			return nil, listWorkflowsOutput{}, err
		}
		if list == nil {
			list = []WorkflowSummary{}
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, listWorkflowsOutput{}, err
		}
		if red != nil {
			for i := range list {
				list[i].Name = red.String(list[i].Name)
				list[i].Detail = red.String(list[i].Detail)
			}
		}
		return nil, listWorkflowsOutput{Workflows: list}, nil
	})

	sdk.AddTool(s, &sdk.Tool{
		Name:        "read_workflow",
		Description: "Read a workflow file's YAML text and its SHA-256 hash by slug. Any literal secret values in the file are hidden in the returned text.",
	}, func(_ context.Context, _ *sdk.CallToolRequest, in readWorkflowInput) (*sdk.CallToolResult, readWorkflowOutput, error) {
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

	sdk.AddTool(s, &sdk.Tool{
		Name:        "validate_workflow",
		Description: "Validate workflow YAML text against OnQ's format, secrets and configured MCP servers without writing to disk.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in validateWorkflowInput) (*sdk.CallToolResult, validateWorkflowOutput, error) {
		v, err := b.Files().Validate(ctx, in.Slug, in.Text)
		if err != nil {
			return nil, validateWorkflowOutput{}, err
		}
		return nil, validateWorkflowOutput{OK: v.OK, File: v.File, Errors: v.Errors, Messages: v.Messages}, nil
	})

	sdk.AddTool(s, &sdk.Tool{
		Name:        "write_workflow",
		Description: "Create or replace a workflow file by slug. Refuses invalid YAML or a stale expected_hash without modifying disk.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in writeWorkflowInput) (*sdk.CallToolResult, writeWorkflowOutput, error) {
		f, err := b.Files().Save(ctx, in.Slug, in.Text, in.ExpectedHash)
		if err != nil {
			return nil, writeWorkflowOutput{}, friendlyFileError(in.Slug, err)
		}
		b.AfterChange()
		return nil, writeWorkflowOutput{Slug: f.Slug, File: f.File, Hash: f.Hash}, nil
	})

	sdk.AddTool(s, &sdk.Tool{
		Name:        "delete_workflow",
		Description: "Delete a workflow file by slug. Its past runs remain in history.",
	}, func(_ context.Context, _ *sdk.CallToolRequest, in deleteWorkflowInput) (*sdk.CallToolResult, deleteWorkflowOutput, error) {
		if err := b.Files().Delete(in.Slug); err != nil {
			return nil, deleteWorkflowOutput{}, friendlyFileError(in.Slug, err)
		}
		b.AfterChange()
		return nil, deleteWorkflowOutput{Slug: in.Slug, Deleted: true}, nil
	})

	sdk.AddTool(s, &sdk.Tool{
		Name:        "run_workflow",
		Description: "Run a workflow by slug with an optional JSON trigger payload and return its run ID and status.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in runWorkflowInput) (*sdk.CallToolResult, RunResult, error) {
		payload, err := decodePayload(in.Payload)
		if err != nil {
			return nil, RunResult{}, fmt.Errorf("payload is not valid JSON: %v", err)
		}
		res, err := b.RunWorkflow(ctx, in.Slug, payload, 0)
		if err != nil {
			return nil, RunResult{}, friendlyRunError(in.Slug, err)
		}
		return nil, res, nil
	})

	sdk.AddTool(s, &sdk.Tool{
		Name:        "list_runs",
		Description: "List recent workflow runs, newest first, with optional workflow, status, before and limit filters.",
	}, func(_ context.Context, _ *sdk.CallToolRequest, in listRunsInput) (*sdk.CallToolResult, listRunsOutput, error) {
		if in.Status != "" && !validStatus(in.Status) {
			return nil, listRunsOutput{}, fmt.Errorf("unknown status %q; use running, ok, failed or skipped", in.Status)
		}
		limit := in.Limit
		if limit <= 0 {
			limit = defaultRunsLimit
		}
		if limit > maxRunsLimit {
			limit = maxRunsLimit
		}
		runs, err := b.ListRuns(store.Filter{
			Workflow: in.Workflow,
			Status:   in.Status,
			Before:   in.Before,
			Limit:    limit,
		})
		if err != nil {
			return nil, listRunsOutput{}, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, listRunsOutput{}, err
		}
		list := make([]RunSummary, 0, len(runs))
		for _, r := range runs {
			list = append(list, summarizeRun(r, red))
		}
		return nil, listRunsOutput{Runs: list}, nil
	})

	sdk.AddTool(s, &sdk.Tool{
		Name:        "read_run",
		Description: "Read one run and every attempt of its steps by run ID, with secrets redacted.",
	}, func(_ context.Context, _ *sdk.CallToolRequest, in runIDInput) (*sdk.CallToolResult, RunDetail, error) {
		if in.ID <= 0 {
			return nil, RunDetail{}, fmt.Errorf("%d is not a run id; run ids are positive numbers, as list_runs lists them", in.ID)
		}
		run, err := b.GetRun(in.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, RunDetail{}, fmt.Errorf("no run %d; list_runs lists the runs there are", in.ID)
		}
		if err != nil {
			return nil, RunDetail{}, err
		}
		red, err := b.Redactor()
		if err != nil {
			return nil, RunDetail{}, err
		}
		return nil, detailRun(run, red), nil
	})

	sdk.AddTool(s, &sdk.Tool{
		Name:        "rerun",
		Description: "Start a new run of a past run's workflow using its stored (redacted) payload.",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in runIDInput) (*sdk.CallToolResult, RunResult, error) {
		if in.ID <= 0 {
			return nil, RunResult{}, fmt.Errorf("%d is not a run id; run ids are positive numbers, as list_runs lists them", in.ID)
		}
		old, err := b.GetRun(in.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, RunResult{}, fmt.Errorf("no run %d; list_runs lists the runs there are", in.ID)
		}
		if err != nil {
			return nil, RunResult{}, err
		}
		res, err := b.RunWorkflow(ctx, old.Workflow, old.Payload, old.ID)
		if err != nil {
			return nil, RunResult{}, friendlyRunError(old.Workflow, err)
		}
		return nil, res, nil
	})

	return s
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
	case out.Running, out.OK, out.Failed, out.Skipped:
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
		ID:       r.ID,
		Workflow: r.Workflow,
		Trigger:  r.Trigger,
		Status:   r.Status,
		Started:  utcTime(r.Started),
		Error:    errText,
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

func detailRun(run *store.Run, red *secrets.Redactor) RunDetail {
	payload := run.Payload
	if red != nil {
		payload = red.Value(payload)
	}
	d := RunDetail{
		RunSummary: summarizeRun(*run, red),
		Payload:    payload,
		Steps:      make([]AttemptSummary, 0, len(run.Steps)),
	}
	for _, a := range run.Steps {
		inVal, outVal, errText := a.Input, a.Output, a.Error
		if red != nil {
			inVal = red.Value(inVal)
			outVal = red.Value(outVal)
			errText = red.String(errText)
		}
		d.Steps = append(d.Steps, AttemptSummary{
			Name:       a.Name,
			Kind:       a.Kind,
			Status:     a.Status,
			Attempt:    a.Attempt,
			Attempts:   a.Attempts,
			Stopped:    a.Stopped,
			Started:    utcTime(a.Started),
			DurationMS: a.Duration.Milliseconds(),
			Input:      inVal,
			Output:     outVal,
			Error:      errText,
		})
	}
	return d
}

func friendlyFileError(slug string, err error) error {
	var inv *wfiles.InvalidError
	if errors.As(err, &inv) {
		return errors.New(inv.Error())
	}
	if errors.Is(err, wfiles.ErrConflict) {
		return fmt.Errorf("workflow %q changed on disk since it was read; read it again with read_workflow before writing", slug)
	}
	if errors.Is(err, wfiles.ErrNotFound) {
		return fmt.Errorf("no workflow %q; list_workflows lists the workflows there are", slug)
	}
	return err
}

func friendlyRunError(slug string, err error) error {
	if errors.Is(err, triggers.ErrStopping) {
		return errors.New("onq is stopping, so the run was not started")
	}
	return friendlyFileError(slug, err)
}
