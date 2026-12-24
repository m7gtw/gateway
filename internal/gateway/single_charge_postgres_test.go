package gateway

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"

	"github.com/jackc/pgx/v5"
)

// singleChargeServer is the chat → OpenAI quota cell with the single
// charge flag set as given.
func singleChargeServer(t *testing.T, on bool) (*Server, *store.Store, *pgx.Conn) {
	t.Helper()
	u := newDialectUpstream(t)
	db, url := isolatedPostgresStore(t)
	s := quotaServer(t, u, "chat", "openai", db, url, quotaMatrixBase(t, u, true))
	s.base.Features["usage_valuation"] = true
	s.base.Features["single_charge_settlement"] = on
	validatorReload(t, s)
	return s, db, reviewQuotaConnection(t, url)
}

const singleChargeBody = `{"model":"m","max_tokens":64,"messages":[{"role":"user","content":"Hi"}]}`

type chargeSides struct {
	receiptState, resolution, reservation, eventReservation, reservationState string
	events, measurements                                                      int
	budgetUsed, reservedUnits                                                 int64
	// actualUnits is the settled amount, -1 while none is.
	actualUnits int64
}

// sides reads both sides of the one request in the database: the durable
// receipt and its event on the reporting side, the reservation and the
// budget counter on the budget side.
func sides(t *testing.T, conn *pgx.Conn) chargeSides {
	t.Helper()
	ctx := context.Background()
	var c chargeSides
	if err := conn.QueryRow(ctx, `SELECT state,coalesce(charge_resolution,''),coalesce(quota_reservation_id,'') FROM gateway_durable_usage`).Scan(&c.receiptState, &c.resolution, &c.reservation); err != nil {
		t.Fatal("receipt", err)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*),coalesce(max(quota_reservation_id),'') FROM gateway_usage_events`).Scan(&c.events, &c.eventReservation); err != nil {
		t.Fatal("events", err)
	}
	if err := conn.QueryRow(ctx, `SELECT state,reserved_units,coalesce(actual_units,-1) FROM gateway_quota_reservations`).Scan(&c.reservationState, &c.reservedUnits, &c.actualUnits); err != nil {
		t.Fatal("reservation", err)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_measurements`).Scan(&c.measurements); err != nil {
		t.Fatal("measurements", err)
	}
	if err := conn.QueryRow(ctx, `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE subject='key' AND dimension='month'`).Scan(&c.budgetUsed); err != nil {
		t.Fatal("counters", err)
	}
	return c
}

// expire ages the receipt past its lease and the recovery grace, as when
// its owner crashed long ago.
func expire(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), `UPDATE gateway_durable_usage SET lease_until=clock_timestamp()-interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
}

func age(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), `UPDATE gateway_durable_usage SET updated_at=clock_timestamp()-interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
}

