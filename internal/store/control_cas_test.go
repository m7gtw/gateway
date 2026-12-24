package store

import (
	"errors"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// TestStaleControlWriteIsRefusedPostgres: two administrators write the
// configuration from the same version at once. One write lands; the other
// carries a version that is no longer current and is refused with
// ErrConflict, leaving no change and no audit row of its own. The oracle is
// the stored state: the version moved by one and one audit row exists.
func TestStaleControlWriteIsRefusedPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	before, err := s.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	writes := []int64{11, 22}
	errs := make([]error, len(writes))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, tokens := range writes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			policy := config.RealtimePolicy{MaxSession: "1m", MaxSessionsPerKey: 2, KeySessionLimits: map[string]int{}, DefaultMaxOutputTokens: tokens}
			_, errs[i] = s.SetRealtimePolicy(WithAuditActor(ctx, "admin"), &policy, before.Version, "cas-write")
		}()
	}
	close(start)
	wg.Wait()
	won := -1
	for i, err := range errs {
		switch {
		case err == nil && won < 0:
			won = i
		case errors.Is(err, ErrConflict):
		default:
			t.Fatalf("write %d: %v (want one success and one ErrConflict: %v)", i, err, errs)
		}
	}
	if won < 0 {
		t.Fatal("both writes refused", errs)
	}
	after, err := s.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Version != before.Version+1 || after.RealtimePolicy == nil || after.RealtimePolicy.DefaultMaxOutputTokens != writes[won] {
		t.Fatalf("stored version %d (from %d), policy %+v: want the winner's write only", after.Version, before.Version, after.RealtimePolicy)
	}
	var audits int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='realtime_policy'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatal("audit rows", audits, err)
	}
}
