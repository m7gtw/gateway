package store

import (
	"context"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

// WithAuditActor preserves the existing request-scoped principal contract.
func WithAuditActor(ctx context.Context, actor string) context.Context {
	return controlrepo.WithAuditActor(ctx, actor)
}
func auditActor(ctx context.Context) string { return controlrepo.AuditActor(ctx) }

var _ controlrepo.Repository = (*Store)(nil)
