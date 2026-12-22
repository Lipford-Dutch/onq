package engine

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// A re-run that uses a stored trigger payload may find in it a value
// history did not keep: a credential header or query value stored as
// "•••• (not stored)", or a secret stored as "•••• ${secrets.name}". A step
// whose expressions depend on such a value (its if, its for_each list, or
// its input, however the expression transforms it) does not run: what it
// would send or decide would come from the placeholder, not the value.
// Whether an expression depends on a value is decided by evaluating it with
// that value unknown (workflow.Reads), never by looking for the mask text.

// maskedLeaf is one value history did not keep: its path as a workflow
// reads it (trigger.headers["x-api-key"]) and as keys from trigger.
type maskedLeaf struct {
	path string
	keys []any
}

// maskedLeaves lists the values in payload history did not keep: a header
// or query value stored as "•••• (not stored)", and any text holding the
// mark of a redacted secret that sec has (a nil sec has every secret). A
// body field a caller sent that merely holds the mask text, or the mark of
// a secret there is none of, is not one: history kept what was sent.
func maskedLeaves(payload any, sec secrets.Store) []maskedLeaf {
	var leaves []maskedLeaf
	var walk func(v any, path string, keys []any)
	walk = func(v any, path string, keys []any) {
		switch t := v.(type) {
		case string:
			credential := len(keys) == 2 && (keys[0] == "headers" || keys[0] == "query") && t == notStoredMark
			if credential || redactsKnownSecret(t, sec) {
				leaves = append(leaves, maskedLeaf{path: path, keys: slices.Clone(keys)})
			}
		case map[string]any:
			for k, e := range t {
				walk(e, childPath(path, k), append(keys, k))
			}
		case []any:
			for i, e := range t {
				walk(e, path+"["+strconv.Itoa(i)+"]", append(keys, i))
			}
		}
	}
	walk(payload, "trigger", nil)
	slices.SortFunc(leaves, func(a, b maskedLeaf) int { return strings.Compare(a.path, b.path) })
	return leaves
}

var secretMark = regexp.MustCompile(`•••• \$\{secrets\.([a-z0-9_]+)\}`)

// redactsKnownSecret reports whether t holds the mark of a secret sec has.
func redactsKnownSecret(t string, sec secrets.Store) bool {
	for _, m := range secretMark.FindAllStringSubmatch(t, -1) {
		if sec == nil {
			return true
		}
		if _, ok := sec.Get(m[1]); ok {
			return true
		}
	}
	return false
}

// MaskedFields lists where payload holds a value history did not keep, as
// the paths a workflow reads them by: trigger.headers["x-api-key"]. The
// secrets in ctx (secrets.WithStore) tell a redacted secret from text that
// only looks like one; with none, every such text counts.
func MaskedFields(ctx context.Context, payload any) []string {
	var paths []string
	for _, l := range maskedLeaves(payload, secrets.FromContext(ctx)) {
		paths = append(paths, l.path)
	}
	return paths
}

var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func childPath(path, key string) string {
	if plainKey.MatchString(key) {
		return path + "." + key
	}
	return path + "[" + strconv.Quote(key) + "]"
}

type maskedKey struct{}

// withMaskedPayload marks ctx as a re-run whose payload holds values
// history did not keep.
func withMaskedPayload(ctx context.Context) context.Context {
	return context.WithValue(ctx, maskedKey{}, true)
}

// MaskedInputError is the refusal for a step whose if, for_each list or
// input depends on a value the history did not keep. Fields names the
// trigger fields it read.
type MaskedInputError struct {
	Step   string
	Part   string // "if", "for_each list" or "input"
	Fields []string
}

func (e *MaskedInputError) Error() string {
	what := "a value the history did not keep"
	if len(e.Fields) > 0 {
		what += " (" + strings.Join(e.Fields, ", ") + ")"
	}
	return "its " + e.Part + " uses " + what + ": re-run with a payload that has it " + cliPayloadWay
}

// checkMasked is the refusal for part of st (its if, for_each list or
// input, in n) when a masked re-run's n depends on a masked value, or nil.
func checkMasked(ctx context.Context, st *workflow.Step, partName string, n *steps.Node, vars workflow.Vars) error {
	if ctx.Value(maskedKey{}) == nil || n == nil {
		return nil
	}
	if fields := maskedReads(ctx, n, vars); len(fields) > 0 {
		return &MaskedInputError{Step: st.Name, Part: partName, Fields: fields}
	}
	return nil
}

// maskedReads names the masked trigger fields n depends on with vars.
func maskedReads(ctx context.Context, n *steps.Node, vars workflow.Vars) []string {
	leaves := maskedLeaves(vars.Trigger, secrets.FromContext(ctx))
	if len(leaves) == 0 {
		return nil
	}
	keys := make([][]any, len(leaves))
	for i, l := range leaves {
		keys[i] = l.keys
	}
	var fields []string
	for _, i := range workflow.Reads(ctx, n, vars, keys) {
		fields = append(fields, leaves[i].path)
	}
	return fields
}

// MaskedSteps finds, before a re-run starts, the steps whose if, for_each
// list or input would depend on a value history did not keep: the first
// such step among the steps it would run (from from, all of them when from
// is ""), and every such on_failure step, which would fail if a step fails.
// Each is resolved against payload and the outputs in prior that the
// re-run reuses. A step whose if cannot be told yet (it reads a step that
// has not run) is left to the run, which checks it then.
func MaskedSteps(ctx context.Context, wf *workflow.Workflow, from string, prior []StepResult, payload any) (first *MaskedInputError, onFailure []*MaskedInputError) {
	if len(maskedLeaves(payload, secrets.FromContext(ctx))) == 0 {
		return nil, nil
	}
	ctx = withMaskedPayload(ctx)
	vars := planVars(wf, from, prior, payload)
	started := from == ""
	for _, st := range wf.Steps {
		if st.Name == from {
			started = true
		}
		if started && first == nil {
			first = stepMasked(ctx, st, vars)
		}
	}
	for _, st := range wf.OnFailure {
		if e := stepMasked(ctx, st, vars); e != nil {
			onFailure = append(onFailure, e)
		}
	}
	return first, onFailure
}

// stepMasked is the refusal for st, resolved ahead with vars, or nil.
func stepMasked(ctx context.Context, st *workflow.Step, vars workflow.Vars) *MaskedInputError {
	as := func(err error) *MaskedInputError {
		if err == nil {
			return nil
		}
		return err.(*MaskedInputError)
	}
	if st.If != nil {
		if e := as(checkMasked(ctx, st, "if", st.If, vars)); e != nil {
			return e
		}
		v, err := workflow.Resolve(ctx, st.If, vars)
		if b, ok := v.(bool); err != nil || !ok || !b {
			return nil
		}
	}
	if st.ForEach == nil {
		return as(checkMasked(ctx, st, "input", st.Config, vars))
	}
	if e := as(checkMasked(ctx, st, "for_each list", st.ForEach, vars)); e != nil {
		return e
	}
	raw, err := workflow.Resolve(ctx, st.ForEach, vars)
	items, _ := raw.([]any)
	if err != nil {
		return nil
	}
	for i, item := range items {
		iv := vars
		iv.Item, iv.Index = item, int64(i)
		if e := as(checkMasked(ctx, st, "input", st.Config, iv)); e != nil {
			return e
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
