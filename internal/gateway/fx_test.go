package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

func TestFXParseRecordedECBFile(t *testing.T) {
	data, err := os.ReadFile("testdata/ecb-eurofxref-daily-2026-11-17.xml")
	if err != nil {
		t.Fatal(err)
	}
	rates, err := parseECBDaily(data)
	if err != nil {
		t.Fatal(err)
	}
	// USD 1.0989 per EUR: EUR per USD is 1/1.0989, JPY per USD 175.05/1.0989.
	if rates.RateDate != "2026-11-17" || rates.Source != "ecb" || rates.PerUSD["USD"] != "1" || rates.PerUSD["EUR"] != "0.91000091" || rates.PerUSD["JPY"] != "159.2956592957" {
		t.Fatalf("rates %s %v", rates.RateDate, rates.PerUSD)
	}
	for _, bad := range []string{`<Envelope><Cube><Cube time="2026-11-17"><Cube currency="JPY" rate="1"/></Cube></Cube></Envelope>`, `<Envelope><Cube><Cube time="x"><Cube currency="USD" rate="1"/></Cube></Cube></Envelope>`, `<Envelope><Cube><Cube time="2026-11-17"><Cube currency="USD" rate="-1"/></Cube></Cube></Envelope>`} {
		if _, err := parseECBDaily([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestFXDisplayRoundingAndStaleness(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	latest := &store.FXRates{Source: "ecb", RateDate: "2026-11-17", PerUSD: map[string]string{"EUR": "0.91000091", "JPY": "159.2956592956"}}
	d := resolveFXDisplay(&fxDisplay{Chosen: "EUR"}, latest, 96*time.Hour, now)
	if d.Status != "ok" || d.Currency != "EUR" || d.RateDate != "2026-11-17" {
		t.Fatalf("display %+v", d)
	}
	// Half to even at the minor unit: 0.5 cent rounds to even.
	if got := convertUSD("10", d); got != "9.10" {
		t.Fatalf("EUR %s", got)
	}
	if got := convertUSD("0.0000005", &fxDisplay{Status: "ok", Currency: "EUR", PerUSD: "10000"}); got != "0.00" {
		t.Fatalf("half even %s", got)
	}
	jpy := resolveFXDisplay(&fxDisplay{Chosen: "JPY"}, latest, 96*time.Hour, now)
	if got := convertUSD("1", jpy); got != "159" {
		t.Fatalf("JPY has no minor unit: %s", got)
	}
	if stale := resolveFXDisplay(&fxDisplay{Chosen: "EUR"}, latest, 96*time.Hour, now.Add(5*24*time.Hour)); stale.Status != "stale" || stale.Currency != "USD" || convertUSD("10", stale) != "" {
		t.Fatalf("stale %+v", stale)
	}
	if missing := resolveFXDisplay(&fxDisplay{Chosen: "BRL"}, latest, 96*time.Hour, now); missing.Status != "missing" || missing.Currency != "USD" {
		t.Fatalf("missing %+v", missing)
	}
	if none := resolveFXDisplay(&fxDisplay{Chosen: "EUR"}, nil, 96*time.Hour, now); none.Status != "missing" {
		t.Fatalf("no rates %+v", none)
	}
	columns, rows := withDisplayCost([]string{"model", "cost_usd"}, [][]any{{"m", "10"}, {"n", nil}}, d)
	if len(columns) != 3 || rows[0][2] != "9.10" || rows[1][2] != nil {
		t.Fatalf("rows %v %v", columns, rows)
	}
}

func TestFXRatesJobPreferencesAndBudgetPostgres(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	for _, flag := range []string{"fx_display", "quota_management", "usage_valuation"} {
		s.base.Features[flag] = true
	}
	s.config.Store(s.base)
	data, err := os.ReadFile("testdata/ecb-eurofxref-daily-2026-11-17.xml")
	if err != nil {
		t.Fatal(err)
	}
	ecb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(data) }))
	defer ecb.Close()
	s.fx.sourceURL, s.catalogClient = ecb.URL, ecb.Client()
	ctx := context.Background()
	s.refreshFXRates(ctx)
	s.refreshFXRates(ctx)
	stored, ok, err := f.db.LatestFXRates(ctx, "ecb")
	if err != nil || !ok || stored.RateDate != "2026-11-17" || stored.PerUSD["EUR"] != "0.91000091" {
		t.Fatalf("stored %+v %v %v", stored, ok, err)
	}
	// Today's rate, so the checks below do not depend on the wall clock.
	today := time.Now().UTC().Format("2006-01-02")
	s.fx.mu.Lock()
	s.fx.latest = &store.FXRates{Source: "ecb", RateDate: today, PerUSD: map[string]string{"EUR": "0.8", "USD": "1"}}
	s.fx.mu.Unlock()

	// The shared admin has no user: a personal preference is refused and
	// the gateway default applies.
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/fx/preference", f.cookie, f.csrf, `{"scope":"user","currency":"EUR"}`); got.Code != 422 {
		t.Fatalf("shared user scope %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/fx/preference", f.cookie, f.csrf, `{"scope":"user","currency":"XYZ"}`); got.Code != 422 {
		t.Fatalf("unknown currency %d", got.Code)
	}
	user, err := f.db.CreateConsoleUser(ctx, "FX reader", "viewer", nil, make([]byte, 32), "test", "fx-user")
	if err != nil {
		t.Fatal(err)
	}
	userCookie := adminCookie + "=" + s.signSession(fmt.Sprintf("%d.%s.%s", time.Now().Add(time.Hour).Unix(), user.ID, "fx-csrf"), s.base)
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/fx/preference", userCookie, "fx-csrf", `{"scope":"organization","organization_id":"org_default","currency":"EUR"}`); got.Code != 403 {
		t.Fatalf("viewer set an organization currency %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/fx/preference", userCookie, "fx-csrf", `{"scope":"user","currency":"EUR"}`); got.Code != 200 {
		t.Fatalf("own preference %d %s", got.Code, got.Body.String())
	}
	status := adminGet(s, "/api/v1/admin/fx", userCookie)
	if status.Code != 200 || !strings.Contains(status.Body.String(), `"currency":"EUR","status":"ok","per_usd":"0.8","rate_date":"`+today+`"`) || !strings.Contains(status.Body.String(), `"ledger_currency":"USD"`) {
		t.Fatalf("status %d %s", status.Code, status.Body.String())
	}
	valuation := adminGet(s, "/api/v1/admin/valuation", userCookie)
	if valuation.Code != 200 || !strings.Contains(valuation.Body.String(), `"display_currency":{"currency":"EUR","status":"ok"`) {
		t.Fatalf("valuation %d %s", valuation.Code, valuation.Body.String())
	}
	// Flag off: amounts stay in USD and the stored preference is ignored, not
	// removed; turned back on, it applies again.
	s.base.Features["fx_display"] = false
	if off := adminGet(s, "/api/v1/admin/valuation", userCookie); off.Code != 200 || strings.Contains(off.Body.String(), `"display_currency"`) {
		t.Fatalf("valuation with fx_display off %d %s", off.Code, off.Body.String())
	}
	s.base.Features["fx_display"] = true
	if again := adminGet(s, "/api/v1/admin/valuation", userCookie); !strings.Contains(again.Body.String(), `"display_currency":{"currency":"EUR","status":"ok"`) {
		t.Fatalf("preference not applied again %s", again.Body.String())
	}
	shared := adminGet(s, "/api/v1/admin/valuation", f.cookie)
	if !strings.Contains(shared.Body.String(), `"display_currency":{"currency":"USD","status":"usd"`) {
		t.Fatalf("gateway default %s", shared.Body.String())
	}

	// A budget entered in EUR is converted once and stored in USD with the rate.
	catalog := adminGet(s, "/api/v1/admin/quota-policies", f.cookie)
	var view store.QuotaCatalog
	if catalog.Code != 200 || json.Unmarshal(catalog.Body.Bytes(), &view) != nil {
		t.Fatalf("catalog %d %s", catalog.Code, catalog.Body.String())
	}
	body := func(extra string) string {
		return fmt.Sprintf(`{"version":%d,"base_fingerprint":%q,"policy":{"id":"fx_budget","subject":"key","subject_id":"test","budget_period":"month"%s},"budget_entered":{"amount":"80","currency":"EUR"}}`, view.Version, view.BaseFingerprint, extra)
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/quota-policies/fx_budget", f.cookie, f.csrf, body(`,"budget_usd":"1"`)); got.Code != 400 {
		t.Fatalf("both currencies %d %s", got.Code, got.Body.String())
	}
	// A case-folded spelling cannot shadow the converted budget.
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/quota-policies/fx_budget", f.cookie, f.csrf, body(`,"budget_uſd":"5000"`)); got.Code != 400 {
		t.Fatalf("folded budget_usd %d %s", got.Code, got.Body.String())
	}
	saved := adminProviderRequest(s, "PUT", "/api/v1/admin/quota-policies/fx_budget", f.cookie, f.csrf, body(""))
	if saved.Code != 200 || !strings.Contains(saved.Body.String(), `"budget_usd":"100"`) || !strings.Contains(saved.Body.String(), `"entered_currency":"EUR"`) || !strings.Contains(saved.Body.String(), `"rate_date":"`+today+`"`) {
		t.Fatalf("budget %d %s", saved.Code, saved.Body.String())
	}
	conversions := adminGet(s, "/api/v1/admin/fx/budget-conversions?policy_id=fx_budget", f.cookie)
	if conversions.Code != 200 || !strings.Contains(conversions.Body.String(), `"per_usd":"0.8"`) {
		t.Fatalf("conversions %d %s", conversions.Code, conversions.Body.String())
	}
	// A stale rate never converts: nothing is saved.
	s.fx.mu.Lock()
	s.fx.latest = &store.FXRates{Source: "ecb", RateDate: "2020-01-01", PerUSD: map[string]string{"EUR": "0.8"}}
	s.fx.mu.Unlock()
	catalog = adminGet(s, "/api/v1/admin/quota-policies", f.cookie)
	_ = json.Unmarshal(catalog.Body.Bytes(), &view)
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/quota-policies/fx_budget", f.cookie, f.csrf, body("")); got.Code != 409 || !strings.Contains(got.Body.String(), "fx_rate_unavailable") {
		t.Fatalf("stale conversion %d %s", got.Code, got.Body.String())
	}
	_ = big.NewRat
}
