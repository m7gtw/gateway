package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func financeAuthorStatement(id, inference, native string) config.QuotaBillingImport {
	return config.QuotaBillingImport{ID: id, Source: "provider_export", SourceURL: "https://billing.example.test/export", SourceSHA256: strings.Repeat("a", 64), AccountID: "account-one", PeriodStart: time.Now().UTC().Add(-24 * time.Hour), PeriodEnd: time.Now().UTC().Add(24 * time.Hour), Currency: "USD", Coverage: "partial", Lines: []config.QuotaBillingLine{{ID: "line-one", ProviderID: "provider", Connection: strings.Repeat("a", 64), UpstreamModel: "exact/upstream", InferenceID: inference, ProviderRequestID: native, Kind: "charge", AmountUSD: "0.000010"}}}
}
func TestQuotaFinanceAuthorImportReconcileArchiveWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn := reviewQuotaConnection(t, url)
	base := reviewQuotaBase()
	a := reviewQuotaAdmission(1)
	if _, e := db.ReserveQuota(ctx, base, a); e != nil {
		t.Fatal(e)
	}
	if e := db.SettleQuota(ctx, a.ID, nil, nil, false, false); e != nil {
		t.Fatal(e)
	}
	if e := db.RecordQuotaProviderReceipt(ctx, a.ID, "req-native-one"); e != nil {
		t.Fatal(e)
	}
	if e := db.RecordQuotaProviderReceipt(ctx, a.ID, "req-other"); !errors.Is(e, store.ErrConflict) {
		t.Fatalf("native rewrite %v", e)
	}
	statement := financeAuthorStatement("statement_one", a.ID, "req-native-one")
	result, e := db.ImportQuotaBilling(ctx, statement, 0, "import")
	if e != nil || result.Matched != 1 || result.Version != 1 {
		t.Fatalf("import %+v %v", result, e)
	}
	duplicate, e := db.ImportQuotaBilling(ctx, statement, 0, "retry")
	if e != nil || !duplicate.Idempotent {
		t.Fatalf("duplicate %+v %v", duplicate, e)
	}
	bad := statement
	bad.ID = "statement_overlap"
	bad.SourceSHA256 = strings.Repeat("b", 64)
	if _, e = db.ImportQuotaBilling(ctx, bad, 1, "overlap"); !errors.Is(e, store.ErrConflict) {
		t.Fatalf("overlapping external line %v", e)
	}
	charge := store.QuotaChargeReconcileInput{ID: "charge_adjust", ImportID: statement.ID, LineID: statement.Lines[0].ID, SourceSHA256: statement.SourceSHA256, Version: 1, Confirmation: "ATTEST_PROVIDER_CHARGE_USD_ONLY"}
	out, e := db.ReconcileQuotaCharge(ctx, charge, "charge")
	if e != nil || out["state"] != "usd_reconciled_tokens_held" {
		t.Fatalf("charge %v %v", out, e)
	}
	if got := reviewQuotaUsed(t, conn, "key", "tokens"); got != 20 {
		t.Fatalf("TPM refunded by cost %d", got)
	}
	if got := reviewQuotaUsed(t, conn, "key", "day"); got != 10000000 {
		t.Fatalf("USD cost delta %d", got)
	}
	if _, e = db.ReconcileQuotaCharge(ctx, charge, "again"); e != nil {
		t.Fatal(e)
	}
	if got := reviewQuotaUsed(t, conn, "key", "day"); got != 10000000 {
		t.Fatalf("duplicate cost changed quota %d", got)
	}
	// Generic server analytics receipts cannot authorize quota reconciliation.
	noProof := store.QuotaReconcileInput{ID: "recover_one", ReservationID: a.ID, MeasurementFingerprint: strings.Repeat("c", 64), Version: 2}
	if _, e = db.ReconcileQuotaReservation(ctx, noProof, "unproven"); !errors.Is(e, store.ErrQuotaFinanceProof) {
		t.Fatalf("unknown evidence accepted %v", e)
	}
	input, output := int64(3), int64(2)
	if e = db.RecordQuotaMeasurement(ctx, a.ID, &input, &output, "", nil); e != nil {
		t.Fatal(e)
	}
	_, fp, e := db.QuotaMeasurement(ctx, a.ID)
	if e != nil {
		t.Fatal(e)
	}
	noProof.MeasurementFingerprint = fp
	recovered, e := db.ReconcileQuotaReservation(ctx, noProof, "recover")
	if e != nil || recovered.Version != 3 {
		t.Fatalf("recover %+v %v", recovered, e)
	}
	if _, e = db.ReconcileQuotaReservation(ctx, noProof, "recover-retry"); e != nil {
		t.Fatal(e)
	}
	if got := reviewQuotaUsed(t, conn, "key", "tokens"); got != 5 {
		t.Fatalf("token delta %d", got)
	}
	if got := reviewQuotaUsed(t, conn, "key", "day"); got != 10000000 {
		t.Fatalf("measurement overwrote provider USD %d", got)
	}
	report, e := db.QuotaFinanceReport(ctx, "", 1, 0)
	if e != nil || report["net_usd"] != "0.00001" || report["total_lines"] != int64(1) {
		t.Fatalf("report %v %v", report, e)
	}
	// Retention can only move old terminal rows and preserves their full immutable
	// financial snapshot, counters, billing rows, reconciliation and proof.
	if _, e = conn.Exec(ctx, `UPDATE gateway_quota_reservations SET created_at=clock_timestamp()-interval '100 days',settled_at=clock_timestamp()-interval '100 days' WHERE id=$1`, a.ID); e != nil {
		t.Fatal(e)
	}
	a2 := reviewQuotaAdmission(2)
	if _, e = db.ReserveQuota(ctx, base, a2); e != nil {
		t.Fatal(e)
	}
	if e = db.SettleQuota(ctx, a2.ID, nil, nil, false, false); e != nil {
		t.Fatal(e)
	}
	preview, e := db.QuotaLedgerRetention(ctx, 90, 100)
	if e != nil || preview.Eligible != 1 || preview.UnknownPreserved != 1 {
		t.Fatalf("preview %+v %v", preview, e)
	}
	corrupt := preview
	corrupt.Fingerprint = strings.Repeat("f", 64)
	if _, e = db.ArchiveQuotaLedger(ctx, corrupt, "ARCHIVE_TERMINAL_LEDGER", "bad-preview"); !errors.Is(e, store.ErrConflict) {
		t.Fatalf("stale preview %v", e)
	}
	archived, e := db.ArchiveQuotaLedger(ctx, preview, "ARCHIVE_TERMINAL_LEDGER", "archive")
	if e != nil || archived.Archived != 1 {
		t.Fatalf("archive %+v %v", archived, e)
	}
	var hot, history, proofs int
	if e = conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_quota_reservations),(SELECT count(*) FROM gateway_quota_ledger_archive),(SELECT count(*) FROM gateway_quota_measurements)`).Scan(&hot, &history, &proofs); e != nil || hot != 1 || history != 1 || proofs != 1 {
		t.Fatalf("preservation %d %d %d %v", hot, history, proofs, e)
	}
	report, e = db.QuotaFinanceReport(ctx, statement.ID, 1, 0)
	if e != nil || report["net_usd"] != "0.00001" {
		t.Fatalf("archive lost actuals %v %v", report, e)
	}
}
func TestQuotaFinanceAuthorAggregateIsNotRequestProofAndTotalsIgnorePageWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	s := financeAuthorStatement("statement_aggregate", "", "")
	s.Lines[0].AmountUSD = "1"
	s.Lines = append(s.Lines, config.QuotaBillingLine{ID: "credit-one", ProviderID: "provider", Connection: strings.Repeat("a", 64), UpstreamModel: "exact/upstream", Kind: "credit", AmountUSD: "-0.1"}, config.QuotaBillingLine{ID: "tax-one", ProviderID: "provider", Connection: strings.Repeat("a", 64), UpstreamModel: "exact/upstream", Kind: "tax", AmountUSD: "0.2"})
	if _, e := db.ImportQuotaBilling(ctx, s, 0, "aggregate"); e != nil {
		t.Fatal(e)
	}
	v, e := db.QuotaFinanceReport(ctx, "", 1, 0)
	if e != nil || v["net_usd"] != "1.1" || v["aggregate_lines"] != int64(3) || v["has_more"] != true {
		t.Fatalf("all rows aggregate %v %v", v, e)
	}
	for _, line := range s.Lines {
		if _, e = db.ReconcileQuotaCharge(ctx, store.QuotaChargeReconcileInput{ID: "bad_charge", ImportID: s.ID, LineID: line.ID, SourceSHA256: s.SourceSHA256, Version: 1, Confirmation: "ATTEST_PROVIDER_CHARGE_USD_ONLY"}, "unproven"); !errors.Is(e, store.ErrQuotaFinanceProof) {
			t.Fatalf("aggregate/credit/tax released quota %v", e)
		}
	}
}
func TestQuotaFinanceAuthorMeasuredContentionWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	other, e := openTestStore(ctx, url)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	base := reviewQuotaBase()
	for i := range base.Policies {
		base.Policies[i].TPM = 100000
		base.Policies[i].BudgetUSD = "100"
	}
	const n = 100
	const workers = 12
	queue := make(chan int, n)
	for i := 1; i <= n; i++ {
		queue <- i
	}
	close(queue)
	durations := make(chan time.Duration, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	started := time.Now()
	for worker := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			pool := db
			if worker%2 != 0 {
				pool = other
			}
			for i := range queue {
				begin := time.Now()
				a := reviewQuotaAdmission(i)
				if _, e := pool.ReserveQuota(ctx, base, a); e != nil {
					errs <- e
					continue
				}
				input, output := int64(3), int64(2)
				if e := pool.RecordQuotaMeasurement(ctx, a.ID, &input, &output, "", nil); e != nil {
					errs <- e
					continue
				}
				if e := pool.SettleQuota(ctx, a.ID, &input, &output, true, false); e != nil {
					errs <- e
					continue
				}
				durations <- time.Since(begin)
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	close(durations)
	for e := range errs {
		t.Fatal(e)
	}
	elapsed := time.Since(started)
	samples := []time.Duration{}
	for d := range durations {
		samples = append(samples, d)
	}
	if len(samples) != n {
		t.Fatalf("completed %d", len(samples))
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	conn := reviewQuotaConnection(t, url)
	if got := reviewQuotaUsed(t, conn, "key", "tokens"); got != 500 {
		t.Fatalf("lost cumulative TPM %d", got)
	}
	if got := reviewQuotaUsed(t, conn, "team", "day"); got != 500000000 {
		t.Fatalf("lost cumulative USD %d", got)
	}
	report := map[string]any{"profile": "PostgreSQL reserve+immutable measurement+settle; synthetic no network provider", "requests": n, "workers": workers, "store_pools": 2, "elapsed_ms": float64(elapsed.Microseconds()) / 1000, "completed_per_second": float64(n) / elapsed.Seconds(), "latency_ms": map[string]float64{"p50": float64(samples[n*50/100].Microseconds()) / 1000, "p95": float64(samples[n*95/100].Microseconds()) / 1000, "p99": float64(samples[n*99/100].Microseconds()) / 1000}, "race_detector": quotaRaceDetectorEnabled, "assertions": "exact shared TPM/USD, 100 immutable measurements, no lost debits", "production_capacity_claim": false}
	raw, _ := json.MarshalIndent(report, "", "  ")
	if path := os.Getenv("GATEWAY_QUOTA_LOAD_OUTPUT"); path != "" {
		if e = os.WriteFile(path, append(raw, '\n'), 0600); e != nil {
			t.Fatal(e)
		}
	}
	t.Log(fmt.Sprintf("quota measured contention: %s", raw))
}

func TestQuotaFinanceAuthorHTTPAuthorizationAndStrictImportsWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	f.server.base.Features["quota_management"] = true
	f.server.base.Features["quota_finance"] = true
	f.server.config.Store(f.server.base)
	if got := adminGet(f.server, "/api/v1/admin/quota-finance/report", f.cookie); got.Code != 200 {
		t.Fatalf("report HTTP %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(f.server, "/api/v1/admin/quota-finance/report", ""); got.Code != 401 {
		t.Fatalf("anonymous report %d", got.Code)
	}
	s := financeAuthorStatement("http_statement", "", "")
	raw, _ := json.Marshal(map[string]any{"version": 0, "statement": s})
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-finance/imports", f.cookie, "wrong", string(raw)); got.Code != 403 {
		t.Fatalf("CSRF %d", got.Code)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-finance/imports", f.cookie, f.csrf, string(raw)); got.Code != 200 {
		t.Fatalf("strict import %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-finance/imports", f.cookie, f.csrf, `{"version":1,"statement":null}`); got.Code != 422 {
		t.Fatalf("null statement %d", got.Code)
	}
	duplicate := strings.Replace(string(raw), `"version":0`, `"version":1,"version":0`, 1)
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-finance/imports", f.cookie, f.csrf, duplicate); got.Code != 400 {
		t.Fatalf("duplicate version %d %s", got.Code, got.Body.String())
	}
	for _, path := range []string{"reconcile", "reconcile-charge"} {
		for _, body := range []string{`{}`, `{"version":null}`, `{"version":-1}`} {
			if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-finance/"+path, f.cookie, f.csrf, body); got.Code != 400 {
				t.Fatalf("%s missing/null version %d %s", path, got.Code, got.Body.String())
			}
		}
	}
	f.server.base.Features["quota_finance"] = false
	if got := adminGet(f.server, "/api/v1/admin/quota-finance/report", f.cookie); got.Code != 404 {
		t.Fatalf("disabled finance %d", got.Code)
	}
	// Turning the flag off removes nothing: the imported statement is
	// there again when it is turned back on.
	f.server.base.Features["quota_finance"] = true
	if got := adminGet(f.server, "/api/v1/admin/quota-finance/report", f.cookie); got.Code != 200 || !strings.Contains(got.Body.String(), "http_statement") {
		t.Fatalf("statement after the flag is back on %d %s", got.Code, got.Body.String())
	}
}
