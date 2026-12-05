package store

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// TestRateRefusalDescribesPolicyPostgres: both admission groups report
// the refusing policy's ID, limit, window and the database-clock reset, with
// Retry-After pointing at that same reset.
func TestRateRefusalDescribesPolicyPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	check := func(name string, admit func() error, id string, limit int, window string, duration time.Duration) {
		t.Helper()
		if err := admit(); err != nil {
			t.Fatalf("%s: first request refused: %v", name, err)
		}
		before := time.Now().UTC()
		err := admit()
		if err == nil {
			// The first request fell at the very end of a window, and this
			// one took the new window's only slot: the next is refused.
			err = admit()
		}
		var exceeded *RateLimitExceeded
		if !errors.As(err, &exceeded) {
			t.Fatalf("%s: second request not refused: %v", name, err)
		}
		if exceeded.PolicyID != id || exceeded.Limit != limit || exceeded.Window != window {
			t.Fatalf("%s: refusal %+v", name, exceeded)
		}
		// The reset is the end of the window being refused: a boundary
		// after the request and at most one window away (two seconds of
		// slack for the clocks of this process and the database).
		if exceeded.ResetsAt.IsZero() || !exceeded.ResetsAt.Equal(exceeded.ResetsAt.Truncate(duration)) || !exceeded.ResetsAt.After(before.Add(-2*time.Second)) || exceeded.ResetsAt.After(before.Add(duration+2*time.Second)) {
			t.Fatalf("%s: reset %s is not the end of the current window (request at %s)", name, exceeded.ResetsAt, before)
		}
		// Retry-After counts up to that same reset.
		wait := int(math.Ceil(time.Until(exceeded.ResetsAt).Seconds()))
		if exceeded.RetryAfter < 1 || exceeded.RetryAfter-wait > 2 || wait-exceeded.RetryAfter > 2 {
			t.Fatalf("%s: Retry-After %d, reset in %ds", name, exceeded.RetryAfter, wait)
		}
		if exceeded.PerEndUser != (name == "end user") {
			t.Fatalf("%s: per end user %v", name, exceeded.PerEndUser)
		}
	}
	legacy := []config.RatePolicy{{ID: "key-minute", Subject: "key", SubjectID: "k1", RPM: 1}}
	check("legacy", func() error { return s.AdmitRPM(ctx, legacy) }, "key-minute", 1, "1m", time.Minute)
	perUser := []config.RatePolicy{{ID: "team-users", Subject: "end_user", SubjectID: "team\x00alice", RPM: 1}}
	check("end user", func() error { return s.AdmitRPM(ctx, perUser) }, "team-users", 1, "1m", time.Minute)
	model := []config.RatePolicy{{ID: "model-hour", Subject: "model", SubjectID: "public", RequestsPerWindow: 1, Window: "1h"}}
	check("model", func() error { return s.AdmitModelRates(ctx, model) }, "model-hour", 1, "1h", time.Hour)
}
