package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// On PostgreSQL: GET /api/admin/requests/{id} carries the request's
// valuation and charge lines (no rates) for a session with analytics:read
// and usage_valuation, only inside the session's scope.
func TestRequestLookupCarriesItsValuationPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, chargeLineAnswer)
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	editLiveConfig(s, func(c *config.Config) {
		for _, flag := range []string{"usage_valuation", "manual_price_catalog", "inference_retries", "durable_usage", "attempt_charge_lines"} {
			c.Features[flag] = true
		}
		c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
		c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "10ms", MaxBackoff: "20ms"}
	})
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	chargeLineCall(t, s)
	now := time.Now()
	report, err := db.UsageValuations(context.Background(), store.Filter{From: now.Add(-time.Hour), To: now.Add(time.Hour)}, 0, 10)
	if err != nil || len(report.Items) != 1 {
		t.Fatal(err, len(report.Items))
	}
	id := report.Items[0].RequestID
	type lookup struct {
		RequestID string `json:"request_id"`
		Valuation *struct {
			State       string            `json:"state"`
			AmountUSD   *string           `json:"amount_usd"`
			ChargeLines []json.RawMessage `json:"charge_lines"`
		} `json:"valuation"`
	}
	read := func(cookie string) (int, lookup, string) {
		t.Helper()
		got := adminGet(s, "/api/admin/requests/"+id, cookie)
		var out lookup
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out, got.Body.String()
	}
	code, out, raw := read(admin)
	if code != 200 || out.RequestID != id || out.Valuation == nil || out.Valuation.State != "known" || out.Valuation.AmountUSD == nil || !strings.HasPrefix(*out.Valuation.AmountUSD, "1.0000") || len(out.Valuation.ChargeLines) != 2 {
		t.Fatal("admin lookup", code, raw)
	}
	if strings.Contains(raw, `"rate"`) {
		t.Fatal("rate disclosed", raw)
	}
	// Charge lines need their flag; the valuation does not.
	editLiveConfig(s, func(c *config.Config) { c.Features["attempt_charge_lines"] = false })
	if _, out, raw = read(admin); out.Valuation == nil || len(out.Valuation.ChargeLines) != 0 {
		t.Fatal("lines with the flag off", raw)
	}
	// Another team's viewer does not find the request at all.
	var team store.Team
	_ = json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Other team"}`).Body.Bytes(), &team)
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	if code, _, raw = read(viewer); code != 404 {
		t.Fatal("other team's request", code, raw)
	}
	// Valuation off: the lookup reads as before, with no valuation member.
	editLiveConfig(s, func(c *config.Config) { c.Features["usage_valuation"] = false })
	if code, out, raw = read(admin); code != 200 || out.Valuation != nil || strings.Contains(raw, `"valuation"`) {
		t.Fatal("valuation with the flag off", raw)
	}
	// The store scopes the valuation by team in SQL as well.
	if _, err := db.RequestValuation(context.Background(), id, []string{team.ID}); err == nil {
		t.Fatal("scoped valuation read another team's request")
	}
}
