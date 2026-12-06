package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// bootStep is one database step of the boot after the schema step: a
// declared-configuration sync, the first configuration read or the OIDC
// epoch record. what names it in the failure.
type bootStep struct {
	what string
	run  func(context.Context) error
}

// bootBudget is storage.database.startup_timeout for the boot's database
// steps after the schema step, shared by all of them. Each attempt may use
// what is left of it, so a slow database finishes instead of failing at a
// fixed per-step bound, and a step that fails because the database did not
// answer, restarted or dropped the connection is tried again with backoff
// until the budget ends. Every step is idempotent: a repeated attempt
// changes nothing the first one committed.
type bootBudget struct {
	deadline time.Time
	log      *slog.Logger
	// The backoff after a retryable failure doubles from first up to most.
	first, most time.Duration
	// sleep waits between attempts; tests replace it.
	sleep func(context.Context, time.Duration)
}

func newBootBudget(budget time.Duration, log *slog.Logger) *bootBudget {
	return &bootBudget{deadline: time.Now().Add(budget), log: log, first: 100 * time.Millisecond, most: 2 * time.Second, sleep: sleepContext}
}

func sleepContext(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// run runs step until it succeeds, fails with a definite answer, or the
// budget ends; the error is the last attempt's.
func (b *bootBudget) run(step bootStep) error {
	ctx, cancel := context.WithDeadline(context.Background(), b.deadline)
	defer cancel()
	wait := b.first
	for attempt := 1; ; attempt++ {
		err := step.run(ctx)
		if err == nil {
			if attempt > 1 && b.log != nil {
				b.log.Info("startup_step_recovered", "stage", step.what, "attempts", attempt)
			}
			return nil
		}
		left := time.Until(b.deadline)
		if !store.StartupRetryable(err) || ctx.Err() != nil || left < 2*b.first {
			return err
		}
		// The last pause leaves half of what is left for a last attempt.
		pause := min(wait, left/2)
		if b.log != nil {
			b.log.Warn("startup_step_retry", "stage", step.what, "attempt", attempt, "retry_in_ms", pause.Milliseconds(), "budget_left_ms", left.Milliseconds(), "error", err)
		}
		b.sleep(ctx, pause)
		wait = min(wait*2, b.most)
	}
}
