package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"testing"
)

func TestQuotaReconciliationThresholdUsesExistingSettlementBasisPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	q := authorQuotaBase()
	q.Policies = []config.QuotaPolicy{{ID: "reconcile_threshold", Subject: "team", SubjectID: "platform", BudgetUSD: "0.000025", BudgetPeriod: "day", SoftBudget: true, AlertThresholds: []int{80}}}
	a := authorQuotaAdmission()
	a.EnforceTPM = false
	a.InputTokens = 1
	a.OutputTokens = 1
	reservation, err := db.ReserveQuota(t.Context(), q, a)
	if err != nil || reservation == nil {
		t.Fatal("small protected reservation failed", err)
	}
	if err = db.SettleQuota(t.Context(), a.ID, nil, nil, false, false); err != nil {
		t.Fatal(err)
	}
	input, output := int64(20), int64(10)
	if err = db.RecordQuotaMeasurement(t.Context(), a.ID, &input, &output, "", nil); err != nil {
		t.Fatal(err)
	}
	_, fingerprint, err := db.QuotaMeasurement(t.Context(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	in := store.QuotaReconcileInput{ID: "threshold_reconcile", ReservationID: a.ID, MeasurementFingerprint: fingerprint, Version: 0}
	result, err := db.ReconcileQuotaReservation(t.Context(), in, "threshold-reconcile")
	if err != nil || result.State != "settled" {
		t.Fatal("proven reconciliation failed while crossing threshold", err)
	}
	alerts, err := db.QuotaAlerts(t.Context(), 100, 0)
	if err != nil || len(alerts) != 1 || alerts[0].Basis != "settlement" || alerts[0].CommittedUSD != "0.00003" {
		t.Fatal("reconciled threshold did not preserve existing basis/amount", err)
	}
	if duplicate, err := db.ReconcileQuotaReservation(t.Context(), in, "threshold-retry"); err != nil || !duplicate.Idempotent {
		t.Fatal("proven reconciliation retry not idempotent", err)
	}
	alerts, err = db.QuotaAlerts(t.Context(), 100, 0)
	if err != nil || len(alerts) != 1 {
		t.Fatal("reconciliation retry duplicated alert", err)
	}
}
func TestEndUserBudgetThresholdsIsolateCountersAndDeduplicatePostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	q := authorQuotaBase()
	q.Policies = []config.QuotaPolicy{{ID: "end_user_threshold", Subject: "end_user", SubjectID: "platform", BudgetUSD: "0.000025", BudgetPeriod: "day", SoftBudget: true, AlertThresholds: []int{80}}}
	for _, endUser := range []string{"alice", "alice", "bob"} {
		a := authorQuotaAdmission()
		a.EnforceTPM = false
		a.InputTokens = 10
		a.OutputTokens = 10
		a.EndUser = endUser
		if r, err := db.ReserveQuota(t.Context(), q, a); err != nil || r == nil {
			t.Fatal("end-user reservation failed", err)
		}
	}
	foreign := authorQuotaAdmission()
	foreign.EnforceTPM = false
	foreign.TeamID = "platform_other"
	foreign.EndUser = "alice"
	if _, err := db.ReserveQuota(t.Context(), q, foreign); err != nil {
		t.Fatal("unrelated team request was charged", err)
	}
	alerts, err := db.QuotaAlerts(t.Context(), 100, 0)
	if err != nil || len(alerts) != 2 {
		t.Fatal("per-end-user thresholds missing or duplicated", len(alerts), err)
	}
	found := map[string]bool{}
	for _, alert := range alerts {
		if alert.Subject != "end_user" || alert.Basis != "reservation" || alert.Threshold != 80 || found[alert.SubjectID] {
			t.Fatal("alert lost exact end-user counter identity")
		}
		found[alert.SubjectID] = true
	}
	if !found["platform/alice"] || !found["platform/bob"] {
		t.Fatal("threshold crossed team/end-user boundary")
	}
}
