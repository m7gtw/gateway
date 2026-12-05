package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/store"
	"strings"
	"testing"
	"time"
)

func TestQuotaFinanceHistoryReviewLateBillingMatchesArchiveWithoutSecondDebitPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	base, a := reviewQuotaBase(), reviewQuotaAdmission(1)
	base.Rates[0].ResponseModels = []string{"history-canonical"}
	if _, err := db.ReserveQuota(ctx, base, a); err != nil {
		t.Fatal(err)
	}
	in, out := int64(3), int64(2)
	if err := db.RecordQuotaMeasurement(ctx, a.ID, &in, &out, "", nil, "history-canonical"); err != nil {
		t.Fatal(err)
	}
	_, fp, err := db.QuotaMeasurement(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SettleQuota(ctx, a.ID, &in, &out, true, false); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordQuotaProviderReceipt(ctx, a.ID, "req_history"); err != nil {
		t.Fatal(err)
	}
	conn := reviewQuotaConnection(t, url)
	old := time.Now().UTC().AddDate(0, 0, -100).Truncate(time.Second)
	if _, err := conn.Exec(ctx, `UPDATE gateway_quota_reservations SET created_at=$2,settled_at=$2 WHERE id=$1`, a.ID, old); err != nil {
		t.Fatal(err)
	}
	preview, err := db.QuotaLedgerRetention(ctx, 90, 10)
	if err != nil || preview.Eligible != 1 {
		t.Fatal(preview, err)
	}
	if _, err := db.ArchiveQuotaLedger(ctx, preview, "ARCHIVE_TERMINAL_LEDGER", "history_archive"); err != nil {
		t.Fatal(err)
	}
	statement := financeAuthorStatement("late_statement", a.ID, "req_history")
	statement.Lines[0].UpstreamModel = "history-canonical"
	statement.PeriodStart, statement.PeriodEnd = old.Add(-time.Hour), old.Add(time.Hour)
	credit, tax := statement.Lines[0], statement.Lines[0]
	credit.ID, credit.Kind, credit.AmountUSD = "history_credit", "credit", "-0.000002"
	tax.ID, tax.Kind, tax.AmountUSD = "history_tax", "tax", "0.000001"
	statement.Lines = append(statement.Lines, credit, tax)
	result, err := db.ImportQuotaBilling(ctx, statement, 1, "late_billing")
	if err != nil || result.Matched != 3 || result.Unmatched != 0 {
		t.Fatalf("late charges lost archived attribution: %+v %v", result, err)
	}
	report, err := db.QuotaFinanceReport(ctx, statement.ID, 1, 0)
	if err != nil || report["net_usd"] != "0.000009" || report["linked_estimated_usd"] != "0.000005" || report["matched_lines"] != int64(3) || report["has_more"] != true {
		t.Fatalf("historical report %+v %v", report, err)
	}
	// Import and proof lookup never authorize adjusting a terminal archived
	// reservation or deducting its estimated usage again.
	charge := store.QuotaChargeReconcileInput{ID: "late_charge", ImportID: statement.ID, LineID: statement.Lines[0].ID, SourceSHA256: statement.SourceSHA256, Version: 2, Confirmation: "ATTEST_PROVIDER_CHARGE_USD_ONLY"}
	if _, err := db.ReconcileQuotaCharge(ctx, charge, "late_adjust"); !errors.Is(err, store.ErrQuotaFinanceProof) {
		t.Fatalf("archived terminal charge adjustment: %v", err)
	}
	if _, err := db.ReconcileQuotaReservation(ctx, store.QuotaReconcileInput{ID: "late_recover", ReservationID: a.ID, MeasurementFingerprint: fp, Version: 2}, "late_recover"); !errors.Is(err, store.ErrQuotaFinanceProof) {
		t.Fatalf("archived terminal recovery: %v", err)
	}
	if got := reviewQuotaUsed(t, conn, "key", "tokens"); got != 5 {
		t.Fatalf("late billing changed TPM: %d", got)
	}
	if got := reviewQuotaUsed(t, conn, "key", "day"); got != 5000000 {
		t.Fatalf("late billing changed USD: %d", got)
	}
	evidence, err := db.QuotaFinanceEvidence(ctx, a.ID)
	if err != nil || evidence["measurement_available"] != true || evidence["provider_request_id"] != "req_history" || evidence["state"] != "settled" || evidence["archived"] != true {
		t.Fatalf("archival erased proof visibility: %+v %v", evidence, err)
	}
}

