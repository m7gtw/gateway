package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

func TestDurableLeaseUsesActualLifecycleWithoutRequestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var leases durableLeases
		ctx, cancel := context.WithCancel(context.Background())
		release := leases.hold(ctx, "live-stream")
		// A stream's effective clock may outlast the ordinary request timeout,
		// and the receipt's database lease. Only its actual owner can end it.
		time.Sleep(2 * store.DurableUsageLease)
		if got := leases.held(); len(got) != 1 {
			t.Fatalf("live owner lost: %v", got)
		}
		cancel()
		if got := leases.held(); len(got) != 0 {
			t.Fatalf("canceled owner held: %v", got)
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(release)
		}
		wg.Wait()
		synctest.Wait()
		leases.mu.Lock()
		defer leases.mu.Unlock()
		if len(leases.active) != 0 {
			t.Fatal("canceled registration retained")
		}
	})
}

func TestDurableLeaseEffectiveDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var leases durableLeases
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		defer leases.hold(ctx, "bounded")()
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(leases.held()) != 0 {
			t.Fatal("operation deadline did not release")
		}
	})
}

// Drive the production scheduler beyond multiple database leases. Removing
// its periodic renewal must let recovery observe an expired live operation.
func TestDurableRecoveryPeriodicRenewalAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var leases durableLeases
		release := leases.hold(context.Background(), "long-running-stream")
		defer release()
		leaseUntil := time.Now().Add(store.DurableUsageLease)
		renewals, recoveries := 0, 0
		expired := false
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			runDurableUsageRecovery(ctx, func() {
				renewals++
				if len(leases.held()) != 0 {
					leaseUntil = time.Now().Add(store.DurableUsageLease)
				}
			}, func() {
				recoveries++
				if !time.Now().Before(leaseUntil) {
					expired = true
				}
			})
		}()
		time.Sleep(2*store.DurableUsageLease + time.Second)
		synctest.Wait()
		if expired || renewals < 2 || recoveries < 2 || !leaseUntil.After(time.Now()) {
			t.Fatalf("live receipt expired=%v renewals=%d recoveries=%d lease=%s", expired, renewals, recoveries, leaseUntil)
		}
		cancel()
		<-done
		beforeRenewals, beforeRecoveries := renewals, recoveries
		time.Sleep(2*store.DurableUsageLease + time.Second)
		synctest.Wait()
		if renewals != beforeRenewals || recoveries != beforeRecoveries {
			t.Fatal("worker performed maintenance after shutdown")
		}
		if time.Now().Before(leaseUntil) {
			t.Fatal("stopped owner kept its lease alive")
		}
	})
}

func TestDurableLeaseRenewalStatesPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	e := valuationEvent("platform")
	live, abandoned, finalized, recovered := corekit.RandomHex(16), corekit.RandomHex(16), corekit.RandomHex(16), corekit.RandomHex(16)
	for _, id := range []string{live, abandoned, finalized, recovered} {
		if err := db.BeginDurableUsage(ctx, id, e, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.FinalizeDurableUsage(ctx, finalized, e, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until='2000-01-01',state=CASE WHEN internal_event_id=$1 THEN 'indeterminate' ELSE state END`, recovered); err != nil {
		t.Fatal(err)
	}
	s := fixture(t)
	s.SetStore(db, 0)
	defer s.durableLeases.hold(ctx, live)()
	stop := s.durableLeases.hold(ctx, abandoned)
	stop()
	defer s.durableLeases.hold(ctx, finalized)()
	defer s.durableLeases.hold(ctx, recovered)()
	s.renewDurableLeases(ctx)
	var future bool
	if err := conn.QueryRow(ctx, `SELECT lease_until>clock_timestamp() FROM gateway_durable_usage WHERE internal_event_id=$1`, live).Scan(&future); err != nil || !future {
		t.Fatalf("live lease not extended: %v", err)
	}
	if n, err := db.ReconcileDurableUsage(ctx, 500); err != nil || n != 1 {
		t.Fatalf("recovery=%d %v", n, err)
	}
	for id, want := range map[string]string{live: "pending", abandoned: "indeterminate", finalized: "completed", recovered: "indeterminate"} {
		var got string
		if err := conn.QueryRow(ctx, `SELECT state FROM gateway_durable_usage WHERE internal_event_id=$1`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("%s=%s want %s: %v", id, got, want, err)
		}
	}
	if n, err := db.RenewDurableUsage(ctx, []string{finalized, recovered}); err != nil || n != 0 {
		t.Fatalf("revived terminal receipts: %d %v", n, err)
	}
	if _, err := db.RenewDurableUsage(ctx, []string{"invalid"}); err != store.ErrConflict {
		t.Fatalf("invalid ID=%v", err)
	}
	if _, err := db.RenewDurableUsage(ctx, make([]string, 1001)); err != store.ErrConflict {
		t.Fatalf("unbounded IDs=%v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.RenewDurableUsage(canceled, []string{live}); err == nil {
		t.Fatal("canceled renewal succeeded")
	}
}

func TestDurableActiveStreamRenewalAndReleasePostgres(t *testing.T) {
	for _, ending := range []string{"terminal", "truncated", "cancel"} {
		t.Run(ending, func(t *testing.T) {
			db, url := isolatedPostgresStore(t)
			ctx := context.Background()
			conn, err := pgx.Connect(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			admitted, finish := make(chan struct{}), make(chan struct{})
			var finishOnce sync.Once
			releaseProvider := func() { finishOnce.Do(func() { close(finish) }) }
			defer releaseProvider()
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"choices\":[]}\n\n")
				w.(http.Flusher).Flush()
				close(admitted)
				holdLimit := testwait.NewDeadline(t, r, "finish")
				defer holdLimit.Stop()
				select {
				case <-finish:
				case <-r.Context().Done():
					return
				case <-holdLimit.C:
				}
				if ending == "terminal" {
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				}
			}))
			defer provider.Close()
			s := fixture(t, provider.URL)
			c := s.config.Load()
			c.Features["durable_usage"], c.Features["usage_analytics"] = true, true
			if len(c.Models) != 1 {
				t.Fatalf("fixture has %d models, want 1", len(c.Models))
			}
			c.Models[0].RequestTimeout = "10m"
			s.SetStore(db, 0)
			requestCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","stream":true,"messages":[{"role":"user","content":"synthetic"}]}`)).WithContext(requestCtx)
			req.Header.Set("Authorization", "Bearer "+testToken)
			done := make(chan struct{})
			go func() { defer close(done); s.Handler().ServeHTTP(httptest.NewRecorder(), req) }()
			select {
			case <-admitted:
			case <-time.After(10 * time.Second):
				t.Fatal("provider not admitted")
			}
			if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until='2000-01-01'`); err != nil {
				t.Fatal(err)
			}
			s.renewDurableLeases(ctx)
			if n, err := db.ReconcileDurableUsage(ctx, 500); err != nil || n != 0 {
				t.Fatalf("active stream recovered=%d %v", n, err)
			}
			if ending == "cancel" {
				cancel()
			} else {
				releaseProvider()
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("handler did not stop")
			}
			if held := s.durableLeases.held(); len(held) != 0 {
				t.Fatalf("handler retained leases: %v", held)
			}
			var state string
			if err := conn.QueryRow(ctx, `SELECT state FROM gateway_durable_usage`).Scan(&state); err != nil {
				t.Fatal(err)
			}
			want := "indeterminate"
			if ending == "terminal" {
				want = "completed"
			}
			if state != want {
				t.Fatalf("state=%s want %s", state, want)
			}
			if calls.Load() != 1 {
				t.Fatalf("inference replayed: %d", calls.Load())
			}
		})
	}
}

// PostgreSQL notifications are commit barriers, so this proves the actual
// worker's startup ordering without waiting for a lease or retrying a verdict.
func TestDurableRecoveryWorkerRenewsBeforeRecoveryPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	live, abandoned := corekit.RandomHex(16), corekit.RandomHex(16)
	for _, id := range []string{live, abandoned} {
		if err := db.BeginDurableUsage(ctx, id, valuationEvent("platform"), nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until='2000-01-01';
 CREATE FUNCTION notify_receipt_change() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
 PERFORM pg_notify('receipt_change',NEW.internal_event_id);
 RETURN NEW;
 END $$;
 CREATE TRIGGER receipt_change AFTER UPDATE ON gateway_durable_usage FOR EACH ROW EXECUTE FUNCTION notify_receipt_change();
 LISTEN receipt_change`); err != nil {
		t.Fatal(err)
	}
	s := fixture(t)
	s.SetStore(db, 0)
	release := s.durableLeases.hold(ctx, live)
	defer release()
	workerCtx, stop := context.WithCancel(ctx)
	done := s.StartDurableUsageRecovery(workerCtx)
	defer func() { stop(); <-done }()
	notified := map[string]bool{}
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for len(notified) < 2 {
		note, err := conn.WaitForNotification(waitCtx)
		if err != nil {
			t.Fatal(err)
		}
		notified[note.Payload] = true
	}
	stop()
	<-done
	var activeState, abandonedState string
	if err := conn.QueryRow(ctx, `SELECT state FROM gateway_durable_usage WHERE internal_event_id=$1`, live).Scan(&activeState); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT state FROM gateway_durable_usage WHERE internal_event_id=$1`, abandoned).Scan(&abandonedState); err != nil {
		t.Fatal(err)
	}
	if activeState != "pending" || abandonedState != "indeterminate" {
		t.Fatalf("live=%s abandoned=%s", activeState, abandonedState)
	}
	// Simulate the ended owner's last lease expiring. Recovery only changes
	// metadata; the worker cannot dispatch an inference request.
	release()
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until='2000-01-01' WHERE internal_event_id=$1`, live); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ReconcileDurableUsage(ctx, 500); err != nil || n != 1 {
		t.Fatalf("abandoned owner recovery=%d %v", n, err)
	}
}

type durablePanicWriter struct{ *httptest.ResponseRecorder }

func (w durablePanicWriter) Write([]byte) (int, error) { panic("synthetic writer failure") }

func TestDurableHandlerCleanupAfterFinalizationBypassPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	defer provider.Close()
	s := fixture(t, provider.URL)
	s.config.Load().Features["durable_usage"], s.config.Load().Features["usage_analytics"] = true, true
	s.SetStore(db, 0)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"synthetic"}]}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	var panicked bool
	func() {
		defer func() { panicked = recover() != nil }()
		// The root's held-body completion runs before finalization. A writer
		// panic there must still drop renewal ownership, so recovery can finish.
		s.Handler().ServeHTTP(durablePanicWriter{httptest.NewRecorder()}, req)
	}()
	if !panicked {
		t.Fatal("writer did not exercise finalization bypass")
	}
	if held := s.durableLeases.held(); len(held) != 0 {
		t.Fatalf("panic retained renewal ownership: %v", held)
	}
	var state string
	if err := conn.QueryRow(ctx, `SELECT state FROM gateway_durable_usage`).Scan(&state); err != nil || state != "pending" {
		t.Fatalf("state=%s err=%v", state, err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until='2000-01-01'`); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ReconcileDurableUsage(ctx, 500); err != nil || n != 1 || calls.Load() != 1 {
		t.Fatalf("recovery=%d calls=%d err=%v", n, calls.Load(), err)
	}
}
