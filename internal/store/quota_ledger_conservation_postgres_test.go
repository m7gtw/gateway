package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testdatabase"
)

// The quota ledger is conserved. Every counter holds exactly what its
// reservations account for: the reserved amount while a reservation is open
// or unknown (unknown is held, never zero), the measured amount once it is
// settled (tokens for a token dimension, money for a budget, parts
// included), the provider's attested charge when one was reconciled, and
// nothing once it is released. Before this test each test checked the counters
// of its own scenario; nothing recomputed them from the ledger.

// financeVersion is the quota finance state's current version.
func financeVersion(t *testing.T, s *Store) int64 {
	t.Helper()
	var v int64
	if err := s.pool.QueryRow(t.Context(), `SELECT version FROM gateway_quota_finance_state WHERE id=1`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// quotaLedgerDrift is every counter the ledger does not account for
// (testdatabase.QuotaLedgerDrift, which the gateway's tests share).
func quotaLedgerDrift(t *testing.T, s *Store) []string {
	t.Helper()
	return testdatabase.QuotaLedgerDrift(t, s.pool)
}

func assertQuotaLedgerConserved(t *testing.T, s *Store, step string) {
	t.Helper()
	if drift := quotaLedgerDrift(t, s); len(drift) > 0 {
		t.Fatalf("after %s the counters drifted from the ledger:\n%s", step, strings.Join(drift, "\n"))
	}
}

// conservationQuota charges every admission to a team day budget, a team
// token ceiling and a key month budget, at $1 input and $2 output per
// million tokens.
func conservationQuota() config.QuotaConfig {
	return config.QuotaConfig{
		Policies: []config.QuotaPolicy{
			{ID: "team_day", Subject: "team", SubjectID: "acme", BudgetUSD: "1000", BudgetPeriod: "day", TPM: 100_000_000},
			{ID: "key_month", Subject: "key", SubjectID: "k_one", BudgetUSD: "1000", BudgetPeriod: "month"},
		},
		Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "conservation"}},
	}
}

// quotaModelConfig charges every admission to a team day budget with a
// token-per-minute ceiling, a key month budget and a key lifetime budget,
// at $1 input and $2 output per million tokens, and an agent's call at
// $0.03 (a per-call unit, which no token ceiling counts).
func quotaModelConfig() config.QuotaConfig {
	return config.QuotaConfig{
		Policies: []config.QuotaPolicy{
			{ID: "team_day", Subject: "team", SubjectID: "acme", BudgetUSD: "0.15", BudgetPeriod: "day", TPM: 100_000_000},
			{ID: "key_month", Subject: "key", SubjectID: "k_one", BudgetUSD: "0.4", BudgetPeriod: "month"},
			{ID: "key_life", Subject: "key", SubjectID: "k_one", BudgetUSD: "1.2", BudgetPeriod: "lifetime"},
		},
		Rates: append(conservationQuota().Rates, config.QuotaRate{ProviderID: "agent-one", Model: "agent", Unit: config.QuotaUnitAgentCall, Variant: config.AgentProtocolA2A, UnitUSD: "0.03", Connection: strings.Repeat("b", 64), Revision: "conservation-call"}),
	}
}

// quotaModelCallUnits is one agent call at quotaModelConfig's rate:
// $0.03 is 3*10^10 units.
const quotaModelCallUnits = int64(30_000_000_000)

// quotaModelCounters names the counter each budget policy of
// quotaModelConfig limits, and quotaModelLimits the values a limit change
// picks from.
var quotaModelCounters = map[string]string{"team_day": "team/acme/day", "key_month": "key/k_one/month", "key_life": "key/k_one/lifetime"}
var quotaModelLimits = map[string][]string{"team_day": {"0.05", "0.15", "0.3", "1"}, "key_month": {"0.2", "0.4", "1"}, "key_life": {"0.6", "1.2", "3"}}

// quotaModelUnits is the cost of tokens at quotaModelConfig's rate, from
// the contract alone: one unit is 10^-12 USD, so a token of input at $1
// per million is 10^6 units and one of output 2*10^6.
func quotaModelUnits(tokens config.QuotaTokens) int64 {
	return tokens.Input*1_000_000 + tokens.Output*2_000_000
}

// quotaModelHold is the model's account of one reservation: what it
// reserved, the windows it was admitted in, and what the operations so far
// decided about it.
type quotaModelHold struct {
	id                string
	state             string // reserved, unknown, settled or released
	input, output     int64  // the admission's estimate
	units             int64  // the money it reserved
	charges           []quotaCharge
	measured, settled *config.QuotaTokens
	attested          *int64 // an attested provider charge
	raced             bool   // decided by a race: never picked again
	manual            bool   // released by hand
	late              *int64 // a provider charge that arrived after the release by hand
	lateApplied       []bool // per charge: the late charge went back into its window
	// unit is a per-call reservation's unit, and calls the millionths of a
	// call it settled at (one call, or a known zero).
	unit  string
	calls *int64
}

