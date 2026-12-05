package store

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"math"
	"strings"
	"testing"
	"time"
)

func TestQuotaScopeProviderHistoryProofAndBound(t *testing.T) {
	fixture := quotaScopeLedger{lifetimeLedger: lifetimeLedger{calendarLedger: calendarHistoryFixture()}, ProviderID: "provider"}
	if _, _, err := quotaScopeHistoryMoney(fixture, nil); err != nil {
		t.Fatal("valid legacy proof rejected", err)
	}
	bad := fixture
	bad.ProviderID = "other_provider"
	if _, _, err := quotaScopeHistoryMoney(bad, nil); err == nil {
		t.Fatal("historical provider inferred from mismatched rate")
	}
	bad = fixture
	bad.LifetimeCaptured = json.RawMessage(`null`)
	if _, _, err := quotaScopeHistoryMoney(bad, nil); err == nil {
		t.Fatal("null modern marker escaped shape proof")
	}
	charges := []quotaCharge{}
	now := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	for _, subject := range []string{"key", "team", "model", "user", "project", "organization", "end_user"} {
		id := strings.Repeat("a", 64)
		if subject == "model" {
			id = strings.Repeat("\x01", 128)
		}
		if subject == "end_user" {
			id += "/" + strings.Repeat("<", 128)
		}
		for _, dim := range append([]string{"tokens", "tokens_day"}, config.MoneyQuotaBudgetPeriods()...) {
			w, _ := quotaWindow(now, dim)
			charges = append(charges, quotaCharge{Subject: subject, SubjectID: id, Dimension: dim, Window: w, Reserved: math.MaxInt64})
		}
	}
	for _, scope := range []struct{ s, id string }{{"global", "gateway"}, {"provider", strings.Repeat("p", 64)}} {
		for _, dim := range config.MoneyQuotaBudgetPeriods() {
			w, _ := quotaWindow(now, dim)
			charges = append(charges, quotaCharge{Subject: scope.s, SubjectID: scope.id, Dimension: dim, Window: w, Reserved: math.MaxInt64})
		}
	}
	raw, err := json.Marshal(charges)
	if err != nil || len(charges) != quotarepo.MaxCharges || len(raw) > 32768 {
		t.Fatalf("68 reachables exceed bytebound:%d", len(raw))
	}
	t.Logf("max68 Go JSON bytes=%d", len(raw))
}
