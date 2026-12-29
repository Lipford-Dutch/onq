package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// DryRunIfState values describe how a step's if: condition evaluated during a dry run.
const (
	IfNone       = "none"
	IfTrue       = "true"
	IfFalse      = "false"
	IfUnresolved = "unresolved"
	IfError      = "error"
)

// DryRunRedactor hides real secret values from dry-run preview output.
type DryRunRedactor interface {
	String(string) string
	Value(any) any
}

// DryRunOptions configures DryRun. Neither Secrets nor Redactor is required;
// raw secret values are NEVER expanded into dry-run output.
type DryRunOptions struct {
	Secrets     secrets.Store  // optional: used only for secret names and redacting payload/errors
	SecretNames []string       // optional: secret names when Secrets is nil
	Redactor    DryRunRedactor // optional: overrides default redactor derived from Secrets
}

// DryRunStep is the preview of one step in a dry run.
type DryRunStep struct {
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Phase        string   `json:"phase,omitempty"`
	If           string   `json:"if,omitempty"`
	IfStatus     string   `json:"if_status"`
	IfError      string   `json:"if_error,omitempty"`
	WouldRun     string   `json:"would_run"`
	Config       any      `json:"config,omitempty"`
	ConfigErrors []string `json:"config_errors,omitempty"`
	Unresolved   []string `json:"unresolved,omitempty"`
	ForEachCount *int     `json:"for_each_count,omitempty"`
	ForEachError string   `json:"for_each_error,omitempty"`
}

// DryRunResult is the structured preview returned by DryRun.
type DryRunResult struct {
	Workflow string       `json:"workflow"`
	Payload  any          `json:"payload"`
	Steps    []DryRunStep `json:"steps"`
	Errors   []string     `json:"errors,omitempty"`
}

// maskedSecrets implements secrets.Store by returning redacted placeholders
// instead of real secret values, guaranteeing raw secrets never enter CEL
// evaluation or dry-run output.
type maskedSecrets struct {
	names []string
	set   map[string]bool
}

