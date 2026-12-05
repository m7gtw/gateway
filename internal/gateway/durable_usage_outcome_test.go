package gateway

import (
	"context"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

// Writers and readers of one receipt on many goroutines (run with -race).
func TestDurableReceiptConcurrentAccess(t *testing.T) {
	d := &durableReceipt{requestContext: context.Background()}
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				d.attemptStarted()
				_ = d.indeterminate()
				_ = d.complete()
			}
		}()
	}
	wg.Wait()
	if attempts, _, _ := d.snapshot(); attempts != 3200 {
		t.Fatalf("attempts=%d", attempts)
	}
}

func TestDurableReceiptOutcome(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx                                context.Context
		attempts                           int
		ended, failed, clientGone, panicky bool
		want                               bool // indeterminate
	}{
		"no attempt":                          {ctx: context.Background()},
		"no attempt, client gone":             {ctx: cancelled, want: true},
		"attempt without end":                 {ctx: context.Background(), attempts: 1, want: true},
		"attempt ended":                       {ctx: context.Background(), attempts: 1, ended: true},
		"ended, request context cancelled":    {ctx: cancelled, attempts: 1, ended: true},
		"ended, then client write failed":     {ctx: cancelled, attempts: 1, ended: true, clientGone: true},
		"client write failed before end":      {ctx: context.Background(), attempts: 1, clientGone: true, want: true},
		"ended, unvalidated terminal":         {ctx: context.Background(), attempts: 1, failed: true, want: true},
		"ended, then panic":                   {ctx: context.Background(), attempts: 1, ended: true, panicky: true, want: true},
		"two attempts, one ended (fan-out)":   {ctx: context.Background(), attempts: 2, ended: true},
		"cancelled, no attempt, client write": {ctx: cancelled, clientGone: true, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			d := &durableReceipt{requestContext: tc.ctx}
			for range tc.attempts {
				d.attemptStarted()
			}
			if tc.clientGone && !tc.ended {
				d.clientFailed()
			}
			if tc.ended {
				d.markEnded(true)
			}
			if tc.failed {
				d.markEnded(false)
			}
			if tc.clientGone && tc.ended {
				d.clientFailed()
			}
			if tc.panicky {
				d.markUncertain()
			}
			if got := d.indeterminate(); got != tc.want {
				t.Fatalf("indeterminate=%v want %v", got, tc.want)
			}
		})
	}
}

func TestQuotaOutcomeIgnoresClientAfterProviderEnd(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	quota := func(valid bool) *quotaRequest {
		return &quotaRequest{reservation: &store.QuotaReservation{ID: "r"}, responseValid: valid}
	}
	ended := &durableReceipt{requestContext: cancelled}
	ended.attemptStarted()
	ended.markEnded(true)
	ended.clientFailed()
	if noAttempt, known := quotaOutcome(&usageState{quota: quota(true), durable: ended}, 200); noAttempt || !known {
		t.Fatalf("complete answer after client left: noAttempt=%v known=%v", noAttempt, known)
	}
	for name, tc := range map[string]struct {
		u      *usageState
		status int
	}{
		"invalid measurement": {&usageState{quota: quota(false), durable: ended}, 200},
		"error status":        {&usageState{quota: quota(true), durable: ended}, 502},
		"no receipt":          {&usageState{quota: quota(true)}, 200},
		"cut stream": {&usageState{quota: quota(true), durable: func() *durableReceipt {
			d := &durableReceipt{requestContext: context.Background()}
			d.attemptStarted()
			d.clientFailed()
			return d
		}()}, 200},
	} {
		if _, known := quotaOutcome(tc.u, tc.status); known {
			t.Fatalf("%s: unknown measurement settled as known", name)
		}
	}
	if noAttempt, _ := quotaOutcome(&usageState{quota: quota(true), durable: &durableReceipt{requestContext: context.Background()}}, 200); !noAttempt {
		t.Fatal("receipt without attempts must release as never sent")
	}
}
