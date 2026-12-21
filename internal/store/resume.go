package store

import (
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
)

// Rerun selects the last attempt of each step. A terminal failure precedes
// any on_failure handlers, whose outputs must never seed the main workflow.
// A failed or cancelled run resumes from the step that failed or was
// cancelled; that step's own attempt ends Prior, so a for_each step runs
// only the items that did not finish.
func (r *Run) Rerun(from string, all bool) Meta {
	m := Meta{RerunOf: r.ID, FromStep: from}
	stopped := r.Status == out.Failed || r.Status == out.Cancelled
	if all || (from == "" && !stopped) {
		m.FromStep = ""
		return m
	}
	for i, a := range r.Steps {
		if i+1 < len(r.Steps) && r.Steps[i+1].Name == a.Name {
			continue
		}
		ended := a.Status == out.Failed || a.Status == out.Cancelled
		if a.Name == from || ended {
			if ended && (a.Name == from || from == "") {
				m.FromStep = a.Name
				m.Prior = append(m.Prior, engine.StepResult{Name: a.Name, Kind: a.Kind, Status: a.Status, Input: a.Input, Output: a.Output})
			}
			break
		}
		m.Prior = append(m.Prior, engine.StepResult{Name: a.Name, Kind: a.Kind, Status: a.Status, Output: a.Output, Stopped: a.Stopped})
	}
	return m
}