func newMaskedSecrets(store secrets.Store, extraNames []string) maskedSecrets {
	set := map[string]bool{}
	if store != nil {
		for _, n := range store.Names() {
			set[n] = true
		}
	}
	for _, n := range extraNames {
		if n != "" {
			set[n] = true
		}
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	return maskedSecrets{names: names, set: set}
}

func (m maskedSecrets) Get(name string) (string, bool) {
	if m.set[name] {
		return "•••• ${secrets." + name + "}", true
	}
	return "", false
}

func (m maskedSecrets) Names() []string {
	out := make([]string, len(m.names))
	copy(out, m.names)
	return out
}

// DryRun evaluates a workflow's if: conditions, for_each expressions, and step
// config expressions against payload without executing any step (no HTTP,
// command, MCP, agent, or store side effects) and without ever exposing raw
// secret values.
func DryRun(ctx context.Context, wf *workflow.Workflow, payload any, opts DryRunOptions) *DryRunResult {
	if payload == nil {
		payload = map[string]any{}
	}
	red := opts.Redactor
	if red == nil {
		if opts.Secrets != nil {
			red = secrets.NewRedactor(opts.Secrets)
		} else {
			red = secrets.NewRedactor(secrets.Map{})
		}
	}
	masked := newMaskedSecrets(opts.Secrets, opts.SecretNames)

	res := &DryRunResult{
		Workflow: wf.Slug,
		Payload:  red.Value(payload),
		Steps:    make([]DryRunStep, 0, len(wf.Steps)+len(wf.OnFailure)),
	}

	vars := workflow.Vars{
		Trigger:     payload,
		Steps:       map[string]any{},
		StepRan:     map[string]bool{},
		Secrets:     masked,
		RunID:       0,
		RunWorkflow: wf.Slug,
	}

	for _, st := range wf.Steps {
		ds := dryRunStep(ctx, st, "", vars, red)
		res.Steps = append(res.Steps, ds)
		collectDryRunErrors(res, ds)
		if ds.WouldRun == "yes" {
			vars.StepRan[st.Name] = true
		} else if ds.WouldRun == "no" {
			vars.StepRan[st.Name] = false
		}
	}

	if len(wf.OnFailure) > 0 {
		failVars := vars
		failVars.RunError = "<dry-run: simulated failure>"
		failVars.RunFailedStep = "<dry-run>"
		for _, st := range wf.OnFailure {
			ds := dryRunStep(ctx, st, "on_failure", failVars, red)
			res.Steps = append(res.Steps, ds)
			collectDryRunErrors(res, ds)
		}
	}

	return res
}

func collectDryRunErrors(res *DryRunResult, ds DryRunStep) {
	if ds.IfError != "" {
		res.Errors = append(res.Errors, fmt.Sprintf("step %q: if: %s", ds.Name, ds.IfError))
	}
	if ds.ForEachError != "" {
		res.Errors = append(res.Errors, fmt.Sprintf("step %q: for_each: %s", ds.Name, ds.ForEachError))
	}
	for _, e := range ds.ConfigErrors {
		res.Errors = append(res.Errors, fmt.Sprintf("step %q: %s", ds.Name, e))
	}
}

func dryRunStep(ctx context.Context, st *workflow.Step, phase string, vars workflow.Vars, red DryRunRedactor) DryRunStep {
	ds := DryRunStep{
		Name:     st.Name,
		Kind:     st.Kind,
		Phase:    phase,
		IfStatus: IfNone,
		WouldRun: "yes",
	}

	if st.If != nil {
		if raw, ok := st.If.Value.(string); ok {
			ds.If = red.String(strings.TrimSpace(raw))
		} else {
			ds.If = red.String(fmt.Sprint(st.If.Value))
		}
		v, err := workflow.Resolve(ctx, st.If, vars)
		switch {
		case err != nil && errors.Is(err, workflow.ErrStepUnresolved):
			ds.IfStatus = IfUnresolved
			ds.WouldRun = "maybe"
			ds.Unresolved = append(ds.Unresolved, red.String("if: "+err.Error()))
		case err != nil:
			ds.IfStatus = IfError
			ds.IfError = red.String(err.Error())
			ds.WouldRun = "no"
			return ds
		default:
			b, ok := v.(bool)
			if !ok {
				ds.IfStatus = IfError
				ds.IfError = red.String(fmt.Sprintf("gave %v, not true or false", v))
				ds.WouldRun = "no"
				return ds
			}
			if b {
				ds.IfStatus = IfTrue
				ds.WouldRun = "yes"
			} else {
				ds.IfStatus = IfFalse
				ds.WouldRun = "no"
				return ds
			}
		}
	}

	cfgVars := vars
	forEachUnresolved := false
	if st.ForEach != nil {
		rawItems, err := workflow.Resolve(ctx, st.ForEach, vars)
		switch {
		case err != nil && errors.Is(err, workflow.ErrStepUnresolved):
			forEachUnresolved = true
			ds.Unresolved = append(ds.Unresolved, red.String("for_each: "+err.Error()))
		case err != nil:
			ds.ForEachError = red.String(err.Error())
			return ds
		default:
			items, ok := rawItems.([]any)
			if !ok {
				ds.ForEachError = fmt.Sprintf("must give a list, got %s", steps.ResolvedType(rawItems))
				return ds
			}
			n := len(items)
			ds.ForEachCount = &n
			if n > workflow.MaxForEachItems {
				ds.ForEachError = fmt.Sprintf("has %d items; at most %d are allowed", n, workflow.MaxForEachItems)
				return ds
			}
			if n == 0 {
				return ds
			}
			cfgVars.Item = items[0]
			cfgVars.Index = 0
		}
	}

	cfg, unres, errs := workflow.ResolvePartial(ctx, st.Config, cfgVars)
	ds.Config = red.Value(cfg)
	for _, u := range unres {
		ds.Unresolved = append(ds.Unresolved, red.String(u))
	}
	for _, e := range errs {
		if forEachUnresolved {
			ds.Unresolved = append(ds.Unresolved, red.String(e))
		} else {
			ds.ConfigErrors = append(ds.ConfigErrors, red.String(e))
		}
	}
	return ds
}
