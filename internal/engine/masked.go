package engine

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// A re-run that uses a stored trigger payload may find in it a value
// history did not keep: a credential header or query value stored as
// "•••• (not stored)", or a secret stored as "•••• ${secrets.name}". Such a
// value reaching a step would be sent on as if it were real, so a step
// whose input holds one does not run.

// MaskedFields lists where payload holds a value history did not keep, as
// the paths a workflow reads them by: trigger.headers.x-api-key.
func MaskedFields(payload any) []string {
	var paths []string
	walkMasked(payload, "trigger", func(path string) { paths = append(paths, path) })
	slices.Sort(paths)
	return paths
}

var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// walkMasked calls found with the path of every string under v that holds
// a mask.
func walkMasked(v any, path string, found func(string)) {
	switch t := v.(type) {
	case string:
		if holdsMask(t) {
			found(path)
		}
	case map[string]any:
		for k, e := range t {
			walkMasked(e, childPath(path, k), found)
		}
	case []any:
		for i, e := range t {
			walkMasked(e, path+"["+strconv.Itoa(i)+"]", found)
		}
	}
}

func childPath(path, key string) string {
	if plainKey.MatchString(key) {
		return path + "." + key
	}
	return path + "[" + strconv.Quote(key) + "]"
}

func holdsMask(s string) bool {
	return strings.Contains(s, redactedMark) || strings.Contains(s, notStoredMark)
}

// inputHoldsMask reports whether a resolved input holds a mask anywhere.
func inputHoldsMask(v any) bool {
	found := false
	walkMasked(v, "", func(string) { found = true })
	if m, ok := v.(map[string]any); ok && !found {
		for k := range m {
			found = found || holdsMask(k)
		}
	}
	return found
}

type maskedKey struct{}

// withMaskedPayload marks ctx as a re-run whose payload holds masks.
func withMaskedPayload(ctx context.Context) context.Context {
	return context.WithValue(ctx, maskedKey{}, true)
}

// MaskedInputError is the refusal for a step whose input uses a value the
// history did not keep. Fields names the trigger fields it read, when they
// could be told.
type MaskedInputError struct {
	Step   string
	Fields []string
}

func (e *MaskedInputError) Error() string {
	what := "a value the history did not keep"
	if len(e.Fields) > 0 {
		what += " (" + strings.Join(e.Fields, ", ") + ")"
	}
	return "its input uses " + what + ": re-run with a payload that has it " + cliPayloadWay
}

// checkMaskedInput fails a step of a masked re-run whose resolved input in
// holds a mask. It resolves the step once more against a payload whose
// masked values are marked one by one, to name the fields it read.
func checkMaskedInput(ctx context.Context, st *workflow.Step, vars workflow.Vars, in any) error {
	if ctx.Value(maskedKey{}) == nil || !inputHoldsMask(in) {
		return nil
	}
	return &MaskedInputError{Step: st.Name, Fields: fieldsRead(ctx, st.Config, vars)}
}

// fieldsRead is which masked trigger fields config reads, found by
// resolving it against a copy of the payload with each masked value
// replaced by a marker of its own.
func fieldsRead(ctx context.Context, config *steps.Node, vars workflow.Vars) []string {
	var paths []string
	probe := markMasked(vars.Trigger, "trigger", &paths)
	vars.Trigger = probe
	got, err := workflow.Resolve(ctx, config, vars)
	if err != nil {
		return nil
	}
	var used []string
	walkStrings(got, func(s string) {
		for i, p := range paths {
			if strings.Contains(s, marker(i)) && !slices.Contains(used, p) {
				used = append(used, p)
			}
		}
	})
	slices.Sort(used)
	return used
}

func marker(i int) string { return fmt.Sprintf("\x00onq-masked-%d\x00", i) }

// markMasked copies v, replacing each string that holds a mask with a
// marker, and appends its path to paths.
func markMasked(v any, path string, paths *[]string) any {
	switch t := v.(type) {
	case string:
		if holdsMask(t) {
			*paths = append(*paths, path)
			return marker(len(*paths) - 1)
		}
		return t
	case map[string]any:
		cp := make(map[string]any, len(t))
		for k, e := range t {
			cp[k] = markMasked(e, childPath(path, k), paths)
		}
		return cp
	case []any:
		cp := make([]any, len(t))
		for i, e := range t {
			cp[i] = markMasked(e, path+"["+strconv.Itoa(i)+"]", paths)
		}
		return cp
	}
	return v
}

