package workflow

import (
	"context"

	"github.com/Lipford-Dutch/onq/internal/steps"
)

// Link checks each step whose kind is a steps.Linker against what lies
// outside the file (config.yaml, and live servers when online), with ctx
// carrying what the kinds need. Errors are in file order.
func Link(ctx context.Context, wf *Workflow, online bool) []Error {
	p := &parser{file: wf.File, wf: wf}
	for i, st := range wf.Steps {
		if st.Config == nil {
			continue
		}
		k, ok := steps.Lookup(st.Kind)
		if !ok {
			continue
		}
		if l, ok := k.(steps.Linker); ok {
			p.fieldErrs(p.label(i, st), st.Kind, l.Link(ctx, st.Config, online), "")
		}
	}
	sortErrors(p.errs)
	if p.errs == nil {
		p.errs = []Error{}
	}
	return p.errs
}

// Merge returns a and b as one list in file order.
func Merge(a, b []Error) []Error {
	all := append(append([]Error{}, a...), b...)
	sortErrors(all)
	return all
}