func TestQuotaFinanceHistoryReviewResponseModelUsesImmutableApprovalPostgres(t *testing.T) {
	for _, approved := range []bool{false, true} {
		t.Run(map[bool]string{false: "unapproved", true: "approved"}[approved], func(t *testing.T) {
			db, url := isolatedPostgresStore(t)
			ctx := context.Background()
			base, a := reviewQuotaBase(), reviewQuotaAdmission(1)
			if approved {
				base.Rates[0].ResponseModels = []string{"snapshot-approved"}
			}
			if _, err := db.ReserveQuota(ctx, base, a); err != nil {
				t.Fatal(err)
			}
			if err := db.SettleQuota(ctx, a.ID, nil, nil, false, false); err != nil {
				t.Fatal(err)
			}
			one := int64(1)
			if err := db.RecordQuotaMeasurement(ctx, a.ID, &one, &one, "", nil, "snapshot-approved"); approved && err != nil || !approved && !errors.Is(err, store.ErrQuotaProfile) {
				t.Fatalf("measurement writer approval: %v", err)
			}
			conn := reviewQuotaConnection(t, url)
			if !approved {
				// Simulate inconsistent stored evidence with an intact content hash.
				// Finance must revalidate its semantics, not accept a digest as trust.
				proof := store.QuotaMeasurement{ID: a.ID, ProviderID: a.ProviderID, UpstreamModel: a.UpstreamModel, Connection: a.Connection, InputTokens: 1, OutputTokens: 1, ResponseModel: "snapshot-approved"}
				raw, _ := json.Marshal(proof)
				h := sha256.Sum256(raw)
				if _, err := conn.Exec(ctx, `INSERT INTO gateway_quota_measurements(id,body,fingerprint)VALUES($1,$2,$3)`, a.ID, raw, hex.EncodeToString(h[:])); err != nil {
					t.Fatal(err)
				}
			}
			_, fp, err := db.QuotaMeasurement(ctx, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			// Changing the caller's config cannot expand the immutable rate
			// captured by the reservation and must not revoke approved history.
			base.Rates[0].ResponseModels = []string{"new-unrelated-model"}
			_, err = db.ReconcileQuotaReservation(ctx, store.QuotaReconcileInput{ID: "history_recover", ReservationID: a.ID, MeasurementFingerprint: fp, Version: 0}, "review")
			if approved && err != nil || !approved && !errors.Is(err, store.ErrQuotaFinanceProof) {
				t.Fatalf("finance accepted model outside captured approval=%t: %v", approved, err)
			}
			if !approved {
				if err := db.RecordQuotaProviderReceipt(ctx, a.ID, "req_unapproved"); err != nil {
					t.Fatal(err)
				}
				statement := financeAuthorStatement("unapproved_statement", a.ID, "req_unapproved")
				statement.SourceSHA256 = strings.Repeat("b", 64)
				if _, err := db.ImportQuotaBilling(ctx, statement, 0, "review"); !errors.Is(err, store.ErrQuotaFinanceProof) {
					t.Fatalf("import estimated unapproved response model: %v", err)
				}
			}
		})
	}
}

func TestQuotaFinanceHistoryReviewBillingCanonicalModelRequiresObservedProofPostgres(t *testing.T) {
	for _, name := range []string{"requested", "observed_canonical", "allowed_not_observed", "unlisted"} {
		t.Run(name, func(t *testing.T) {
			db, _ := isolatedPostgresStore(t)
			ctx := context.Background()
			base, a := reviewQuotaBase(), reviewQuotaAdmission(1)
			base.Rates[0].ResponseModels = []string{"canonical-observed", "canonical-not-observed"}
			if _, err := db.ReserveQuota(ctx, base, a); err != nil {
				t.Fatal(err)
			}
			if err := db.SettleQuota(ctx, a.ID, nil, nil, false, false); err != nil {
				t.Fatal(err)
			}
			in, out := int64(3), int64(2)
			if err := db.RecordQuotaMeasurement(ctx, a.ID, &in, &out, "", nil, "canonical-observed"); err != nil {
				t.Fatal(err)
			}
			if err := db.RecordQuotaProviderReceipt(ctx, a.ID, "req_canonical"); err != nil {
				t.Fatal(err)
			}
			statement := financeAuthorStatement("canonical_statement", a.ID, "req_canonical")
			billingModel := map[string]string{"requested": a.UpstreamModel, "observed_canonical": "canonical-observed", "allowed_not_observed": "canonical-not-observed", "unlisted": "canonical-unlisted"}[name]
			statement.Lines[0].UpstreamModel = billingModel
			result, err := db.ImportQuotaBilling(ctx, statement, 0, "canonical_billing")
			if err != nil {
				t.Fatal(err)
			}
			wantMatched := 0
			if name == "requested" || name == "observed_canonical" {
				wantMatched = 1
			}
			if result.Matched != wantMatched || result.Unmatched != 1-wantMatched {
				t.Fatalf("billing model attribution %+v", result)
			}
			report, err := db.QuotaFinanceReport(ctx, statement.ID, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			lines := report["lines"].([]map[string]any)
			if len(lines) != 1 || lines[0]["upstream_model"] != billingModel {
				t.Fatalf("provider billing model was rewritten: %+v", lines)
			}
			if wantMatched == 1 && lines[0]["estimated_usd"] != "0.000005" {
				t.Fatalf("canonical match repriced captured request: %+v", lines)
			}
			if wantMatched == 0 {
				if _, ok := lines[0]["estimated_usd"]; ok {
					t.Fatalf("unobserved model inherited estimate: %+v", lines)
				}
			}
		})
	}
}