// owes is what the hold accounts for on one of its counters: the reserved
// amount while it is open or unknown (unknown is held, never zero), the
// measured amount once settled, an attested provider charge in place of
// any money amount, nothing once released.
func (h *quotaModelHold) owes(c quotaCharge) int64 {
	money := !quotaTokenDimension(c.Dimension)
	switch h.state {
	case "released":
		return 0
	case "settled":
		if !money {
			return h.settled.Input + h.settled.Output
		}
		if h.attested != nil {
			return *h.attested
		}
		if h.unit != "" {
			return quotaModelCallUnits * *h.calls / config.QuotaCallMeasurement
		}
		return quotaModelUnits(*h.settled)
	default:
		if money && h.attested != nil {
			return *h.attested
		}
		return c.Reserved
	}
}

func (h *quotaModelHold) money() int64 {
	return h.owes(quotaCharge{Dimension: "day"})
}

// quotaModel is the test's own account of the quota ledger. Its counters
// are summed here from the holds, never read back from the store.
type quotaModel struct {
	holds  []*quotaModelHold
	limits map[string]int64 // counter name (subject/id/dimension) to its limit
}

func quotaModelWindowKey(name string, window time.Time) string {
	return name + "@" + window.UTC().Format(time.RFC3339)
}

func (m *quotaModel) counters() map[string]int64 {
	out := map[string]int64{}
	for _, h := range m.holds {
		for i, c := range h.charges {
			key := quotaModelWindowKey(c.Subject+"/"+c.SubjectID+"/"+c.Dimension, c.Window)
			out[key] += h.owes(c)
			if h.late != nil && h.lateApplied[i] {
				out[key] += *h.late
			}
		}
	}
	return out
}

// over says whether a reservation of units does not fit the named limited
// counter's window at now.
func (m *quotaModel) over(name string, units int64, now time.Time, counters map[string]int64) bool {
	dimension := name[strings.LastIndex(name, "/")+1:]
	window, _ := quotaWindow(now, dimension)
	used, limit := counters[quotaModelWindowKey(name, window)], m.limits[name]
	return used > limit || units > limit-used
}

// refuses names a limited counter a reservation of units at now does not
// fit, or "" when every one admits it.
func (m *quotaModel) refuses(units int64, now time.Time) string {
	counters := m.counters()
	names := make([]string, 0, len(m.limits))
	for name := range m.limits {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if m.over(name, units, now, counters) {
			return name
		}
	}
	return ""
}

