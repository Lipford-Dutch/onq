package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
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

// RerunPlan is what a rerun of a run would do: where it starts, the
// stored outputs it passes on, the finished for_each items it keeps, and
// why it would not start. One plan serves `onq rerun` (and its --check),
// REST and MCP; each words the way out in its own terms (Refusal).
type RerunPlan struct {
	RunID       int64    `json:"run_id"`
	FromStep    string   `json:"from_step"`    // "" when every step runs
	Reused      []string `json:"reused"`       // steps whose stored output is passed on
	ReusedItems []int    `json:"reused_items"` // items of from_step (a for_each) not run again
	// AllItems is set when from_step is a for_each whose list differs from
	// the run's: every item runs.
	AllItems bool `json:"all_items,omitempty"`
	// MaskedPayload is set when the payload holds values history did not
	// keep (a credential header, a secret) that no step will read.
	MaskedPayload bool       `json:"masked_payload,omitempty"`
	Meta          store.Meta `json:"-"`
	// Masked is the step the rerun is refused for because it would read a
	// value the history did not keep; nil otherwise.
	Masked    *engine.MaskedInputError `json:"-"`
	refused   error
	onFailure []error
}

// OnFailure lists the on_failure steps that would fail if a step fails,
// because they read a value the history did not keep: for REST and MCP
// when api is true, else for the CLI.
func (p *RerunPlan) OnFailure(api bool) []string {
	out := []string{}
	for _, e := range p.onFailure {
		if api {
			out = append(out, engine.ForAPI(e.Error()))
		} else {
			out = append(out, e.Error())
		}
	}
	return out
}

// Refused is why the rerun would not start, in the CLI's words, or "".
func (p *RerunPlan) Refused() string { return p.Refusal(false) }

// Refusal is why the rerun would not start, or "": for REST and MCP when
// api is true (all, from_step, payload), else for the CLI (--all, --from,
// --payload).
func (p *RerunPlan) Refusal(api bool) string {
	if p.refused == nil {
		return ""
	}
	if api {
		return engine.ForAPI(p.refused.Error())
	}
	return engine.ForRun(p.refused.Error(), p.RunID)
}

// RefusalWeb is Refusal in the run page's words: its buttons and its payload
// editor.
func (p *RerunPlan) RefusalWeb() string {
	if p.refused == nil {
		return ""
	}
	return engine.ForWeb(p.refused.Error())
}

// PlanFor plans a rerun of old with wf and payload (old's stored payload,
// or the one the request gave). By default it resumes from the step that
// failed or was cancelled, reusing the outputs of the steps before it; from
// names another step to start at, and all runs every step. It refuses as
// `onq rerun` does: for a changed step, a stored output that was redacted
// or cut, a step it can resolve whose input would hold a value the
// history did not keep, or a rerun that has not started yet. ctx carries the secrets (secrets.WithStore), to tell
// a redacted secret in the payload from text that only looks like one. The
// caller sets the Meta's Trigger and FiredBy.
func PlanFor(ctx context.Context, old *store.Run, wf *workflow.Workflow, from string, all bool, payload any) *RerunPlan {
	meta := old.Rerun(from, all)
	plan := &RerunPlan{RunID: old.ID, FromStep: meta.FromStep, Reused: []string{}, ReusedItems: []int{}, Meta: meta}
	if all && from != "" {
		plan.refused = ErrRerunOptions
		return plan
	}
	if old.StartsAt != "" && !all {
		// Its steps are not its own yet: from the beginning would repeat
		// finished work, and from its start would do that step twice.
		plan.refused = engine.NotStarted(old.StartsAt)
		return plan
	}
	err := engine.ValidateResume(wf, meta.FromStep, meta.Prior)
	var reuseErr *engine.ReuseError
	if err != nil && !errors.As(err, &reuseErr) {
		// A changed or missing step: nothing can be reused.
		plan.refused = err
		return plan
	}
	var notReused []string
	if reuseErr != nil {
		plan.refused, notReused = err, reuseErr.Steps
	}
	if meta.FromStep != "" {
		for _, p := range meta.Prior {
			if p.Name == meta.FromStep {
				break
			}
			if p.Status != out.Skipped && !slices.Contains(notReused, p.Name) {
				plan.Reused = append(plan.Reused, p.Name)
			}
		}
		if !slices.Contains(notReused, meta.FromStep) {
			kept, known := engine.ItemsKept(ctx, wf, meta.FromStep, meta.Prior, payload)
			plan.ReusedItems = append(plan.ReusedItems, kept...)
			plan.AllItems = known && len(kept) == 0 && forEachHadItems(meta)
		}
	}
	if plan.refused != nil {
		return plan
	}
	first, onFailure := engine.MaskedSteps(ctx, wf, meta.FromStep, meta.Prior, payload)
	for _, m := range onFailure {
		plan.onFailure = append(plan.onFailure, fmt.Errorf("on_failure step %q would fail if a step fails: %s", m.Step, m.Error()))
	}
	if first != nil {
		plan.refused = fmt.Errorf("cannot re-run: step %q: %s", first.Step, first.Error())
		plan.Masked = first
		return plan
	}
	plan.MaskedPayload = len(engine.MaskedFields(ctx, payload)) > 0
	return plan
}

// forEachHadItems reports whether the step meta resumes from kept finished
// items in the run, so a plan that keeps none says every item runs.
func forEachHadItems(meta store.Meta) bool {
	for _, p := range meta.Prior {
		if p.Name != meta.FromStep {
			continue
		}
		o, _ := p.Output.(map[string]any)
		results, _ := o["results"].([]any)
		for _, r := range results {
			if r != nil {
				return true
			}
		}
	}
	return false
}

// PlanRerun is PlanFor for REST and MCP: the Meta to fire with, or a
// ResumeError worded in their terms.
func PlanRerun(ctx context.Context, old *store.Run, wf *workflow.Workflow, from string, all bool, payload any) (store.Meta, error) {
	if all && from != "" {
		return store.Meta{}, ErrRerunOptions
	}
	plan := PlanFor(ctx, old, wf, from, all, payload)
	if msg := plan.Refusal(true); msg != "" {
		return store.Meta{}, &ResumeError{Msg: msg}
	}
	return plan.Meta, nil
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
