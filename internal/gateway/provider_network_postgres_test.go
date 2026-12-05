package gateway

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Root runs this once in the shared PostgreSQL cohort. A real protected
// reservation and durable receipt must not become a sent/charged attempt.
func TestProviderNetworkNotSentFinancialPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	var sends atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sends.Add(1); io.WriteString(w, `{"choices":[]}`) }))
	defer origin.Close()
	s, _ := adminFixture(t)
	c := s.base
	c.Providers[0].ID = "network-origin"
	for i := range c.Models[0].Targets {
		c.Models[0].Targets[i].Provider = c.Providers[0].ID
	}
	c.Providers[0].BaseURL = origin.URL + "/v1"
	c.Providers[0].Network = &config.ProviderNetwork{}
	c.Models[0].Capabilities = []string{"chat"}
	for _, flag := range []string{"budget_limits", "tpm_limits", "durable_usage", "circuit_breaker", "request_attempts"} {
		c.Features[flag] = true
	}
	c.Features["provider_network"] = false
	c.Storage.DatabaseURLEnv = "TEST_NETWORK_DATABASE_URL"
	t.Setenv("TEST_NETWORK_DATABASE_URL", url)
	c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "network_budget", Subject: "team", SubjectID: "platform", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: c.Providers[0].ID, Model: "upstream-model", Connection: config.QuotaConnection(c.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "network-v1"}}}
	if err := config.ValidateQuotaConfig(c.Quotas); err != nil {
		t.Fatal("invalid protected network fixture", err)
	}
	s.SetStore(db, 0)
	t.Cleanup(s.CloseIdleConnections)
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	observer := &providerNetworkUsageObserver{Handler: slog.NewJSONHandler(io.Discard, nil)}
	s.log = slog.New(observer)
	request := `{"model":"public","messages":[{"role":"user","content":"protected"}],"max_tokens":8}`
	var requestIDs []string
	check := func(label string) {
		t.Helper()
		got := call(s, "POST", "/v1/chat/completions", testToken, request)
		if got.Code != 503 || !strings.Contains(got.Body.String(), "provider_network_unavailable") || sends.Load() != 0 {
			t.Fatal(label, "was not a known-not-sent network refusal", got.Code, got.Body.String(), sends.Load())
		}
		if got.Header().Get("X-Gateway-Quota-Reservation") == "" {
			t.Fatal(label, "fixture did not reserve a real protected request")
		}
		requestIDs = append(requestIDs, got.Header().Get("X-Request-Id"))
	}
	check("flag off")
	next, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	next.Features["provider_network"] = true
	s.controlMu.Lock()
	err = s.publishProviderNetworkSnapshot(next)
	s.controlMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// An intentionally broken trusted factory/capture cannot select the legacy
	// global client. No public configuration path can construct this state.
	next.Providers[0].Network = &config.ProviderNetwork{}
	check("missing capture")
	ledger, err := db.QuotaLedger(ctx, 10, 0)
	if err != nil || len(ledger) != 2 {
		t.Fatal("protected ledger proof absent", len(ledger), err)
	}
	conn := reviewQuotaConnection(t, url)
	for _, row := range ledger {
		// The ledger's public read contract projects SQL units to ReservedUSD;
		// its private admission-only ReservedUnits member is not populated.
		var units int64
		if err := conn.QueryRow(ctx, `SELECT reserved_units FROM gateway_quota_reservations WHERE id=$1`, row.ID).Scan(&units); err != nil {
			t.Fatal(err)
		}
		if row.State != "released" || row.ReservedTokens <= 0 || units <= 0 || row.ReservedUSD != config.QuotaUSD(units) || !row.BudgetApplied {
			t.Fatal("not-sent reservation was charged or left uncertain", row.State, row.ReservedTokens, row.ReservedUSD, units, row.BudgetApplied)
		}
	}
	var counterUsed int64
	if err = conn.QueryRow(ctx, `SELECT coalesce(sum(used),0)::bigint FROM gateway_quota_counters`).Scan(&counterUsed); err != nil || counterUsed != 0 {
		t.Fatal("not-sent request consumed quota", counterUsed, err)
	}
	for _, id := range requestIDs {
		var attempts *int
		var status int
		var receipt string
		if err = conn.QueryRow(ctx, `SELECT e.attempts,e.status,d.state FROM gateway_usage_events e JOIN gateway_durable_usage d ON d.internal_event_id=e.internal_event_id WHERE e.request_id=$1`, id).Scan(&attempts, &status, &receipt); err != nil || attempts != nil || status != 503 || receipt != "completed" {
			t.Fatal("durable event invented dispatch or ambiguity", attempts, status, receipt, err)
		}
	}
	observer.mu.Lock()
	observed := append([]*usageState(nil), observer.states...)
	observer.mu.Unlock()
	if len(observed) != 2 {
		t.Fatal("final request witnesses absent", len(observed))
	}
	for _, u := range observed {
		if u.durable == nil {
			t.Fatal("durable witness absent")
		}
		physicalAttempts, _, uncertain := u.durable.snapshot()
		if u.attempts != 0 || u.sends != 0 || physicalAttempts != 0 || uncertain {
			t.Fatal("known-not-sent dispatch recorded", u.attempts, u.sends, physicalAttempts, uncertain)
		}
	}
	s.breakers.mu.Lock()
	defer s.breakers.mu.Unlock()
	for _, entry := range s.breakers.entries {
		if entry.failures != 0 || !entry.openUntil.IsZero() || entry.probing {
			t.Fatal("network refusal changed provider circuit health")
		}
	}
}

// Test-only final request observation witnesses private dispatch counters while
// retaining the public SQL contract: zero attempts is NULL, not numeric zero.
type providerNetworkUsageObserver struct {
	slog.Handler
	mu     sync.Mutex
	states []*usageState
}

func (h *providerNetworkUsageObserver) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "request" {
		if u, ok := ctx.Value(usageContextKey{}).(*usageState); ok {
			h.mu.Lock()
			h.states = append(h.states, u)
			h.mu.Unlock()
		}
	}
	return h.Handler.Handle(ctx, r)
}