// inject makes the database fail the statement named by table and when,
// for the rows that meet cond, as a crash or an outage at that step would.
func inject(t *testing.T, conn *pgx.Conn, table, when, cond string) {
	t.Helper()
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `CREATE OR REPLACE FUNCTION charge_injected_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF `+cond+` THEN RAISE EXCEPTION 'injected failure'; END IF; RETURN NEW; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `CREATE TRIGGER charge_injected `+when+` ON `+table+` FOR EACH ROW EXECUTE FUNCTION charge_injected_failure()`); err != nil {
		t.Fatal(err)
	}
}

func uninject(t *testing.T, conn *pgx.Conn, table string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), `DROP TRIGGER charge_injected ON `+table); err != nil {
		t.Fatal(err)
	}
}

func resume(t *testing.T, db *store.Store) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := db.ReconcileDurableUsage(ctx, 500); err != nil {
		t.Fatal(err)
	}
	n, err := db.ResumeDurableCharges(ctx, 100, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The single charge commits the settlement with the receipt; without the
// flag the separate writes stay as they were and nothing is linked.
func TestSingleChargeSettlesWithTheReceiptPostgres(t *testing.T) {
	for _, on := range []bool{false, true} {
		s, db, conn := singleChargeServer(t, on)
		if got := sendIngress(s, "POST", "/v1/chat/completions", singleChargeBody); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		c := sides(t, conn)
		if c.receiptState != "completed" || c.events != 1 || c.reservationState != "settled" || c.measurements != 1 || c.actualUnits < 0 || c.budgetUsed != c.actualUnits {
			t.Fatalf("flag %v: %+v", on, c)
		}
		if on && (c.reservation == "" || c.eventReservation != c.reservation || c.resolution != store.ChargeFinalized) {
			t.Fatalf("single charge not linked: %+v", c)
		}
		if !on && (c.reservation != "" || c.eventReservation != "" || c.resolution != "") {
			t.Fatalf("flag off linked the charge: %+v", c)
		}
		// Nothing is left for the worker either way.
		age(t, conn)
		if n := resume(t, db); n != 0 {
			t.Fatalf("flag %v: worker resumed %d settled charges", on, n)
		}
		if after := sides(t, conn); after.budgetUsed != c.budgetUsed || after.reservationState != "settled" {
			t.Fatalf("worker changed a settled charge: %+v", after)
		}
	}
}

// A failure at each step of the single charge never charges twice and
// never loses the charge. The single transaction commits nothing; the
// owner then settles separately, as without the flag, as far as the
// database lets it: a settlement that commits is final, and what stays
// open is resumed once by the worker, from the recorded measurement or
// held at the reserved amount.
func TestSingleChargeFailureAtEachStepPostgres(t *testing.T) {
	for _, step := range []struct {
		name, table, when, cond string
		// after the failure: the reservation state and whether its
		// measurement was recorded; after the worker: the resolution.
		state      string
		measured   bool
		resolution string
		// the receipt after the failure (the observation recorded by the
		// fallback when the database lets it) and after the worker.
		events                int
		receipt, receiptAfter string
	}{
		{"before settlement", "gateway_quota_measurements", "BEFORE INSERT", "true", "reserved", false, store.ChargeRecoveredHeld, 1, "completed", "completed"},
		// Settling below the reservation lowers the counter; admission only
		// raises it.
		{"inside settlement", "gateway_quota_counters", "BEFORE UPDATE", "NEW.used < OLD.used", "reserved", true, store.ChargeRecoveredMeasurement, 1, "completed", "completed"},
		{"between settlement and event", "gateway_usage_events", "BEFORE INSERT", "true", "settled", true, store.ChargeDecidedElsewhere, 0, "pending", "indeterminate"},
		{"at the receipt's final write", "gateway_durable_usage", "BEFORE UPDATE", "NEW.final_fingerprint IS NOT NULL", "settled", true, store.ChargeDecidedElsewhere, 0, "pending", "indeterminate"},
	} {
		t.Run(step.name, func(t *testing.T) {
			s, db, conn := singleChargeServer(t, true)
			// The owner never retries its usage write (its process
			// stops): what follows is the recovery worker's alone, not a
			// race with the deferred writer.
			stopDeferredWriter(s)
			inject(t, conn, step.table, step.when, step.cond)
			if got := sendIngress(s, "POST", "/v1/chat/completions", singleChargeBody); got.Code != 200 {
				t.Fatal(got.Code, got.Body.String())
			}
			uninject(t, conn, step.table)
			c := sides(t, conn)
			// The single transaction committed nothing; the fallback recorded
			// what the database let it, each at most once.
			if c.receiptState != step.receipt || c.events != step.events || c.reservationState != step.state || (c.measurements == 1) != step.measured {
				t.Fatalf("after the failure: %+v", c)
			}
			settledFirst := c.actualUnits
			if step.state == "reserved" && c.budgetUsed != c.reservedUnits || step.state == "settled" && c.budgetUsed != settledFirst {
				t.Fatalf("budget after the failure: %+v", c)
			}
			// Nothing is resumed while the owner may still report.
			if n := resume(t, db); n != 0 {
				t.Fatalf("worker resumed %d charges inside the lease", n)
			}
			expire(t, conn)
			if n := resume(t, db); n != 0 {
				t.Fatalf("worker resumed %d charges inside the grace", n)
			}
			age(t, conn)
			if n := resume(t, db); n != 1 {
				t.Fatalf("worker resumed %d charges", n)
			}
			c = sides(t, conn)
			if c.receiptState != step.receiptAfter || c.events != 1 || c.resolution != step.resolution {
				t.Fatalf("after recovery: %+v", c)
			}
			if step.receiptAfter == "indeterminate" {
				var estimated bool
				err := conn.QueryRow(context.Background(), `
SELECT EXISTS (SELECT 1 FROM gateway_durable_usage d
  JOIN gateway_usage_events e ON e.internal_event_id=d.internal_event_id AND e.request_id=d.request_id AND e.trace_id=d.trace_id
  JOIN gateway_usage_valuations v ON v.usage_id=e.id
  WHERE e.error_code='outcome_indeterminate' AND v.state='estimated' AND v.amount_usd>0
    AND array_to_string(v.basis,' ') LIKE '%durable_outcome_indeterminate%')`).Scan(&estimated)
				if err != nil || !estimated {
					t.Fatalf("recovery lost its correlated estimate: %v", err)
				}
			}
			switch step.resolution {
			case store.ChargeRecoveredHeld:
				if c.reservationState != "unknown" || c.budgetUsed != c.reservedUnits {
					t.Fatalf("not held at the reserved amount: %+v", c)
				}
			default:
				// Settled exactly once, at the measured amount.
				if c.reservationState != "settled" || c.actualUnits < 0 || c.budgetUsed != c.actualUnits || step.state == "settled" && c.actualUnits != settledFirst {
					t.Fatalf("not settled once: %+v", c)
				}
			}
			// Idempotent: a second pass changes nothing.
			if n := resume(t, db); n != 0 {
				t.Fatalf("second pass resumed %d", n)
			}
			if again := sides(t, conn); again != c {
				t.Fatalf("second pass changed the charge: %+v", again)
			}
		})
	}
}

// After the commit: a repeat of the separate settlement, a late duplicate
// finalization and every worker pass leave the one charge as it is.
func TestSingleChargeAfterCommitIsNeverChargedTwicePostgres(t *testing.T) {
	s, db, conn := singleChargeServer(t, true)
	if got := sendIngress(s, "POST", "/v1/chat/completions", singleChargeBody); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	c := sides(t, conn)
	ctx := context.Background()
	m, _, err := db.QuotaMeasurement(ctx, c.reservation)
	if err != nil {
		t.Fatal(err)
	}
	tokens := m.Tokens()
	if err = db.SettleQuotaTokens(ctx, c.reservation, &tokens, true, false); err != nil {
		t.Fatal("identical repeat refused:", err)
	}
	e, v := receiptEvent(t, conn)
	if err = db.FinalizeDurableCharge(ctx, receiptID(t, conn), e, v, false, store.ChargeSettlement{ReservationID: c.reservation, Tokens: &tokens, Known: true}); err == nil {
		t.Fatal("a different final observation was accepted")
	}
	age(t, conn)
	if n := resume(t, db); n != 0 {
		t.Fatalf("worker resumed %d", n)
	}
	if after := sides(t, conn); after != c {
		t.Fatalf("charged again: %+v, was %+v", after, c)
	}
}

// Crash and restart: the owner wrote nothing after the provider answered
// (here the database refused every write), then a replica of an older
// binary, which commits the measurement on its own before settling,
// crashed between the two. The worker settles the reservation at that
// measured cost; a late owner that comes back after the worker keeps the
// worker's decision and records its event.
func TestSingleChargeCrashRestartPostgres(t *testing.T) {
	s, db, conn := singleChargeServer(t, true)
	stopDeferredWriter(s)
	inject(t, conn, "gateway_quota_measurements", "BEFORE INSERT", "true")
	inject(t, conn, "gateway_usage_events", "BEFORE INSERT", "true")
	if got := sendIngress(s, "POST", "/v1/chat/completions", singleChargeBody); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	uninject(t, conn, "gateway_quota_measurements")
	uninject(t, conn, "gateway_usage_events")
	c := sides(t, conn)
	ctx := context.Background()
	tokens := config.QuotaTokens{Input: 10, Output: 5}
	if err := db.RecordQuotaTokenMeasurement(ctx, c.reservation, tokens, "", nil, ""); err != nil {
		t.Fatal(err)
	}
	expire(t, conn)
	resume(t, db)
	age(t, conn)
	if n := resume(t, db); n != 1 {
		t.Fatalf("worker resumed %d", n)
	}
	c = sides(t, conn)
	want, err := config.QuotaMeasuredCost(*quotaRateOf(t, conn, c.reservation), tokens, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if c.resolution != store.ChargeRecoveredMeasurement || c.reservationState != "settled" || c.actualUnits != want || c.budgetUsed != want {
		t.Fatalf("recovered from the measurement: %+v, want %d", c, want)
	}
	// The late owner finally reports: its event is recorded, the charge
	// keeps the first decision.
	e, v := receiptEvent(t, conn)
	more := config.QuotaTokens{Input: 10, Output: 60}
	if err = db.FinalizeDurableCharge(ctx, receiptID(t, conn), e, v, false, store.ChargeSettlement{ReservationID: c.reservation, Tokens: &more, Known: true}); err != nil {
		t.Fatal(err)
	}
	after := sides(t, conn)
	if after.events != 1 || after.budgetUsed != want || after.reservationState != "settled" || after.resolution != store.ChargeRecoveredMeasurement {
		t.Fatalf("late owner: %+v", after)
	}
}

// stopDeferredWriter keeps the deferred writer from starting, as for a
// process that stopped after its first usage write failed: what it queues
// is never written.
func stopDeferredWriter(s *Server) { s.usageRetries().once.Do(func() {}) }

func receiptID(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var id string
	if err := conn.QueryRow(context.Background(), `SELECT internal_event_id FROM gateway_durable_usage`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// receiptEvent rebuilds a final event that matches the receipt's captured
// identity.
func receiptEvent(t *testing.T, conn *pgx.Conn) (store.UsageEvent, *store.UsageValuation) {
	t.Helper()
	var e store.UsageEvent
	if err := conn.QueryRow(context.Background(), `
SELECT request_id,trace_id,principal,key_id,team,operation,model,coalesce(quota_reservation_id,''),
       coalesce(organization_id,''),coalesce(project_id,''),coalesce(key_created_by,''),
       coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(end_user,''),tags,
       coalesce(attribution_group,''),coalesce(attribution_rule,''),coalesce(attribution_version,0),coalesce(attribution_source,''),
       coalesce(customer_org,''),coalesce(customer_team,''),coalesce(customer_member,'')
FROM gateway_durable_usage`).Scan(
		&e.RequestID, &e.TraceID, &e.Principal, &e.KeyID, &e.Team, &e.Operation, &e.Model, &e.QuotaReservationID,
		&e.Organization, &e.ProjectID, &e.KeyCreatedBy, &e.OwnerKind, &e.OwnerID, &e.EndUser, &e.Tags,
		&e.AttributionGroup, &e.AttributionRule, &e.AttributionVersion, &e.AttributionSource,
		&e.CustomerOrg, &e.CustomerTeam, &e.CustomerMember,
	); err != nil {
		t.Fatal(err)
	}
	e.At, e.Status, e.Provider = time.Now(), 200, "up-openai"
	in, out := int64(10), int64(60)
	e.InputTokens, e.OutputTokens = &in, &out
	v := store.EvaluateUsage(e, usagerepo.ApprovedRateSnapshot(*quotaRateOf(t, conn, e.QuotaReservationID)), "")
	if v.State != "known" || v.AmountUSD == nil {
		t.Fatalf("late observation lost its approved rate: %+v", v)
	}
	return e, &v
}

func quotaRateOf(t *testing.T, conn *pgx.Conn, id string) *config.QuotaRate {
	t.Helper()
	var raw []byte
	if err := conn.QueryRow(context.Background(), `SELECT rate FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var r config.QuotaRate
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

// One receipt the worker cannot resume (here, an undecodable reservation)
// never stops the receipts behind it; it waits another grace.
func TestSingleChargeWorkerSkipsAFailingReceiptPostgres(t *testing.T) {
	s, db, conn := singleChargeServer(t, true)
	inject(t, conn, "gateway_quota_measurements", "BEFORE INSERT", "true")
	for range 2 {
		if got := sendIngress(s, "POST", "/v1/chat/completions", singleChargeBody); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	uninject(t, conn, "gateway_quota_measurements")
	ctx := context.Background()
	var bad string
	if err := conn.QueryRow(ctx, `UPDATE gateway_quota_reservations SET rate='{"input_usd_per_million":5}' WHERE id=(SELECT quota_reservation_id FROM gateway_durable_usage ORDER BY accepted_at LIMIT 1) RETURNING id`).Scan(&bad); err != nil {
		t.Fatal(err)
	}
	expire(t, conn)
	if _, err := db.ReconcileDurableUsage(ctx, 500); err != nil {
		t.Fatal(err)
	}
	age(t, conn)
	n, err := db.ResumeDurableCharges(ctx, 100, time.Minute)
	if err == nil || n != 1 {
		t.Fatalf("resumed %d, err %v", n, err)
	}
	var open, pushed int
	_ = conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE charge_resolution IS NULL),count(*) FILTER (WHERE charge_resolution IS NULL AND updated_at>clock_timestamp()-interval '1 minute') FROM gateway_durable_usage`).Scan(&open, &pushed)
	if open != 1 || pushed != 1 {
		t.Fatalf("failing receipt: open %d, pushed back %d", open, pushed)
	}
}

// Residual: a single transaction that fails while the database is
// otherwise healthy (one injected failure at each step) loses nothing. The
// fallback records the usage event once, with its valuation, and settles
// the budget exactly; the recovery worker and a repeated finalization never
// add a second event or a second charge.
func TestSingleChargeFallbackRecordsTheEventOncePostgres(t *testing.T) {
	for _, step := range []struct{ name, table, when, cond string }{
		{"measurement", "gateway_quota_measurements", "BEFORE INSERT", "nextval('charge_once')=1"},
		{"settlement", "gateway_quota_counters", "BEFORE UPDATE", "NEW.used < OLD.used AND nextval('charge_once')=1"},
		{"event", "gateway_usage_events", "BEFORE INSERT", "nextval('charge_once')=1"},
		{"receipt", "gateway_durable_usage", "BEFORE UPDATE", "NEW.final_fingerprint IS NOT NULL AND nextval('charge_once')=1"},
	} {
		t.Run(step.name, func(t *testing.T) {
			s, db, conn := singleChargeServer(t, true)
			ctx := context.Background()
			if _, err := conn.Exec(ctx, `CREATE SEQUENCE charge_once`); err != nil {
				t.Fatal(err)
			}
			inject(t, conn, step.table, step.when, step.cond)
			if got := sendIngress(s, "POST", "/v1/chat/completions", singleChargeBody); got.Code != 200 {
				t.Fatal(got.Code, got.Body.String())
			}
			var fired int64
			if err := conn.QueryRow(ctx, `SELECT last_value FROM charge_once`).Scan(&fired); err != nil || fired < 1 {
				t.Fatalf("the injected failure never fired: %d %v", fired, err)
			}
			uninject(t, conn, step.table)
			c := sides(t, conn)
			want, err := config.QuotaMeasuredCost(*quotaRateOf(t, conn, c.reservation), measuredTokens(t, db, c.reservation), "", 0)
			if err != nil {
				t.Fatal(err)
			}
			var valued int
			_ = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_valuations`).Scan(&valued)
			if c.events != 1 || valued != 1 || c.eventReservation != c.reservation || c.receiptState != "completed" || c.reservationState != "settled" || c.actualUnits != want || c.budgetUsed != want {
				t.Fatalf("after the fallback: %+v (valuations %d), want %d charged", c, valued, want)
			}
			// A repeated finalization of the same receipt is refused, never
			// a second event.
			e, v := receiptEvent(t, conn)
			if err = db.FinalizeDurableUsage(ctx, receiptID(t, conn), e, v, false); err == nil {
				t.Fatal("a divergent second finalization was accepted")
			}
			age(t, conn)
			if n := resume(t, db); n != 1 {
				t.Fatalf("worker resumed %d", n)
			}
			after := sides(t, conn)
			if after.resolution != store.ChargeDecidedElsewhere || after.events != 1 || after.budgetUsed != want || after.reservationState != "settled" {
				t.Fatalf("after recovery: %+v", after)
			}
			if n := resume(t, db); n != 0 {
				t.Fatalf("second pass resumed %d", n)
			}
			if again := sides(t, conn); again != after {
				t.Fatalf("second pass changed the charge: %+v", again)
			}
		})
	}
}

func measuredTokens(t *testing.T, db *store.Store, reservation string) config.QuotaTokens {
	t.Helper()
	m, _, err := db.QuotaMeasurement(context.Background(), reservation)
	if err != nil {
		t.Fatal(err)
	}
	return m.Tokens()
}
