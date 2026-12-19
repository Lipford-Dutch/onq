package engine

import (
	"fmt"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// ValidateResume requires a contiguous prefix of compatible, completed steps.
func ValidateResume(wf *workflow.Workflow, from string, prior []StepResult) error {
	if from == "" {
		return nil
	}
	start := -1
	for i, st := range wf.Steps {
		if st.Name == from {
			start = i
			break
		}
	}
	if start < 0 {
		return fmt.Errorf("unknown resume step %q", from)
	}
	for i, st := range wf.Steps[:start] {
		if i >= len(prior) || prior[i].Name != st.Name || prior[i].Kind != st.Kind || prior[i].Stopped {
			return fmt.Errorf("cannot resume: missing or incompatible step %q", st.Name)
		}
		p := prior[i]
		if p.Status != out.Skipped && ((p.Status != out.OK && p.Status != out.Reused) || p.Output == nil) {
			return fmt.Errorf("cannot resume: no successful output for step %q", st.Name)
		}
	}
	return nil
}
