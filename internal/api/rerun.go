package api

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/tokens"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// ErrRerunOptions is a rerun asked for both all and from_step.
var ErrRerunOptions = errors.New("choose all or from_step")

// ResumeError is a rerun that cannot resume where it was asked to: the
// sentence the CLI, REST and MCP all give, with the run id filled in.
type ResumeError struct{ Msg string }

func (e *ResumeError) Error() string { return e.Msg }

// PlanRerun is what a rerun of old with wf does, for REST and MCP alike: by
// default it resumes from the step that failed or was cancelled, reusing the
// outputs of the steps before it; from names another step to start at, and
// all runs every step. It refuses as `onq rerun` does: a ResumeError for a
// changed step or a stored output that was redacted or cut. The caller sets
// the Meta's Trigger and FiredBy.
func PlanRerun(old *store.Run, wf *workflow.Workflow, from string, all bool) (store.Meta, error) {
	if all && from != "" {
		return store.Meta{}, ErrRerunOptions
	}
	meta := old.Rerun(from, all)
	if err := engine.ValidateResume(wf, meta.FromStep, meta.Prior); err != nil {
		return store.Meta{}, &ResumeError{Msg: engine.ForRun(err.Error(), old.ID)}
	}
	return meta, nil
}

// IdempotencyScope is the scope an Idempotency-Key is kept under: the
// request's own scope and the caller, so one token never receives the
// answer to another's request.
func IdempotencyScope(scope string, p tokens.Principal) string {
	who := p.ID
	if who == "" {
		who = "name:" + p.Name
	}
	return scope + "|" + who
}

// RunIdempotency is the scope and fingerprint of a run of slug with payload,
// the same over REST and MCP, so one key used on both starts one run.
func RunIdempotency(slug string, p tokens.Principal, payload any) (scope, fingerprint string) {
	scope = IdempotencyScope("run:"+slug, p)
	return scope, store.Fingerprint(scope, map[string]any{"payload": payload})
}

// RerunIdempotency is RunIdempotency for a rerun of run id; payload is nil
// when the request gave none.
func RerunIdempotency(id int64, p tokens.Principal, from string, all bool, payload any) (scope, fingerprint string) {
	scope = IdempotencyScope(fmt.Sprintf("rerun:%d", id), p)
	return scope, store.Fingerprint(scope, map[string]any{"run_id": id, "from_step": from, "all": all, "payload": payload})
}

// RunTriggerOutside says why p may not save text, or "": a token limited to
// some workflows may not write an on.run trigger that watches a workflow
// outside its list (or every workflow, with no workflows key), since the
// run it starts reads the watched run's error.
func RunTriggerOutside(p tokens.Principal, text string) string {
	allowed := p.WorkflowFilter()
	if allowed == nil {
		return ""
	}
	wf, _ := workflow.Parse("check.yaml", []byte(text), secrets.Map{})
	if wf == nil || wf.Trigger.Kind != workflow.Run {
		return ""
	}
	if len(wf.Trigger.RunWorkflows) == 0 {
		return fmt.Sprintf("on.run without workflows watches every workflow; token %q may use only %s, so list them in on.run.workflows", p.Name, strings.Join(allowed, ", "))
	}
	for _, s := range wf.Trigger.RunWorkflows {
		if !p.AllowsWorkflow(s) {
			return fmt.Sprintf("on.run.workflows names %q; token %q may not use that workflow", s, p.Name)
		}
	}
	return ""
}

// OnlineScope is the scope that starts configured MCP servers: listing a
// server's tools, or validating a workflow online, runs its command.
const OnlineScope = tokens.ScopeRun

// Why the two things that start MCP servers need OnlineScope, said in the
// 403 a read token gets, over REST and MCP alike.
const (
	WhyToolsNeedRun  = "listing its tools starts the configured server"
	WhyOnlineNeedRun = "online validation starts the configured MCP servers"
)

// LacksScope is the sentence for p lacking need, with why when there is one.
func LacksScope(p tokens.Principal, need tokens.Scope, why string) string {
	msg := fmt.Sprintf("token %q lacks required scope %q", p.Name, need)
	if why != "" {
		msg += ": " + why
	}
	return msg
}
