package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// On the separate settlement path (without single_charge_settlement),
// a measurement the database could not write in time left the request's
// reservation "reserved", as if the call were still running, with nothing
// that would ever settle it: the request's receipt is finalized, so the
// expired-receipt sweep never sees it, and a release or a charge
// reconciliation only takes an unknown reservation. The call has ended and
// its usage is not proven, so the reservation must become unknown: held at
// its reserved amount, and open to an audited release or reconciliation.
func TestQuotaMeasurementWriteFailureLeavesTheReservationUnknownPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"upstream-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, _ := adminFixture(t)
	s.base.Providers[0].ID = "provider"
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.base.Models[0].Targets[0].Provider = "provider"
	s.base.Models[0].Targets[0].Model = "upstream-model"
	for _, flag := range []string{"budget_limits", "tpm_limits", "durable_usage"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_MEASUREMENT_FAILURE_DB"
	t.Setenv("TEST_MEASUREMENT_FAILURE_DB", url)
	s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_limit", Subject: "team", SubjectID: "platform", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "provider", Model: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "measure_v1"}}}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	s.databaseBounds.admission.Store(int64(400 * time.Millisecond))

	lock, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(ctx)
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `LOCK TABLE gateway_quota_measurements IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":8}`)
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	id := got.Header().Get("X-Gateway-Quota-Reservation")
	if got.Code != 200 || id == "" {
		t.Fatal(got.Code, got.Body.String())
	}
	var state string
	var reserved, actual *int64
	if err = lock.QueryRow(ctx, `SELECT state,reserved_units,actual_units FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&state, &reserved, &actual); err != nil {
		t.Fatal(err)
	}
	// Unknown holds the reserved amount; it is never charged at zero.
	if state != "unknown" || actual != nil {
		t.Fatalf("reservation %s actual=%v after its measurement failed, want unknown and held", state, actual)
	}
	var used int64
	if err = lock.QueryRow(ctx, `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE subject='team' AND subject_id='platform' AND dimension='day'`).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if reserved == nil || used != *reserved {
		t.Fatalf("budget holds %d, the reservation %v", used, reserved)
	}
}
