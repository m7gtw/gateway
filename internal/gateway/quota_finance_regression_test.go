package gateway

import (
	"context"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Independent regressions exercise the distinction between immutable observed
// usage, provider charge attestation, and the ledger's actual committed amount.
func TestQuotaFinanceReviewRecoveredBilledAmountAndMediaIdempotencePostgres(t *testing.T) {
	for _, media := range []bool{false, true} {
		t.Run(map[bool]string{false: "tokens", true: "physical_unit"}[media], func(t *testing.T) {
			db, url := isolatedPostgresStore(t)
			ctx := context.Background()
			base, a := reviewQuotaBase(), reviewQuotaAdmission(1)
			base.Policies = base.Policies[:1]
			base.Policies[0].BudgetUSD = "1"
			if media {
				base.Policies[0].TPM = 0
				base.Rates[0] = config.QuotaRate{ProviderID: a.ProviderID, Model: a.UpstreamModel, Connection: a.Connection, Unit: "image", Variant: "standard_1024x1024", UnitUSD: "0.01", Revision: "review_media"}
				a.InputTokens, a.OutputTokens, a.UnitCount = 0, 0, 2000000
				a.Unit, a.Variant = "image", "standard_1024x1024"
			}
			if _, err := db.ReserveQuota(ctx, base, a); err != nil {
				t.Fatal(err)
			}
			if err := db.SettleQuota(ctx, a.ID, nil, nil, false, false); err != nil {
				t.Fatal(err)
			}
			if err := db.RecordQuotaProviderReceipt(ctx, a.ID, "req_observed"); err != nil {
				t.Fatal(err)
			}
			statement := financeAuthorStatement("review_statement", a.ID, "req_observed")
			statement.Lines[0].AmountUSD = "0.000000123456"
			if _, err := db.ImportQuotaBilling(ctx, statement, 0, "review"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ReconcileQuotaCharge(ctx, store.QuotaChargeReconcileInput{ID: "review_charge", ImportID: statement.ID, LineID: statement.Lines[0].ID, SourceSHA256: statement.SourceSHA256, Version: 1, Confirmation: "ATTEST_PROVIDER_CHARGE_USD_ONLY"}, "review"); err != nil {
				t.Fatal(err)
			}
			input, output, count := int64(3), int64(2), int64(1000000)
			var measured *int64
			if media {
				input, output, measured = 0, 0, &count
			}
			generic := store.UsageEvent{At: time.Now().UTC(), KeyID: a.KeyID, Team: a.TeamID, Operation: "chat", Model: a.Model, Provider: a.ProviderID, Status: 200, InputTokens: &input, OutputTokens: &output}
			if err := db.BeginDurableUsage(ctx, a.ID, generic, nil); err != nil {
				t.Fatal(err)
			}
			if err := db.FinalizeDurableUsage(ctx, a.ID, generic, nil, false); err != nil {
				t.Fatal(err)
			}
			proofConn := reviewQuotaConnection(t, url)
			var genericFP string
			if err := proofConn.QueryRow(ctx, `SELECT final_fingerprint FROM gateway_durable_usage WHERE internal_event_id=$1`, a.ID).Scan(&genericFP); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ReconcileQuotaReservation(ctx, store.QuotaReconcileInput{ID: "generic_recover", ReservationID: a.ID, MeasurementFingerprint: genericFP, Version: 2}, "review"); !errors.Is(err, store.ErrQuotaFinanceProof) {
				t.Fatalf("generic completed receipt released quota: %v", err)
			}
			if err := db.RecordQuotaMeasurement(ctx, a.ID, &input, &output, a.Unit, measured); err != nil {
				t.Fatal(err)
			}
			_, fp, err := db.QuotaMeasurement(ctx, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.ReconcileQuotaReservation(ctx, store.QuotaReconcileInput{ID: "review_recover", ReservationID: a.ID, MeasurementFingerprint: fp, Version: 2}, "review"); err != nil {
				t.Fatal(err)
			}
			rows, err := db.QuotaLedger(ctx, 10, 0)
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			if rows[0].ActualUSD == nil || *rows[0].ActualUSD != statement.Lines[0].AmountUSD {
				t.Errorf("ledger lost billed committed amount: %+v", rows[0])
			}
			if media && (rows[0].ActualMeasurement == nil || *rows[0].ActualMeasurement != count) {
				t.Errorf("recovered physical measurement lost: %+v", rows[0])
			}
			if media {
				err = db.SettleQuotaUnits(ctx, a.ID, a.Unit, &count, true, false)
			} else {
				err = db.SettleQuota(ctx, a.ID, &input, &output, true, false)
			}
			if err != nil {
				t.Errorf("same proven measurement is not idempotent: %v", err)
			}
			conn := reviewQuotaConnection(t, url)
			if got := reviewQuotaUsed(t, conn, "key", "day"); got != 123456 {
				t.Fatalf("billed debit changed twice: %d", got)
			}
			correction := statement
			correction.ID, correction.SourceSHA256 = "review_correction", strings.Repeat("b", 64)
			correction.Lines = append([]config.QuotaBillingLine(nil), statement.Lines...)
			correction.Lines[0].ID, correction.Lines[0].Kind, correction.Lines[0].AmountUSD = "adjustment", "adjustment", "0"
			if _, err := db.ImportQuotaBilling(ctx, correction, 3, "review"); err != nil {
				t.Fatal(err)
			}
			report, err := db.QuotaFinanceReport(ctx, correction.ID, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			lines := report["lines"].([]map[string]any)
			wantEstimate := "0.000005"
			if media {
				wantEstimate = "0.01"
			}
			if len(lines) != 1 || lines[0]["estimated_usd"] != wantEstimate {
				t.Fatalf("provider actual relabelled as measured estimate: %+v", lines)
			}
		})
	}
}

func TestQuotaFinanceReviewGlobalReadScopedDenialAndVersionGatesPostgres(t *testing.T) {
	f := newRotationFixture(t)
	for _, flag := range []string{"quota_management", "quota_finance", "granular_rbac"} {
		f.server.base.Features[flag] = true
	}
	f.server.config.Store(f.server.base)
	reads := []string{"report", "retention", "archive", "evidence?reservation_id=" + strings.Repeat("a", 32)}
	writes := []string{"imports", "import-native", "reconcile", "reconcile-charge", "retention"}
	for i, role := range []string{"viewer", "operator", "team_viewer"} {
		var teams []string
		if role == "team_viewer" {
			teams = []string{"platform"}
		}
		user, err := f.db.CreateConsoleUser(context.Background(), "Finance reviewer "+role, role, teams, []byte(strings.Repeat(fmt.Sprint(i+1), 32)), "review", "review_"+role)
		if err != nil {
			t.Fatal(err)
		}
		cookie := adminCookie + "=" + f.server.signSession(fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), user.ID, "finance_csrf"), f.server.base)
		for _, path := range reads {
			got := adminGet(f.server, "/api/v1/admin/quota-finance/"+path, cookie)
			want := 200
			if strings.HasPrefix(path, "evidence") {
				want = 422
			}
			if role == "team_viewer" {
				want = 403
			}
			if got.Code != want {
				t.Errorf("%s GET %s=%d expected %d: %s", role, path, got.Code, want, got.Body.String())
			}
			if got.Code == 200 && !strings.Contains(got.Header().Get("Cache-Control"), "no-store") {
				t.Error("finance read cached")
			}
		}
		for _, path := range writes {
			got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-finance/"+path, cookie, "finance_csrf", `{}`)
			if got.Code != 403 {
				t.Errorf("%s mutated %s with valid CSRF: %d", role, path, got.Code)
			}
		}
	}
	for _, path := range []string{"imports", "import-native", "reconcile", "reconcile-charge"} {
		for _, body := range []string{`{}`, `{"version":null}`, `{"version":-1}`, `{"version":0,"version":1}`} {
			got := adminProviderRequest(f.server, "POST", "/api/v1/admin/quota-finance/"+path, f.cookie, f.csrf, body)
			if got.Code != 400 {
				t.Errorf("%s accepted missing/null/ambiguous version: %d", path, got.Code)
			}
		}
	}
}

func TestQuotaFinanceReviewNativeRevisedExportCannotDoubleCountPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	first := financeAuthorStatement("native_first", "", "")
	first.Source = "openai_costs"
	first.Lines[0].ID = "aggregate_v1"
	if _, err := db.ImportQuotaBilling(ctx, first, 0, "review"); err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID = "native_revised"
	second.SourceSHA256 = strings.Repeat("b", 64)
	second.Lines = append([]config.QuotaBillingLine(nil), first.Lines...)
	second.Lines[0].ID = "aggregate_revised"
	second.Lines[0].AmountUSD = "0.000011"
	if _, err := db.ImportQuotaBilling(ctx, second, 1, "review"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("revised overlapping native aggregate double-counted: %v", err)
	}
	// A non-overlapping continuation remains importable.
	second.PeriodStart, second.PeriodEnd = first.PeriodEnd, first.PeriodEnd.Add(first.PeriodEnd.Sub(first.PeriodStart))
	if _, err := db.ImportQuotaBilling(ctx, second, 1, "review"); err != nil {
		t.Fatalf("nonoverlapping continuation: %v", err)
	}
}

func TestQuotaFinanceReviewProviderIdentityIsResponseOnlyPostgres(t *testing.T) {
	// The receipt is what this test reads: its write must not miss the
	// relay path's one-second cap because the gate runs its PostgreSQL parts
	// at once (a clean-Linux run lost the twelfth receipt that way).
	previous := quotaProviderReceiptTimeout
	quotaProviderReceiptTimeout = 30 * time.Second
	t.Cleanup(func() { quotaProviderReceiptTimeout = previous })
	f := newRotationFixture(t)
	f.server.base.Features["quota_finance"] = true
	f.server.config.Store(f.server.base)
	ctx := context.Background()
	base := reviewQuotaBase()
	for i := range base.Policies {
		base.Policies[i].TPM = 1000
		base.Policies[i].BudgetUSD = "1"
	}
	// The fixture's server already committed its own quota base, so this
	// test's base is adopted first, as an operator would after a change.
	cat, err := f.db.QuotaCatalog(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.AdoptQuotaBase(ctx, base, cat.Version, cat.BaseFingerprint, "review-adopt"); err != nil {
		t.Fatal(err)
	}
	for i, profile := range []string{"chat", "messages", "generate_content", "video"} {
		a := reviewQuotaAdmission(i + 1)
		reservation, err := f.db.ReserveQuota(ctx, base, a)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/", nil)
		r.Header.Set("X-Request-Id", "client_spoof")
		r.Header.Set("Request-Id", "client_spoof")
		r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{quota: &quotaRequest{reservation: reservation}}))
		response := &http.Response{Header: make(http.Header)}
		f.server.observeQuotaProviderReceipt(r, response, profile)
		evidence, err := f.db.QuotaFinanceEvidence(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := evidence["provider_request_id"]; ok {
			t.Fatal("client correlation ID became provider proof")
		}
		response.Header["X-Request-Id"] = []string{"req_one", "req_two"}
		response.Header["Request-Id"] = []string{"req_one", "req_two"}
		f.server.observeQuotaProviderReceipt(r, response, profile)
		evidence, err = f.db.QuotaFinanceEvidence(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := evidence["provider_request_id"]; ok {
			t.Fatal("ambiguous native headers became billing proof")
		}
		response.Header.Set("X-Request-Id", "req_response")
		response.Header.Set("Request-Id", "req_anthropic")
		f.server.observeQuotaProviderReceipt(r, response, profile)
		evidence, err = f.db.QuotaFinanceEvidence(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"chat": "req_response", "messages": "req_anthropic", "video": "req_response"}[profile]
		if want == "" {
			if _, ok := evidence["provider_request_id"]; ok {
				t.Fatal("unsupported protocol invented native proof")
			}
		} else if evidence["provider_request_id"] != want {
			t.Fatalf("native header lost: %+v", evidence)
		}
	}
}