// check compares the store with the model: every counter row, every
// reservation's state and settled amounts, and the store's own drift check.
func (m *quotaModel) check(t *testing.T, s *Store, trail *propertyTrail) {
	t.Helper()
	ctx := t.Context()
	want := m.counters()
	got := map[string]int64{}
	rows, err := s.pool.Query(ctx, `SELECT subject,subject_id,dimension,window_start,used FROM gateway_quota_counters`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var subject, id, dimension string
		var window time.Time
		var used int64
		if err = rows.Scan(&subject, &id, &dimension, &window, &used); err != nil {
			t.Fatal(err)
		}
		got[quotaModelWindowKey(subject+"/"+id+"/"+dimension, window)] = used
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	var drift []string
	for key := range want {
		if got[key] != want[key] {
			drift = append(drift, fmt.Sprintf("%s: store %d, model %d", key, got[key], want[key]))
		}
	}
	for key, used := range got {
		if _, ok := want[key]; !ok && used != 0 {
			drift = append(drift, fmt.Sprintf("%s: store %d, model none", key, used))
		}
	}
	if len(drift) > 0 {
		slices.Sort(drift)
		t.Fatalf("the counters differ from the model:\n%s\n%s", strings.Join(drift, "\n"), trail)
	}
	type stored struct {
		state         string
		input, output *int64
		actual        *int64
	}
	reservations := map[string]stored{}
	rows, err = s.pool.Query(ctx, `SELECT id,state,input_tokens,output_tokens,actual_units FROM gateway_quota_reservations`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var r stored
		if err = rows.Scan(&id, &r.state, &r.input, &r.output, &r.actual); err != nil {
			t.Fatal(err)
		}
		reservations[id] = r
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(reservations) != len(m.holds) {
		t.Fatalf("%d reservations stored, %d in the model\n%s", len(reservations), len(m.holds), trail)
	}
	for _, h := range m.holds {
		r := reservations[h.id]
		if r.state != h.state {
			t.Fatalf("reservation %s is %q, the model %q\n%s", h.id, r.state, h.state, trail)
		}
		if h.state != "settled" {
			if r.actual != nil {
				t.Fatalf("reservation %s is %s with an actual amount %d\n%s", h.id, h.state, *r.actual, trail)
			}
			continue
		}
		// Never charged below what was used: the measured cost in full,
		// above the reservation too, or the attested provider charge.
		if r.input == nil || r.output == nil || r.actual == nil || *r.input != h.settled.Input || *r.output != h.settled.Output || *r.actual != h.money() {
			t.Fatalf("settled reservation %s stored %v/%v at %v, the model %d/%d at %d\n%s", h.id, r.input, r.output, r.actual, h.settled.Input, h.settled.Output, h.money(), trail)
		}
	}
	if d := quotaLedgerDrift(t, s); len(d) > 0 {
		t.Fatalf("the store's drift check disagrees:\n%s\n%s", strings.Join(d, "\n"), trail)
	}
}

// quotaModelShift moves a window one period of its dimension back.
func quotaModelShift(dimension string, window time.Time) time.Time {
	window = window.UTC()
	switch dimension {
	case "tokens":
		return window.Add(-time.Minute)
	case "week":
		return window.AddDate(0, 0, -7)
	case "month":
		return window.AddDate(0, -1, 0)
	default:
		return window.AddDate(0, 0, -1)
	}
}

const quotaModelShiftSQL = `CASE %s WHEN 'tokens' THEN interval '1 minute' WHEN 'week' THEN interval '7 days' WHEN 'month' THEN interval '1 month' ELSE interval '1 day' END`

// rollQuotaPeriods moves every window of the dimensions one period back,
// the counters, the windows reservations captured and the windows of their
// release records alike, as if that
// period had ended: the current windows start empty, and a reservation
// admitted before settles into the window it was admitted in. The counters
// move out of the way first, so no two rows meet on the unique key.
func rollQuotaPeriods(t *testing.T, s *Store, dimensions []string) {
	t.Helper()
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`SET LOCAL TimeZone='UTC'`,
		`UPDATE gateway_quota_counters SET window_start=window_start-interval '365000 days' WHERE dimension=ANY($1)`,
		`UPDATE gateway_quota_counters SET window_start=window_start+interval '365000 days'-` + fmt.Sprintf(quotaModelShiftSQL, "dimension") + ` WHERE dimension=ANY($1)`,
		`UPDATE gateway_quota_reservations r SET charges=(SELECT jsonb_agg(CASE WHEN ch->>'dimension'=ANY($1) THEN jsonb_set(ch,'{window}',to_jsonb((ch->>'window')::timestamptz-` + fmt.Sprintf(quotaModelShiftSQL, "ch->>'dimension'") + `)) ELSE ch END ORDER BY o) FROM jsonb_array_elements(r.charges) WITH ORDINALITY e(ch,o))
 WHERE EXISTS(SELECT 1 FROM jsonb_array_elements(r.charges) ch WHERE ch->>'dimension'=ANY($1))`,
	} {
		args := []any{dimensions}
		if !strings.Contains(statement, "$1") {
			args = nil
		}
		if _, err = tx.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	// The windows a manual release gave back, and those a later charge went
	// back into, are the reservation's windows: they move with them.
	for _, table := range []string{"gateway_quota_manual_releases", "gateway_quota_release_charges"} {
		statement := `UPDATE ` + table + ` r SET windows=(SELECT jsonb_agg(CASE WHEN w->>'dimension'=ANY($1) THEN jsonb_set(w,'{window_start}',to_jsonb((w->>'window_start')::timestamptz-` + fmt.Sprintf(quotaModelShiftSQL, "w->>'dimension'") + `)) ELSE w END ORDER BY o) FROM jsonb_array_elements(r.windows) WITH ORDINALITY e(w,o))
 WHERE EXISTS(SELECT 1 FROM jsonb_array_elements(r.windows) w WHERE w->>'dimension'=ANY($1))`
		if _, err = tx.Exec(ctx, statement, dimensions); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// quotaModelOperations is what a step draws from; admit and settle twice,
// so sequences keep open reservations to work on.
var quotaModelOperations = []string{"admit", "admit", "admit", "admit call", "settle", "settle", "measure", "settle unknown", "cancel", "late decision", "concurrent settle", "race", "reconcile", "attest", "manual release", "late charge", "roll day", "roll month", "limit change"}

// attestQuotaCharge records the provider's native ID for a reservation,
// imports a statement with one matched charge line of amount for it, and
// returns the answer of the operator's attestation of that charge; n names
// the finance operations uniquely within a test.
func attestQuotaCharge(t *testing.T, s *Store, ctx context.Context, reservation string, n int, amount int64) error {
	t.Helper()
	native := fmt.Sprintf("native-%d", n)
	if err := s.RecordQuotaProviderReceipt(ctx, reservation, native); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(native))
	now := time.Now().UTC()
	statement := config.QuotaBillingImport{ID: fmt.Sprintf("statement-%d", n), Source: "provider_export", SourceURL: "https://billing.example.test/export", SourceSHA256: hex.EncodeToString(digest[:]), AccountID: "account-one", PeriodStart: now.Add(-24 * time.Hour), PeriodEnd: now.Add(24 * time.Hour), Currency: "USD", Coverage: "partial",
		Lines: []config.QuotaBillingLine{{ID: fmt.Sprintf("line-%d", n), ProviderID: "provider", Connection: strings.Repeat("a", 64), UpstreamModel: "upstream", InferenceID: reservation, ProviderRequestID: native, Kind: "charge", AmountUSD: config.QuotaUSD(amount)}}}
	imported, err := s.ImportQuotaBilling(ctx, statement, financeVersion(t, s), "property-test")
	if err != nil || imported.Matched != 1 {
		t.Fatalf("statement import: %+v %v", imported, err)
	}
	_, err = s.ReconcileQuotaCharge(ctx, QuotaChargeReconcileInput{ID: fmt.Sprintf("charge-%d", n), ImportID: statement.ID, LineID: statement.Lines[0].ID, SourceSHA256: statement.SourceSHA256, Version: financeVersion(t, s), Confirmation: "ATTEST_PROVIDER_CHARGE_USD_ONLY"}, "property-test")
	return err
}

// A provider charge that arrives after a manual release goes back into the
// windows the release gave back while the reservation stays released: the
// ledger accounts for it, so the drift check reports no drift.
func TestQuotaLedgerCountsAChargeAfterAManualReleasePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	q := conservationQuota()
	a := hierarchyAdmission("k_one", "acme")
	a.HierarchicalQuotasEnabled = false
	res, err := s.ReserveQuota(ctx, q, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SettleQuotaTokens(ctx, res.ID, nil, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReleaseUnknownQuotaReservations(ctx, QuotaManualReleaseInput{ID: "release-one", Version: financeVersion(t, s), Reason: "provider gives no request ID to match", Confirmation: QuotaManualReleaseConfirmation, ReservationIDs: []string{res.ID}}, QuotaWiderBudgets{}, "regression"); err != nil {
		t.Fatal(err)
	}
	assertQuotaLedgerConserved(t, s, "a manual release")
	if err = attestQuotaCharge(t, s, ctx, res.ID, 1, 300_000_000_000); err != nil {
		t.Fatal(err)
	}
	var applied int64
	if err = s.pool.QueryRow(ctx, `SELECT sum((w->>'applied')::bigint) FROM gateway_quota_release_charges, jsonb_array_elements(windows) w`).Scan(&applied); err != nil || applied == 0 {
		t.Fatalf("the charge went back into no window: %d %v", applied, err)
	}
	assertQuotaLedgerConserved(t, s, "a charge after the manual release")
}

// TestQuotaLedgerConservedUnderRandomOperationsPostgres runs seeded random
// sequences of what the gateway and its operators do to budgets and
// reservations, and compares the store with a model after every step:
// admit (refused exactly when a limited window would pass its limit),
// admit an agent call at its per-call rate (settled at one call or a known
// zero, unknown, released, decided late or released by hand like any
// other), measure and settle (above the reservation too), measure without settling
// (a crash in between), settle unknown, cancel an unsent request, a late or
// repeated decision on a decided reservation, four replicas settling one
// reservation at once, a release racing a settlement, reconcile from the
// measurement, an attested provider charge, an audited manual release, a
// day or month period ending, and a limit change. The model's counters are
// summed from its own holds at the contract's rate; the store must match
// every counter row, every reservation's state and settled amounts, and
// its own drift check.
func TestQuotaLedgerConservedUnderRandomOperationsPostgres(t *testing.T) {
	covered := map[string]int{}
	allFixed := runPropertySeeds(t, []uint64{1, 2, 3, 4}, func(t *testing.T, seed uint64) {
		for op, n := range runQuotaModel(t, seed, 120) {
			covered[op] += n
		}
	})
	if allFixed {
		for _, op := range append(slices.Compact(slices.Sorted(slices.Values(quotaModelOperations))), "admit: refused", "late decision: refused", "manual release: refused") {
			if covered[op] == 0 {
				t.Errorf("the fixed seeds never ran %q: add a seed that does", op)
			}
		}
	}
}

func runQuotaModel(t *testing.T, seed uint64, steps int) map[string]int {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	q := quotaModelConfig()
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	m := &quotaModel{limits: map[string]int64{}}
	for _, p := range q.Policies {
		limit, err := config.QuotaDecimalUnits(p.BudgetUSD)
		if err != nil {
			t.Fatal(err)
		}
		m.limits[quotaModelCounters[p.ID]] = limit
	}
	trail := &propertyTrail{}
	ran := map[string]int{}
	r := rand.New(rand.NewPCG(seed, 274))
	finance := 0
	dbNow := func() time.Time {
		var now time.Time
		if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}
	holds := func(keep func(h *quotaModelHold) bool) []*quotaModelHold {
		var out []*quotaModelHold
		for _, h := range m.holds {
			if !h.raced && keep(h) {
				out = append(out, h)
			}
		}
		return out
	}
	measure := func(h *quotaModelHold) config.QuotaTokens {
		// Up to half again what was reserved: some settle above their hold.
		return config.QuotaTokens{Input: r.Int64N(h.input*3/2) + 1, Output: r.Int64N(h.output*3/2 + 1)}
	}
	record := func(h *quotaModelHold, tokens config.QuotaTokens) {
		if err := s.RecordQuotaTokenMeasurement(ctx, h.id, tokens, "", nil); err != nil {
			t.Fatalf("measurement of %s: %v\n%s", h.id, err, trail)
		}
		h.measured = &tokens
	}
	expect := func(what string, err, want error) {
		if want == nil && err != nil || want != nil && !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v\n%s", what, err, want, trail)
		}
	}
	for step := range steps {
		op := quotaModelOperations[r.IntN(len(quotaModelOperations))]
		var candidates []*quotaModelHold
		// A call reservation is decided by the gateway's settlement alone
		// (settle, unknown, cancel, a late decision) or released by hand:
		// it has no token measurement to reconcile, and no provider
		// statement names it.
		switch op {
		case "settle", "settle unknown", "cancel":
			candidates = holds(func(h *quotaModelHold) bool { return h.state == "reserved" })
		case "concurrent settle":
			candidates = holds(func(h *quotaModelHold) bool { return h.state == "reserved" && h.unit == "" })
		case "measure", "race":
			candidates = holds(func(h *quotaModelHold) bool { return h.state == "reserved" && h.measured == nil && h.unit == "" })
		case "late decision":
			candidates = holds(func(h *quotaModelHold) bool { return h.state != "reserved" })
		case "reconcile":
			candidates = holds(func(h *quotaModelHold) bool {
				return (h.state == "reserved" || h.state == "unknown") && h.measured != nil
			})
		case "attest":
			candidates = holds(func(h *quotaModelHold) bool { return h.state == "unknown" && h.attested == nil && h.unit == "" })
		case "manual release":
			candidates = holds(func(h *quotaModelHold) bool { return h.state == "unknown" })
		case "late charge":
			candidates = holds(func(h *quotaModelHold) bool { return h.manual && h.late == nil && h.unit == "" })
		}
		needsHold := op != "admit" && op != "admit call" && op != "roll day" && op != "roll month" && op != "limit change"
		if needsHold && len(candidates) == 0 {
			op = "admit"
		}
		var h *quotaModelHold
		if needsHold && op != "admit" {
			h = candidates[r.IntN(len(candidates))]
		}
		ran[op]++
		// A call's settlement: one call, a known zero (a refusal before
		// work), or none (unknown, released).
		one, zero := int64(config.QuotaCallMeasurement), int64(0)
		switch op {
		case "admit", "admit call":
			input, output := r.Int64N(80_000)+1, r.Int64N(8_000)+1
			units := quotaModelUnits(config.QuotaTokens{Input: input, Output: output})
			a := hierarchyAdmission("k_one", "acme")
			if op == "admit call" {
				// No tokens: the team's token ceiling does not count it.
				input, output, units = 0, 0, quotaModelCallUnits
				a.ProviderID, a.UpstreamModel, a.Connection = "agent-one", "agent", strings.Repeat("b", 64)
				a.Unit, a.Variant, a.UnitCount = config.QuotaUnitAgentCall, config.AgentProtocolA2A, config.QuotaCallMeasurement
				a.EnforceTPM = false
			}
			before := dbNow()
			refusal := m.refuses(units, before)
			a.HierarchicalQuotasEnabled = false
			a.InputTokens, a.OutputTokens = input, output
			res, err := s.ReserveQuota(ctx, q, a)
			after := dbNow()
			// A real day or month boundary between the two readings
			// changes the window the store used; the model then cannot
			// say which, and this one decision is not compared.
			sameWindows := true
			for _, dimension := range []string{"day", "month"} {
				w1, _ := quotaWindow(before, dimension)
				w2, _ := quotaWindow(after, dimension)
				sameWindows = sameWindows && w1.Equal(w2)
			}
			if err != nil {
				var exceeded *QuotaExceeded
				if !errors.As(err, &exceeded) {
					t.Fatalf("admission: %v\n%s", err, trail)
				}
				name := quotaModelCounters[exceeded.PolicyID]
				if sameWindows && (refusal == "" || name == "" || !m.over(name, units, before, m.counters())) {
					t.Fatalf("admission of %d units refused by %s/%s, the model refuses on %q\n%s", units, exceeded.PolicyID, exceeded.Dimension, refusal, trail)
				}
				ran["admit: refused"]++
				trail.add("step %d: admit %d units: refused by %s", step, units, name)
				break
			}
			if sameWindows && refusal != "" {
				t.Fatalf("admission of %d units passed the %s limit\n%s", units, refusal, trail)
			}
			var raw []byte
			if err = s.pool.QueryRow(ctx, `SELECT charges FROM gateway_quota_reservations WHERE id=$1`, res.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			hold := &quotaModelHold{id: res.ID, state: "reserved", input: input, output: output, units: units, unit: a.Unit}
			if err = json.Unmarshal(raw, &hold.charges); err != nil {
				t.Fatal(err)
			}
			if res.ReservedUnits != units || res.ReservedTokens != input+output {
				t.Fatalf("reserved %d units and %d tokens, the rate says %d and %d\n%s", res.ReservedUnits, res.ReservedTokens, units, input+output, trail)
			}
			limited := 0
			for _, c := range hold.charges {
				window, _ := quotaWindow(res.CreatedAt, c.Dimension)
				amount := units
				if quotaTokenDimension(c.Dimension) {
					amount = input + output
				}
				if !c.Window.Equal(window) || c.Reserved != amount {
					t.Fatalf("charge %+v: want window %s and %d\n%s", c, window, amount, trail)
				}
				if _, ok := m.limits[c.Subject+"/"+c.SubjectID+"/"+c.Dimension]; ok {
					limited++
				}
			}
			if limited != len(m.limits) {
				t.Fatalf("the reservation charges %d of the %d limited counters\n%s", limited, len(m.limits), trail)
			}
			m.holds = append(m.holds, hold)
			trail.add("step %d: %s %d units as %s", step, op, units, hold.id)
		case "settle":
			if h.unit != "" {
				// As the gateway settles a call: its measurement, then the
				// settlement, at one call or a known zero.
				count := []int64{one, zero}[r.IntN(2)]
				if err := s.RecordQuotaMeasurement(ctx, h.id, &zero, &zero, h.unit, &count); err != nil {
					t.Fatalf("measurement of call %s: %v\n%s", h.id, err, trail)
				}
				expect("call settlement", s.SettleQuotaUnits(ctx, h.id, h.unit, &count, true, false), nil)
				h.state, h.settled, h.calls = "settled", &config.QuotaTokens{}, &count
				trail.add("step %d: settle call %s at %d", step, h.id, count)
				break
			}
			tokens := measure(h)
			if h.measured != nil {
				tokens = *h.measured
			} else {
				record(h, tokens)
			}
			expect("settlement", s.SettleQuotaTokens(ctx, h.id, &tokens, true, false), nil)
			h.state, h.settled = "settled", &tokens
			trail.add("step %d: settle %s at %d+%d tokens", step, h.id, tokens.Input, tokens.Output)
		case "measure":
			record(h, measure(h))
			trail.add("step %d: measure %s and stop before settling", step, h.id)
		case "settle unknown":
			if h.unit != "" {
				expect("unknown call settlement", s.SettleQuotaUnits(ctx, h.id, h.unit, nil, false, false), nil)
				h.state = "unknown"
				trail.add("step %d: settle call %s unknown", step, h.id)
				break
			}
			tokens := measure(h)
			if h.measured == nil && r.IntN(2) == 0 {
				record(h, tokens)
			}
			expect("unknown settlement", s.SettleQuotaTokens(ctx, h.id, &tokens, false, false), nil)
			h.state = "unknown"
			trail.add("step %d: settle %s unknown (measured: %v)", step, h.id, h.measured != nil)
		case "cancel":
			if h.unit != "" {
				expect("release of an unsent call", s.SettleQuotaUnits(ctx, h.id, h.unit, nil, false, true), nil)
			} else {
				expect("release of an unsent request", s.SettleQuotaTokens(ctx, h.id, nil, false, true), nil)
			}
			h.state = "released"
			trail.add("step %d: cancel %s", step, h.id)
		case "late decision":
			// First terminal decision wins: a repeat of it changes nothing,
			// a different one is refused, and an unknown hold ignores
			// every settlement until a reconciliation or a release by hand.
			kind := r.IntN(4)
			var tokens config.QuotaTokens
			if h.unit == "" {
				tokens = measure(h)
			}
			if h.settled != nil {
				tokens = *h.settled
				if kind == 1 {
					tokens.Output++
				}
			}
			// A call's repeat names the count it settled at, or one call;
			// a different decision names the other.
			count := one
			if h.calls != nil {
				count = *h.calls
				if kind == 1 {
					count = one - count
				}
			}
			var err, want error
			switch kind {
			case 0, 1:
				if h.unit != "" {
					err = s.SettleQuotaUnits(ctx, h.id, h.unit, &count, true, false)
				} else {
					err = s.SettleQuotaTokens(ctx, h.id, &tokens, true, false)
				}
				if h.state == "released" || h.state == "settled" && kind == 1 {
					want = ErrConflict
				}
			case 2:
				if h.unit != "" {
					err = s.SettleQuotaUnits(ctx, h.id, h.unit, nil, false, false)
				} else {
					err = s.SettleQuotaTokens(ctx, h.id, &tokens, false, false)
				}
				if h.state != "unknown" {
					want = ErrConflict
				}
			case 3:
				if h.unit != "" {
					err = s.SettleQuotaUnits(ctx, h.id, h.unit, nil, false, true)
				} else {
					err = s.SettleQuotaTokens(ctx, h.id, nil, false, true)
				}
				if h.state == "settled" || h.state == "unknown" && h.attested != nil {
					want = ErrConflict
				}
			}
			expect(fmt.Sprintf("decision %d on a %s reservation", kind, h.state), err, want)
			if want != nil {
				ran["late decision: refused"]++
			}
			trail.add("step %d: late decision %d on %s %s", step, kind, h.state, h.id)
		case "concurrent settle":
			tokens := measure(h)
			if h.measured != nil {
				tokens = *h.measured
			} else {
				record(h, tokens)
			}
			var wg sync.WaitGroup
			errs := make(chan error, 4)
			for range 4 {
				wg.Go(func() { errs <- s.SettleQuotaTokens(ctx, h.id, &tokens, true, false) })
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				expect("concurrent identical settlement", err, nil)
			}
			h.state, h.settled = "settled", &tokens
			trail.add("step %d: four replicas settle %s", step, h.id)
		case "race":
			// A zero settlement and a release race: exactly one wins and
			// the other is refused. Either leaves the same counters, so
			// the sequence goes on the same way whichever won.
			zero := int64(0)
			settled, released := make(chan error, 1), make(chan error, 1)
			var wg sync.WaitGroup
			wg.Go(func() { settled <- s.SettleQuota(ctx, h.id, &zero, &zero, true, false) })
			wg.Go(func() { released <- s.SettleQuota(ctx, h.id, nil, nil, false, true) })
			wg.Wait()
			settleErr, releaseErr := <-settled, <-released
			var state string
			if err := s.pool.QueryRow(ctx, `SELECT state FROM gateway_quota_reservations WHERE id=$1`, h.id).Scan(&state); err != nil {
				t.Fatal(err)
			}
			switch {
			case state == "settled" && settleErr == nil && errors.Is(releaseErr, ErrConflict):
				h.settled = &config.QuotaTokens{}
			case state == "released" && releaseErr == nil && errors.Is(settleErr, ErrConflict):
			default:
				t.Fatalf("a settlement and a release raced: %s, settle %v, release %v\n%s", state, settleErr, releaseErr, trail)
			}
			h.state, h.raced = state, true
			trail.add("step %d: race on %s: %s", step, h.id, state)
		case "reconcile":
			var fingerprint string
			var version int64
			if err := s.pool.QueryRow(ctx, `SELECT m.fingerprint,f.version FROM gateway_quota_measurements m,gateway_quota_finance_state f WHERE m.id=$1 AND f.id=1`, h.id).Scan(&fingerprint, &version); err != nil {
				t.Fatal(err)
			}
			finance++
			_, err := s.ReconcileQuotaReservation(ctx, QuotaReconcileInput{ID: fmt.Sprintf("reconcile-%d", finance), ReservationID: h.id, MeasurementFingerprint: fingerprint, Version: version}, "property-test")
			expect("reconciliation from the measurement", err, nil)
			trail.add("step %d: reconcile %s %s", step, h.state, h.id)
			h.state, h.settled = "settled", h.measured
		case "attest":
			finance++
			amount := (r.Int64N(2*h.units/1_000_000) + 1) * 1_000_000
			expect("attested provider charge", attestQuotaCharge(t, s, ctx, h.id, finance, amount), nil)
			h.attested = &amount
			trail.add("step %d: attest %d units for %s", step, amount, h.id)
		case "late charge":
			// The provider's charge for a reservation released by hand goes
			// back into the money windows the release gave back, those
			// still current (a lifetime window always is); the
			// reservation stays released.
			finance++
			amount := (r.Int64N(2*h.units/1_000_000) + 1) * 1_000_000
			now := dbNow()
			expect("a charge after a manual release", attestQuotaCharge(t, s, ctx, h.id, finance, amount), nil)
			h.late, h.lateApplied = &amount, make([]bool, len(h.charges))
			for i, c := range h.charges {
				current, _ := quotaWindow(now, c.Dimension)
				h.lateApplied[i] = !quotaTokenDimension(c.Dimension) && (c.Dimension == "lifetime" || c.Window.Equal(current))
			}
			trail.add("step %d: a charge of %d units arrives for %s, released by hand", step, amount, h.id)
		case "manual release":
			finance++
			_, err := s.ReleaseUnknownQuotaReservations(ctx, QuotaManualReleaseInput{ID: fmt.Sprintf("release-%d", finance), Version: financeVersion(t, s), Reason: "provider gives no request ID to match", Confirmation: QuotaManualReleaseConfirmation, ReservationIDs: []string{h.id}}, QuotaWiderBudgets{}, "property-test")
			var want error
			switch {
			case h.measured != nil:
				want = ErrQuotaReleaseMeasured
			case h.attested != nil:
				want = ErrQuotaReleaseCharged
			}
			expect("manual release", err, want)
			if want == nil {
				h.state, h.manual = "released", true
			} else {
				ran["manual release: refused"]++
			}
			trail.add("step %d: manual release of %s (refusal %v)", step, h.id, want)
		case "roll day", "roll month":
			dimensions := []string{"tokens", "tokens_day", "day"}
			if op == "roll month" {
				dimensions = append(dimensions, "week", "month")
			}
			rollQuotaPeriods(t, s, dimensions)
			for _, hold := range m.holds {
				for i, c := range hold.charges {
					if slices.Contains(dimensions, c.Dimension) {
						hold.charges[i].Window = quotaModelShift(c.Dimension, c.Window)
					}
				}
			}
			trail.add("step %d: %s", step, op)
		case "limit change":
			p := config.CloneQuotaPolicies(q.Policies)[r.IntN(len(q.Policies))]
			choices := quotaModelLimits[p.ID]
			p.BudgetUSD = choices[r.IntN(len(choices))]
			catalog, err := s.QuotaCatalog(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.UpsertQuotaPolicy(ctx, q, p, catalog.Version, config.QuotaBaseFingerprint(q), fmt.Sprintf("limit-%d", step)); err != nil {
				t.Fatalf("limit change: %v\n%s", err, trail)
			}
			limit, err := config.QuotaDecimalUnits(p.BudgetUSD)
			if err != nil {
				t.Fatal(err)
			}
			m.limits[quotaModelCounters[p.ID]] = limit
			trail.add("step %d: %s limit to %s", step, p.ID, p.BudgetUSD)
		}
		m.check(t, s, trail)
	}
	return ran
}

// The drift check itself: a counter moved without a ledger change, and a
// ledger amount changed without its counter, are both reported.
func TestQuotaLedgerDriftIsDetectedPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	q := conservationQuota()
	a := hierarchyAdmission("k_one", "acme")
	a.HierarchicalQuotasEnabled = false
	res, err := s.ReserveQuota(ctx, q, a)
	if err != nil {
		t.Fatal(err)
	}
	tokens := config.QuotaTokens{Input: 1000, Output: 10}
	if err = s.RecordQuotaTokenMeasurement(ctx, res.ID, tokens, "", nil); err != nil {
		t.Fatal(err)
	}
	if err = s.SettleQuotaTokens(ctx, res.ID, &tokens, true, false); err != nil {
		t.Fatal(err)
	}
	assertQuotaLedgerConserved(t, s, "a settled reservation")
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_quota_counters SET used=used+1 WHERE subject='team' AND dimension='day'`); err != nil {
		t.Fatal(err)
	}
	if drift := quotaLedgerDrift(t, s); len(drift) != 1 || !strings.Contains(drift[0], "team/acme/day") {
		t.Fatalf("a counter moved by hand: %v", drift)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_quota_counters SET used=used-1 WHERE subject='team' AND dimension='day'`); err != nil {
		t.Fatal(err)
	}
	assertQuotaLedgerConserved(t, s, "the counter restored")
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_quota_reservations SET actual_units=actual_units+1 WHERE id=$1`, res.ID); err != nil {
		t.Fatal(err)
	}
	// Every money counter the reservation charged drifts; its token
	// counters do not.
	drift := quotaLedgerDrift(t, s)
	if !slices.ContainsFunc(drift, func(d string) bool { return strings.HasPrefix(d, "team/acme/day ") }) || !slices.ContainsFunc(drift, func(d string) bool { return strings.HasPrefix(d, "key/k_one/month ") }) || slices.ContainsFunc(drift, func(d string) bool { return strings.Contains(d, "/tokens") }) {
		t.Fatalf("a ledger amount changed by hand: %v", drift)
	}
}