func walkStrings(v any, f func(string)) {
	switch t := v.(type) {
	case string:
		f(t)
	case map[string]any:
		for k, e := range t {
			f(k)
			walkStrings(e, f)
		}
	case []any:
		for _, e := range t {
			walkStrings(e, f)
		}
	}
}

// MaskedStep finds, before a re-run starts, the first step it would run
// whose input uses a value history did not keep: the steps from from (all
// of them when from is ""), resolved against payload and the outputs in
// prior that the re-run reuses. A step that cannot be resolved yet, because
// it reads a step that has not run or its if cannot be told, is left to the
// run itself, which fails it then. It returns nil when payload holds no
// such value.
func MaskedStep(ctx context.Context, wf *workflow.Workflow, from string, prior []StepResult, payload any) *MaskedInputError {
	if len(MaskedFields(payload)) == 0 {
		return nil
	}
	ctx = withMaskedPayload(ctx)
	vars := planVars(wf, from, prior, payload)
	started := from == ""
	for _, st := range wf.Steps {
		if st.Name == from {
			started = true
		}
		if !started {
			continue
		}
		if st.If != nil {
			v, err := workflow.Resolve(ctx, st.If, vars)
			if b, ok := v.(bool); err != nil || !ok || !b {
				continue
			}
		}
		if st.ForEach != nil {
			raw, err := workflow.Resolve(ctx, st.ForEach, vars)
			items, _ := raw.([]any)
			if err != nil {
				continue
			}
			for i, item := range items {
				iv := vars
				iv.Item, iv.Index = item, int64(i)
				if in, err := workflow.Resolve(ctx, st.Config, iv); err == nil {
					if e := checkMaskedInput(ctx, st, iv, in); e != nil {
						return e.(*MaskedInputError)
					}
				}
			}
			continue
		}
		if in, err := workflow.Resolve(ctx, st.Config, vars); err == nil {
			if e := checkMaskedInput(ctx, st, vars, in); e != nil {
				return e.(*MaskedInputError)
			}
		}
	}
	return nil
}

// ItemsKept is which items of the for_each step from a resume keeps, the
// ones that finished in prior, given the list payload gives now: none when
// the list differs from the one the run had. known is false when the list
// cannot be told before the run (it reads a step that has not run).
func ItemsKept(ctx context.Context, wf *workflow.Workflow, from string, prior []StepResult, payload any) (kept []int, known bool) {
	for i, st := range wf.Steps {
		if st.Name != from || i >= len(prior) {
			continue
		}
		prev := forEachPriorOf(st, prior[i])
		if prev == nil {
			return nil, true
		}
		raw, err := workflow.Resolve(ctx, st.ForEach, planVars(wf, from, prior, payload))
		items, ok := raw.([]any)
		if err != nil || !ok {
			for j, r := range prev.results {
				if r != nil {
					kept = append(kept, j)
				}
			}
			return kept, false
		}
		for j, r := range prev.reuse(items) {
			if r != nil {
				kept = append(kept, j)
			}
		}
		return kept, true
	}
	return nil, true
}

// planVars are the values a re-run's steps see before it starts: the
// payload, and the outputs of the steps it reuses. Every secret resolves to
// a stand-in: the plan only looks for masks, and never shows a value.
func planVars(wf *workflow.Workflow, from string, prior []StepResult, payload any) workflow.Vars {
	if payload == nil {
		payload = map[string]any{}
	}
	vars := workflow.Vars{Trigger: payload, Steps: map[string]any{}, StepRan: map[string]bool{}, Secrets: standIn{}, RunWorkflow: wf.Slug}
	if from == "" {
		return vars
	}
	for i, st := range wf.Steps {
		if st.Name == from || i >= len(prior) {
			break
		}
		if p := prior[i]; p.Status != out.Skipped {
			vars.Steps[st.Name], vars.StepRan[st.Name] = p.Output, true
		}
	}
	return vars
}

// standIn is a secrets store in which every name has a value.
type standIn struct{}

func (standIn) Get(string) (string, bool) { return "secret-stand-in", true }
func (standIn) Names() []string           { return nil }
