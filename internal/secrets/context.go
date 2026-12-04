package secrets

import "context"

type ctxKey struct{}

// WithStore returns ctx carrying the secrets a run uses, for a step kind
// that reads secrets from outside the workflow file (config.yaml).
func WithStore(ctx context.Context, s Store) context.Context {
	return context.WithValue(ctx, ctxKey{}, s)
}

// FromContext returns the Store in ctx, or nil.
func FromContext(ctx context.Context) Store {
	s, _ := ctx.Value(ctxKey{}).(Store)
	return s
}
