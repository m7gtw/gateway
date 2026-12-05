package store

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

func TestModelRateAtomicWindowsConcurrencyCancellationAndStatusPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	policies := []config.RatePolicy{
		{ID: "minute", Subject: "model", SubjectID: "public", RequestsPerWindow: 3, Window: "1m"},
		{ID: "hour", Subject: "model", SubjectID: "public", RequestsPerWindow: 3, Window: "1h"},
		{ID: "day", Subject: "key_model", SubjectID: "key", ModelID: "public", RequestsPerWindow: 3, Window: "1d"},
	}
	var accepted, denied atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.AdmitModelRates(ctx, policies)
			if err == nil {
				accepted.Add(1)
				return
			}
			var exceeded *RateLimitExceeded
			if errors.As(err, &exceeded) {
				if exceeded.RetryAfter < 1 || exceeded.RetryAfter > 86400 {
					t.Error("Retry-After outside window bounds")
				}
				denied.Add(1)
				return
			}
			t.Error(err)
		}()
	}
	wg.Wait()
	if accepted.Load() < 1 || accepted.Load()+denied.Load() != 24 {
		t.Fatal("no valid concurrent admission witness")
	}
	// Independent of wall-clock boundary placement: every committed admission
	// increments all three policy histories, and no individual window exceeds3.
	for _, p := range policies {
		var total, peak int
		if err := s.pool.QueryRow(ctx, `SELECT coalesce(sum(used),0),coalesce(max(used),0) FROM gateway_rpm_counters WHERE policy_id=$1`, rateCounterID(p)).Scan(&total, &peak); err != nil {
			t.Fatal(err)
		}
		if total != int(accepted.Load()) || peak > 3 {
			t.Fatalf("atomic/concurrent window violation: total%d admitted%d peak%d", total, accepted.Load(), peak)
		}
	}
	status, err := s.CurrentRatePoliciesV2(ctx, policies)
	if err != nil {
		t.Fatal(err)
	}
	if status.SchemaVersion != 2 || status.ObservedAt.IsZero() || len(status.Items) != 3 {
		t.Fatal("status missing actual database clock")
	}
	for _, row := range status.Items {
		if row.RPM != nil || row.RequestsPerWindow == nil || row.Used > 3 || row.Remaining < 0 || !row.ResetsAt.After(row.WindowStart) {
			t.Fatal("new window presented as RPM or invalid counters")
		}
	}
	legacy, err := s.CurrentRPM(ctx, policies)
	if err != nil || len(legacy.Items) != 0 {
		t.Fatal("new rows leaked into V1 minute status")
	}
	// A blocking table lock is an actual database cancellation witness, not a
	// timing sleep. No partially applied policy survives the canceled wait.
	blocker, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err = blocker.Exec(ctx, `LOCK TABLE gateway_rpm_counters IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	before := accepted.Load()
	cancelCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- s.AdmitModelRates(cancelCtx, []config.RatePolicy{{ID: "canceled", Subject: "model", SubjectID: "public", RequestsPerWindow: 1}})
	}()
	// pg_locks proves the request actually reached the protected write.
	for {
		var waiting bool
		if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='gateway_rpm_counters'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err = <-done:
			t.Fatalf("write completed before cancellation barrier: %v", err)
		default:
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
	}
	stop()
	err = <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("actual canceled SQL wait: %v", err)
	}
	if err = blocker.Rollback(ctx); err != nil && err != pgx.ErrTxClosed {
		t.Fatal(err)
	}
	var rows int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_rpm_counters WHERE policy_id=$1`, rateCounterID(config.RatePolicy{ID: "canceled", Subject: "model", SubjectID: "public", RequestsPerWindow: 1})).Scan(&rows); err != nil || rows != 0 {
		t.Fatal("canceled group persisted a partial counter", err)
	}
	if before != accepted.Load() {
		t.Fatal("unexpected extra admission")
	}
	// An authoritative invalid input is not interpreted as an unlimited RPM.
	if err = s.AdmitModelRates(ctx, []config.RatePolicy{{ID: "wrong", Subject: "key", SubjectID: "key", RPM: 3}}); !errors.Is(err, quotarepo.ErrRatePolicyInvalid) {
		t.Fatal("legacy profile entered new adapter method")
	}
}

func TestModelRatePruningPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_rpm_counters(policy_id,window_start,used) VALUES('expired',(date_trunc('day',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')-interval '1 day',1),('future',(date_trunc('day',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')+interval '1 day',1)`); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneRPM(ctx); err != nil {
		t.Fatal(err)
	}
	var old, future int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE policy_id='expired'),count(*) FILTER(WHERE policy_id='future') FROM gateway_rpm_counters`).Scan(&old, &future); err != nil || old != 0 || future != 1 {
		t.Fatal("UTC-day retention removed live/future or retained expired counters", err)
	}
}
