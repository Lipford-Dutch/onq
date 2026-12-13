package steps

import (
	"context"
	"time"
)

// Linker is a kind that also checks a step against what lies outside the
// workflow file, such as config.yaml or a live server. ctx carries what it
// needs; online allows it to connect to things.
type Linker interface {
	Link(ctx context.Context, cfg *Node, online bool) []FieldError
}

// DefaultTimeouter is a kind whose steps get their own default timeout
// when they set none, instead of the workflow's default.
type DefaultTimeouter interface {
	DefaultTimeout() time.Duration
}

// NoForEacher is a kind that cannot be used with for_each, such as stop or
// respond.
type NoForEacher interface {
	NoForEach() bool
}
