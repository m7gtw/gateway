package usagerepo

import "context"

// Repository is the named event/valuation/receipt write contract. Native
// transactions remain private; filtered history is a separate read boundary.
type Repository interface {
	Record(context.Context, UsageEvent) error
	RecordValuedUsage(context.Context, string, UsageEvent, UsageValuation) error
	BeginDurableUsage(context.Context, string, UsageEvent, *UsageValuation) error
	FinalizeDurableUsage(context.Context, string, UsageEvent, *UsageValuation, bool) error
	RenewDurableUsage(context.Context, []string) (int64, error)
	ReconcileDurableUsage(context.Context, int) (int64, error)
}
