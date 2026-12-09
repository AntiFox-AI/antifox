package agent

import "context"

type researchScopeKey struct{}

// WithSpace binds all capability assembly and host calls to a research container.
func WithSpace(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, researchScopeKey{}, id)
}
func SpaceFromContext(ctx context.Context) int64 {
	id, _ := ctx.Value(researchScopeKey{}).(int64)
	return id
}
