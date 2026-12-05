package store

import (
	"context"
	"encoding/hex"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testdatabase"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Sixth adversarial round: delivery and folding share an event lock in both
// acquisition orders. Tests observe PostgreSQL's actual lock dependency.

// validatorStore opens a migrated store on a fresh schema of the test
// database.
func validatorStore(t *testing.T) *Store {
	t.Helper()
	databaseURL := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for PostgreSQL integration")
	}
	// A database of the test's own, cloned from the migrated template.
	clone := testdatabase.Clone(t, databaseURL, migrateTestDatabase)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := OpenConfigured(ctx, clone, config.Storage{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func validatorFold(ctx context.Context, tx pgx.Tx, id string) error {
	charges := []quotaCharge{{Subject: "team", SubjectID: "a", Dimension: "usd_month"}}
	return quotaOverrunAlertAtTx(ctx, tx, id, "req-"+id, "m", charges, 100, 500, nil, nil, 0, quotaOverrunAlert{DedupeSeconds: 3600}, time.Unix(0, 0))
}

func validatorFoldCommitted(t *testing.T, s *Store, id string) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := validatorFold(ctx, tx, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// V-501: the fold checks "no delivery queued yet" and appends in the
// settlement's transaction, but queueing a delivery neither reads the event
// row under a lock nor conflicts with the fold's row lock (the deliveries
// table has no foreign key to the event). A delivery worker that queues and
// sends the event while a settlement's append is uncommitted sends the old
// detail; the append then commits into an event that is already queued,
// and that overrun never reaches the channel.
func TestValidatorFoldRacesTheDeliveryWorker(t *testing.T) {
	s := validatorStore(t)
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	validatorAlertCursor(t, ctx, s, "ops")
	validatorFoldCommitted(t, s, "r1")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := validatorFold(ctx, tx, "r2"); err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	enqueue, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer enqueue.Rollback(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := enqueueAlertEventDeliveriesTx(ctx, enqueue, "ops", "quota_reservation_overrun")
		done <- err
	}()
	validatorWaitForBlock(t, ctx, s, enqueue, tx, done)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := enqueue.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var reservations string
	if err := s.pool.QueryRow(ctx, `SELECT e.detail->>'reservation_ids' FROM gateway_alert_events e JOIN gateway_alert_deliveries d ON d.alert_id=e.id WHERE d.channel_id='ops'`).Scan(&reservations); err != nil || reservations != "r1,r2" {
		t.Fatalf("queued payload lost folded reservation: %q %v", reservations, err)
	}
}

func validatorAlertCursor(t *testing.T, ctx context.Context, s *Store, channel string) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_alert_channel_cursors(channel_id,since) VALUES($1,'-infinity')`, channel); err != nil {
		t.Fatal(err)
	}
}

func validatorWaitForBlock(t *testing.T, ctx context.Context, s *Store, waiter, blocker pgx.Tx, done <-chan error) {
	t.Helper()
	for {
		var blocked bool
		if err := s.pool.QueryRow(ctx, `SELECT $2::int=ANY(pg_blocking_pids($1::int))`, int32(waiter.Conn().PgConn().PID()), int32(blocker.Conn().PgConn().PID())).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("operation finished before sharing the event lock: %v", err)
		default:
		}
		runtime.Gosched()
	}
}

func TestValidatorDeliveryRacesTheFold(t *testing.T) {
	s := validatorStore(t)
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	validatorAlertCursor(t, ctx, s, "ops")
	validatorFoldCommitted(t, s, "r1")
	enqueue, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer enqueue.Rollback(context.Background())
	if n, err := enqueueAlertEventDeliveriesTx(ctx, enqueue, "ops", "quota_reservation_overrun"); err != nil || n != 1 {
		t.Fatalf("enqueue first reservation: %d %v", n, err)
	}
	fold, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer fold.Rollback(context.Background())
	done := make(chan error, 1)
	go func() { done <- validatorFold(ctx, fold, "r2") }()
	validatorWaitForBlock(t, ctx, s, fold, enqueue, done)
	if err := enqueue.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := fold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var queuedPayload string
	if err := s.pool.QueryRow(ctx, `SELECT e.detail->>'reservation_ids' FROM gateway_alert_events e JOIN gateway_alert_deliveries d ON d.alert_id=e.id WHERE d.channel_id='ops'`).Scan(&queuedPayload); err != nil || queuedPayload != "r1" {
		t.Fatalf("queued payload was changed: %q %v", queuedPayload, err)
	}
	if n, err := s.EnqueueAlertDeliveries(ctx, "ops", []string{"quota_reservation_overrun"}); err != nil || n != 1 {
		t.Fatalf("later reservation was not delivered separately: %d %v", n, err)
	}
	var events, reservations int
	if err := s.pool.QueryRow(ctx, `SELECT count(*),sum((e.detail->>'count')::int) FROM gateway_alert_events e JOIN gateway_alert_deliveries d ON d.alert_id=e.id WHERE d.channel_id='ops'`).Scan(&events, &reservations); err != nil || events != 2 || reservations != 2 {
		t.Fatalf("reservations were lost or duplicated: %d events/%d reservations: %v", events, reservations, err)
	}
}

func TestValidatorDeliveryBatchesAdvancePastQueuedRows(t *testing.T) {
	for _, event := range []string{"quota_reservation_overrun", "quota_budget_threshold"} {
		t.Run(event, func(t *testing.T) {
			s := validatorStore(t)
			ctx := context.Background()
			validatorAlertCursor(t, ctx, s, "ops")
			validatorAlertCursor(t, ctx, s, "second")
			query := `INSERT INTO gateway_alert_events(event,subject) SELECT 'quota_reservation_overrun',i::text FROM generate_series(1,501) i`
			if event == "quota_budget_threshold" {
				query = `INSERT INTO gateway_quota_alerts(policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id) SELECT i::text,'team','a','usd_month',now(),90,90,100,'settlement','request','trace' FROM generate_series(1,501) i`
			}
			if _, err := s.pool.Exec(ctx, query); err != nil {
				t.Fatal(err)
			}
			for _, channel := range []string{"ops", "second"} {
				for _, expected := range []int64{500, 1, 0} {
					if n, err := s.EnqueueAlertDeliveries(ctx, channel, []string{event}); err != nil || n != expected {
						t.Fatalf("channel %s: queued %d, want %d: %v", channel, n, expected, err)
					}
				}
			}
		})
	}
}

func TestValidatorAlertTransactionsOverrideRepeatableReadDefault(t *testing.T) {
	s := validatorStore(t)
	ctx := context.Background()
	validatorAlertCursor(t, ctx, s, "ops")
	if _, err := s.pool.Exec(ctx, `CREATE FUNCTION validator_alert_isolation() RETURNS trigger LANGUAGE plpgsql AS $body$
BEGIN
 IF current_setting('transaction_isolation') <> 'read committed' THEN
  RAISE EXCEPTION 'alert transaction needs read committed';
 END IF;
 RETURN NEW;
END $body$;
CREATE TRIGGER validator_reservation_isolation BEFORE UPDATE ON gateway_quota_reservations FOR EACH ROW EXECUTE FUNCTION validator_alert_isolation();
CREATE TRIGGER validator_delivery_isolation BEFORE INSERT ON gateway_alert_deliveries FOR EACH ROW EXECUTE FUNCTION validator_alert_isolation();
INSERT INTO gateway_quota_reservations(id,request_id,trace_id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,charges)
VALUES('isolation-reservation','isolation-request','isolation-trace','key','team','model','provider','upstream','reserved',10,0,'[]')`); err != nil {
		t.Fatal(err)
	}
	cfg := s.pool.Config()
	previous := cfg.AfterConnect
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if previous != nil {
			if err := previous(ctx, conn); err != nil {
				return err
			}
		}
		_, err := conn.Exec(ctx, `SET default_transaction_isolation='repeatable read'`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	other := &Store{pool: pool}
	t.Cleanup(other.Close)
	var level string
	if err := pool.QueryRow(ctx, `SHOW default_transaction_isolation`).Scan(&level); err != nil || level != "repeatable read" {
		t.Fatalf("test connection did not use the alternate default: %q %v", level, err)
	}
	input, output := int64(17), int64(3)
	if err := other.SettleQuota(ctx, "isolation-reservation", &input, &output, true, false); err != nil {
		t.Fatal(err)
	}
	if n, err := other.EnqueueAlertDeliveries(ctx, "ops", []string{"quota_reservation_overrun"}); err != nil || n != 1 {
		t.Fatalf("queue under alternate default: %d %v", n, err)
	}
	var state string
	if err := pool.QueryRow(ctx, `SELECT state FROM gateway_quota_reservations WHERE id='isolation-reservation'`).Scan(&state); err != nil || state != "settled" {
		t.Fatalf("settlement did not complete: %q %v", state, err)
	}
}

// Held: folding stops at the size cap and opens a new event; folds never
// mix subject sets; a queued event is final.
func TestValidatorFoldCapAndSubjects(t *testing.T) {
	s := validatorStore(t)
	ctx := context.Background()
	for i := range 60 {
		validatorFoldCommitted(t, s, "reservation-"+strings.Repeat("x", 20)+string(rune('a'+i%26))+hex.EncodeToString([]byte{byte(i)}))
	}
	var events, total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*),sum((detail->>'count')::int) FROM gateway_alert_events WHERE event='quota_reservation_overrun'`).Scan(&events, &total); err != nil {
		t.Fatal(err)
	}
	if events < 2 || total != 60 {
		t.Fatalf("60 folds: %d events counting %d", events, total)
	}
	var largest int
	_ = s.pool.QueryRow(ctx, `SELECT max(octet_length(detail::text)) FROM gateway_alert_events`).Scan(&largest)
	if largest > 2048 {
		t.Fatalf("detail %d bytes", largest)
	}
	// Subject sets: end users of one team, and a key, never fold together.
	for name, pair := range map[string][2][]quotaCharge{
		"two end users": {{{Subject: "end_user", SubjectID: "team-a/u1"}}, {{Subject: "end_user", SubjectID: "team-a/u2"}}},
		"team vs key":   {{{Subject: "team", SubjectID: "a"}}, {{Subject: "key", SubjectID: "a"}}},
		"empty vs one":  {nil, {{Subject: "team", SubjectID: "a"}}},
	} {
		if quotaOverrunSubjects(pair[0]) == quotaOverrunSubjects(pair[1]) {
			t.Errorf("%s fold together", name)
		}
	}
}
