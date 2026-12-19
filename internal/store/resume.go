package store

import (
	"github.com/Lipford-Dutch/onq/internal/engine"
	"github.com/Lipford-Dutch/onq/internal/out"
)

// Rerun selects the last attempt of each step. A terminal failure precedes
// any on_failure handlers, whose outputs must never seed the main workflow.
func (r *Run) Rerun(from string, all bool) Meta {
	m := Meta{RerunOf: r.ID, FromStep: from}
	if all || (from == "" && r.Status != out.Failed) {
		m.FromStep = ""
		return m
	}
	for i, a := range r.Steps {
		if i+1 < len(r.Steps) && r.Steps[i+1].Name == a.Name {
			continue
		}
		if a.Name == from {
			break
		}
		if a.Status == out.Failed {
			if from == "" && r.Status == out.Failed {
				m.FromStep = a.Name
			}
			break
		}
		m.Prior = append(m.Prior, engine.StepResult{Name: a.Name, Kind: a.Kind, Status: a.Status, Output: a.Output, Stopped: a.Stopped})
	}
	return m
}
