package eehooks

import (
	"context"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// GuardCall is what a guardrail check may know about the request it
// checks. Stage is "input" or "output"; Console marks the console's own
// guardrail tests, which no client request makes.
type GuardCall struct {
	Caller                                   *config.Key
	RequestID, TraceID, Alias, Team, EndUser string
	Stage                                    string
	Console                                  bool
}

// Output reports a check of the answer.
func (c GuardCall) Output() bool { return c.Stage == "output" }

// LeasedWork is a batch or an evaluation run as the lease runner sees it.
type LeasedWork struct {
	Kind    string // "batch" or "eval_run", for logs
	Claim   func(ctx context.Context, id, owner string, ttl time.Duration) (bool, error)
	Renew   func(ctx context.Context, id, owner string, ttl time.Duration) (bool, error)
	Release func(ctx context.Context, id, owner string) error
	Execute func(ctx context.Context, id string) error
	Fail    func(ctx context.Context, id, reason string) error
	// TTL and Every override the lease TTL and heartbeat of the gateway's
	// work timing for work with its own visibility timeout (durable queue
	// jobs); zero keeps the gateway's.
	TTL, Every time.Duration
}
