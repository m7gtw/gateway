package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A store method never overrides its caller's bound: the gateway gives each
// database step a named, configurable bound (storage.database.
// admission_timeout, admin_timeout, background_timeout) and the store works
// within it, neither shortening it with a fixed bound of its own nor
// stretching it. These helpers are the one place that rule is applied.

// unboundedCallerStep bounds a step whose caller set no deadline at all, so
// no store step runs without one.
const unboundedCallerStep = 5 * time.Second

// serverCancelGrace is how much longer than a query's statement_timeout
// the client waits, so the database's own cancel (SQLSTATE 57014) is the
// one reported, not a client deadline a moment earlier.
const serverCancelGrace = time.Second

// backgroundLockWait is the lock_timeout of the background batches that
// delete or rewrite rows the request path also writes (retention, erasure,
// result retention). It is deliberately short and fixed: a batch that
// cannot take its row locks at once gives way and tries again on its next
// tick, so a request never queues behind a background lock.
const backgroundLockWait = 200 * time.Millisecond

// callerBound is ctx as the caller bounded it; only a caller without a
// deadline gets unboundedCallerStep. The cancel func is always safe to call.
func callerBound(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	// timeout-policy:fixed safety net for a caller that set no deadline; every gateway step passes its own named bound
	return context.WithTimeout(ctx, unboundedCallerStep)
}

// remaining is what is left of ctx's deadline, at least 1 ms; zero when
// ctx has none.
func remaining(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	return max(time.Until(deadline), time.Millisecond)
}

// setLocalStepBounds makes the database end the transaction's statements
// when the caller's bound ends (statement_timeout is what remains of ctx's
// deadline), and sets its lock_timeout to lockWait when positive. Without
// a deadline the pool's statement_timeout stays.
func setLocalStepBounds(ctx context.Context, tx pgx.Tx, lockWait time.Duration) error {
	sql := stepBoundsSQL(ctx, 0, lockWait)
	if sql == "" {
		return nil
	}
	_, err := tx.Exec(ctx, sql)
	return err
}

// stepBoundsSQL is the SET LOCAL list setLocalStepBounds sends, for a
// statement that sends it with others in one round trip. statement_timeout
// is what remains of ctx's deadline, or statementCap when that is shorter
// (a step that must stay short inside a longer bound, so the database ends
// it and the step can be retried smaller); lock_timeout is lockWait when
// positive. Empty when there is nothing to set.
func stepBoundsSQL(ctx context.Context, statementCap, lockWait time.Duration) string {
	var parts []string
	statement := remaining(ctx)
	if statementCap > 0 && (statement == 0 || statementCap < statement) {
		statement = statementCap
	}
	if statement > 0 {
		parts = append(parts, "SET LOCAL statement_timeout="+strconv.FormatInt(max(statement.Milliseconds(), 1), 10))
	}
	if lockWait > 0 {
		parts = append(parts, "SET LOCAL lock_timeout="+strconv.FormatInt(max(lockWait.Milliseconds(), 1), 10))
	}
	return strings.Join(parts, "; ")
}

// stepBudget is the whole bound the caller gave a step, measured when the
// step begins: what remains of ctx's deadline, or unboundedCallerStep
// without one.
func stepBudget(ctx context.Context) time.Duration {
	if left := remaining(ctx); left > 0 {
		return left
	}
	// timeout-policy:fixed safety net for a caller that set no deadline; every gateway step passes its own named bound
	return unboundedCallerStep
}

// detachedStep is the context of a write that must run even after the
// caller gave up (releasing a claim, queueing what did not fit): it keeps
// ctx's values, drops its cancellation and gets budget, the bound the
// caller gave the step it belongs to (stepBudget, taken when that step
// began), instead of a fixed bound of the store's own.
func detachedStep(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), budget)
}

// The analytics reads' own fallbacks, for a caller that sets neither a
// Timeout nor a deadline.
const (
	usageQueryFallback   = 5 * time.Second
	insightQueryFallback = 10 * time.Second
)

// queryTimeout is the statement_timeout of a read-only analytics query:
// the Timeout the caller asked for, never past the caller's own deadline;
// without one, what remains of that deadline; without either, fallback.
// It is never below 100 ms, since a statement_timeout of 0 means none.
func queryTimeout(ctx context.Context, requested, fallback time.Duration) time.Duration {
	timeout := requested
	if left := remaining(ctx); left > 0 && (timeout <= 0 || left < timeout) {
		timeout = left
	}
	if timeout <= 0 {
		timeout = fallback
	}
	return max(timeout, 100*time.Millisecond)
}
