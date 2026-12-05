package controlrepo

import "context"

type actorKey struct{}

// WithAuditActor binds the authenticated principal; bootstrap jobs keep their established default.
func WithAuditActor(ctx context.Context, actor string) context.Context {
	if actor == "" {
		actor = "bootstrap_admin"
	}
	return context.WithValue(ctx, actorKey{}, actor)
}
func AuditActor(ctx context.Context) string {
	actor, _ := ctx.Value(actorKey{}).(string)
	if actor == "" {
		return "bootstrap_admin"
	}
	return actor
}
