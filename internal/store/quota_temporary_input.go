package store

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
)

type quotaTemporaryInputKey struct{}

func WithQuotaTemporaryIncreaseInput(ctx context.Context, provided bool) context.Context {
	return context.WithValue(ctx, quotaTemporaryInputKey{}, provided)
}
func preserveOmittedQuotaTemporaryIncrease(ctx context.Context, previous, next *config.QuotaPolicy) {
	provided, api := ctx.Value(quotaTemporaryInputKey{}).(bool)
	if !api || provided || previous == nil || next == nil {
		return
	}
	next.TemporaryBudgetIncrease = nil
	if previous.TemporaryBudgetIncrease != nil {
		copy := *previous.TemporaryBudgetIncrease
		next.TemporaryBudgetIncrease = &copy
	}
}

type quotaTemporaryTraceKey struct{}

func WithQuotaTemporaryHistoryTrace(ctx context.Context, trace string) context.Context {
	return context.WithValue(ctx, quotaTemporaryTraceKey{}, trace)
}
func quotaTemporaryHistoryTrace(ctx context.Context) string {
	v, _ := ctx.Value(quotaTemporaryTraceKey{}).(string)
	return v
}
