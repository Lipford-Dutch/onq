package steps

import "context"

// Linker is a kind that also checks a step against what lies outside the
// workflow file, such as config.yaml or a live server. ctx carries what it
// needs; online allows it to connect to things.
type Linker interface {
	Link(ctx context.Context, cfg *Node, online bool) []FieldError
}
