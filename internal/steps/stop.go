package steps

import (
	"context"
	"fmt"
)

func init() { Register("stop", stopKind{}) }

// stopKind ends the run early as a success. Its config is the reason, as
// text; put an if on the step to stop only sometimes.
type stopKind struct{}

func (stopKind) Check(cfg *Node) []FieldError { return CheckType("", cfg, Text) }

func (stopKind) Outputs() map[string]Type { return map[string]Type{"reason": Text} }

func (stopKind) NoForEach() bool { return true }

// Run returns the reason and ErrStop.
func (stopKind) Run(_ context.Context, raw any) (any, error) {
	reason, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("must be text, got %s", typeWord(raw))
	}
	return map[string]any{"reason": reason}, ErrStop
}
