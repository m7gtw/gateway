package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The quota settings travel the admin API: the catalog shows the effective
// values and their source; a write replaces the YAML base's, out-of-bound
// values are refused, and a revert returns to YAML.
func TestQuotaSettingsAdminAPIWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	f.server.base.Features["quota_management"] = true
	f.server.config.Store(f.server.base)
	type catalog struct {
		Version  int64                `json:"version"`
		Base     string               `json:"base_fingerprint"`
		Settings config.QuotaSettings `json:"settings"`
		Source   string               `json:"settings_source"`
	}
	read := func() catalog {
		t.Helper()
		view := adminGet(f.server, "/api/v1/admin/quota-policies", f.cookie)
		var c catalog
		if view.Code != 200 || json.Unmarshal(view.Body.Bytes(), &c) != nil {
			t.Fatalf("catalog: %d %s", view.Code, view.Body.String())
		}
		requireQuotaSettingsFields(t, view.Body.Bytes())
		return c
	}
	c := read()
	if c.Source != "yaml" || c.Settings != (config.QuotaSettings{}).Effective() {
		t.Fatalf("defaults %+v from %s", c.Settings, c.Source)
	}
	put := func(settings string) *httptest.ResponseRecorder {
		return adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-settings", f.cookie, f.csrf, fmt.Sprintf(`{"version":%d,"base_fingerprint":%q,"settings":%s}`, c.Version, c.Base, settings))
	}
	for _, bad := range []string{`{"max_tools":5000}`, `{"max_input_tokens":-1}`, `{"overrun_alert_tolerance_percent":1001}`, `{"overrun_alert_dedupe_seconds":86401}`, `{"max_items":"9"}`, `{"unknown":1}`} {
		if got := put(bad); got.Code != 422 && got.Code != 400 {
			t.Errorf("%s: %d", bad, got.Code)
		}
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-settings", f.cookie, f.csrf, fmt.Sprintf(`{"version":%d,"base_fingerprint":%q}`, c.Version, c.Base)); got.Code != 400 {
		t.Fatalf("missing settings: %d", got.Code)
	}
	if got := put(`{"max_tools":1,"overrun_alert_tolerance_percent":10}`); got.Code != 200 {
		t.Fatalf("write: %d %s", got.Code, got.Body.String())
	} else {
		requireQuotaSettingsFields(t, got.Body.Bytes())
	}
	c = read()
	if c.Source != "console" || c.Settings.MaxTools != 1 || c.Settings.OverrunAlertTolerancePercent != 10 || c.Settings.MaxItems != config.DefaultQuotaMaxItems {
		t.Fatalf("after write %+v from %s", c.Settings, c.Source)
	}
	if got := put(`{"max_tools":2}`); got.Code != 200 {
		t.Fatalf("second write: %d", got.Code)
	}
	if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-settings", f.cookie, f.csrf, fmt.Sprintf(`{"version":%d,"base_fingerprint":%q,"settings":{}}`, c.Version, c.Base)); got.Code != 409 {
		t.Fatalf("stale version: %d", got.Code)
	}
	c = read()
	if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/quota-settings", f.cookie, f.csrf, fmt.Sprintf(`{"version":%d,"base_fingerprint":%q}`, c.Version, c.Base)); got.Code != 200 {
		t.Fatalf("revert: %d %s", got.Code, got.Body.String())
	}
	if c = read(); c.Source != "yaml" || c.Settings.MaxTools != config.DefaultQuotaMaxTools {
		t.Fatalf("after revert %+v from %s", c.Settings, c.Source)
	}
}

func requireQuotaSettingsFields(t *testing.T, body []byte) {
	t.Helper()
	var envelope struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"max_input_tokens", "max_output_tokens", "max_items", "max_tools", "max_content_parts", "overrun_alert_tolerance_percent", "overrun_alert_dedupe_seconds"} {
		if value, exists := envelope.Settings[name]; !exists || string(value) == "null" {
			t.Fatalf("effective response omitted %s", name)
		}
	}
}

func TestEffectiveQuotaSettingsIncludesZeroWithoutChangingConfigEncoding(t *testing.T) {
	raw, err := json.Marshal(map[string]any{"settings": effectiveQuotaSettingsResponse(config.QuotaSettings{})})
	if err != nil {
		t.Fatal(err)
	}
	requireQuotaSettingsFields(t, raw)
	var envelope struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"overrun_alert_tolerance_percent", "overrun_alert_dedupe_seconds"} {
		if string(envelope.Settings[name]) != "0" {
			t.Fatalf("default %s was not explicit zero: %s", name, envelope.Settings[name])
		}
	}
	stored, err := json.Marshal(config.QuotaSettings{})
	if err != nil || string(stored) != "{}" {
		t.Fatalf("stored configuration representation changed: %s %v", stored, err)
	}
}

// The reservation holds a protected request to the effective settings,
// from YAML or the console, before any provider call; each refusal names
// its limit.
func TestQuotaSettingsBoundRequestsWithPostgres(t *testing.T) {
	u := newDialectUpstream(t)
	db, url := isolatedPostgresStore(t)
	base := quotaMatrixBase(t, u, true)
	base.Settings = &config.QuotaSettings{MaxContentParts: 1}
	// The openai rate declares what its model writes at most.
	for i := range base.Rates {
		if base.Rates[i].ProviderID == "up-openai" {
			base.Rates[i].MaxOutputTokens = 200_000
		}
	}
	if err := config.ValidateQuotaConfig(base); err != nil {
		t.Fatal(err)
	}
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	ctx := context.Background()
	tool := `{"type":"function","function":{"name":"f%d","parameters":{"type":"object"}}}`
	twoTools := `{"model":"m","max_tokens":8,"tools":[` + fmt.Sprintf(tool, 1) + `,` + fmt.Sprintf(tool, 2) + `],"messages":[{"role":"user","content":"Hi"}]}`
	twoMessages := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"Hi"},{"role":"assistant","content":"Hello"},{"role":"user","content":"Hi"}]}`
	twoParts := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}]}`
	refused := func(name, body, reason string) {
		t.Helper()
		calls := u.count()
		got := sendIngress(s, "POST", "/v1/chat/completions", body)
		if got.Code != 422 || u.count() != calls || !strings.Contains(got.Body.String(), "reason: "+reason) {
			t.Fatalf("%s: %d %s", name, got.Code, got.Body.String())
		}
	}
	admitted := func(name, body string) {
		t.Helper()
		if got := sendIngress(s, "POST", "/v1/chat/completions", body); got.Code != 200 {
			t.Fatalf("%s: %d %s", name, got.Code, got.Body.String())
		}
	}
	// No fixed cap on the output limit. A request reserves the
	// limit it asks for (128,000 is what two coding agents send by
	// default), up to what its approved rate says the model writes and to
	// the setting; above either it is refused before the provider.
	limit := func(n int) string {
		return fmt.Sprintf(`{"model":"m","max_tokens":%d,"messages":[{"role":"user","content":"Hi"}]}`, n)
	}
	admitted("the limit two coding agents send by default", limit(128_000))
	admitted("the model's declared maximum", limit(200_000))
	refused("above the model's declared maximum", limit(200_001), "output_limit")
	// YAML base: one part per message.
	refused("two parts under YAML", twoParts, "content_part_limit")
	admitted("two tools under the default", twoTools)
	catalog, err := db.QuotaCatalog(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ReplaceQuotaSettings(ctx, base, config.QuotaSettings{MaxTools: 1, MaxItems: 2, MaxInputTokens: 20000, MaxOutputTokens: 64}, catalog.Version, catalog.BaseFingerprint, "settings"); err != nil {
		t.Fatal(err)
	}
	refused("two tools", twoTools, "tool_limit")
	refused("three messages", twoMessages, "item_limit")
	refused("output over the setting", limit(65), "output_limit")
	admitted("output at the setting", limit(64))
	refused("input over the ceiling", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"`+strings.Repeat("x", 20000)+`"}]}`, "input_limit")
	// The console's settings replace the YAML base's whole: parts default.
	admitted("two parts under the console's settings", twoParts)
	catalog, _ = db.QuotaCatalog(ctx, base)
	if _, err = db.RevertQuotaSettings(ctx, base, catalog.Version, catalog.BaseFingerprint, "revert"); err != nil {
		t.Fatal(err)
	}
	admitted("two tools after revert", twoTools)
	admitted("the default output setting after revert", limit(128_000))
	refused("two parts after revert", twoParts, "content_part_limit")
}

// The overrun alert honours the tolerance and the dedupe window in force at
// reservation: overruns within the tolerance are recorded on the ledger
// with no alert; with a window, one model's overruns fold into one event
// that counts every one.
func TestQuotaOverrunAlertToleranceAndDedupeWithPostgres(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings config.QuotaSettings
		events   int
		count    string
	}{
		{"within tolerance", config.QuotaSettings{OverrunAlertTolerancePercent: 1000}, 0, ""},
		{"folded by model", config.QuotaSettings{OverrunAlertDedupeSeconds: 3600}, 1, "3"},
		{"one per reservation", config.QuotaSettings{}, 3, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &dialectUpstream{}
			u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":100,"total_tokens":110}}`)
			}))
			t.Cleanup(u.srv.Close)
			db, url := isolatedPostgresStore(t)
			conn := reviewQuotaConnection(t, url)
			base := quotaMatrixBase(t, u, false)
			for i := range base.Rates {
				// 100 output tokens against a 50-token output limit: twice
				// the reservation in money, inside a 1000% tolerance.
				base.Rates[i].InputUSDPerMillion, base.Rates[i].OutputUSDPerMillion = "0.01", "1000"
			}
			settings := tc.settings
			base.Settings = &settings
			s := quotaServer(t, u, "chat", "openai", db, url, base)
			body := `{"model":"m","max_tokens":50,"messages":[{"role":"user","content":"Hi"}]}`
			for range 3 {
				if got := sendIngress(s, "POST", "/v1/chat/completions", body); got.Code != 200 {
					t.Fatal(got.Code, got.Body.String())
				}
			}
			rows, err := db.QuotaLedger(context.Background(), 5, 0)
			if err != nil || len(rows) != 3 {
				t.Fatal(rows, err)
			}
			for _, row := range rows {
				if row.State != "settled" || row.OverrunUSD == "" {
					t.Fatalf("ledger lost an overrun: %+v", row)
				}
			}
			var events int
			var count string
			_ = conn.QueryRow(context.Background(), `SELECT count(*), COALESCE(max(detail->>'count'),'') FROM gateway_alert_events WHERE event='quota_reservation_overrun'`).Scan(&events, &count)
			if events != tc.events || count != tc.count {
				t.Fatalf("%d events, count %q", events, count)
			}
			if tc.count != "" {
				// The folded event lists every reservation it counts.
				var ids string
				_ = conn.QueryRow(context.Background(), `SELECT detail->>'reservation_ids' FROM gateway_alert_events WHERE event='quota_reservation_overrun'`).Scan(&ids)
				if n := len(strings.Split(ids, ",")); n != 3 {
					t.Fatalf("reservation_ids %q lists %d", ids, n)
				}
			}
		})
	}
}

// A rate's image_floor "ceiling" reserves each image at the rate's ceiling
// alone, overriding the provider's documented tokens for its size.
func TestQuotaRateImageFloorOverrideWithPostgres(t *testing.T) {
	u := newDialectUpstream(t)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, true)
	for i := range base.Rates {
		base.Rates[i].ImageInputTokens, base.Rates[i].ImageFloor = 100, "ceiling"
	}
	if err := config.ValidateQuotaConfig(base); err != nil {
		t.Fatal(err)
	}
	a := quotaServer(t, u, "chat", "anthropic", db, url, base)
	inline := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"x"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + encodedImage(t, "png", 1000, 1000) + `"}}]}]}`
	want, _ := quotaProfile(a.base, &a.base.Models[0], "chat", []byte(inline))
	got := sendIngress(a, "POST", "/v1/chat/completions", inline)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var reserved int64
	if err := conn.QueryRow(context.Background(), `SELECT reserved_tokens FROM gateway_quota_reservations WHERE id=$1`, got.Header().Get("X-Gateway-Quota-Reservation")).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if reserved != want.InputTokens+100+want.OutputTokens {
		t.Fatalf("reserved %d, want the image at the 100-token ceiling", reserved)
	}
}

// Settings: zero takes the default, bounds hold, and the settings stay out
// of the approval fingerprint; image_floor needs a ceiling and one value.
func TestQuotaSettingsConfig(t *testing.T) {
	if got := (config.QuotaSettings{MaxTools: 7}).Effective(); got.MaxTools != 7 || got.MaxInputTokens != 2_000_000 || got.MaxItems != 1024 || got.MaxContentParts != 128 || got.OverrunAlertTolerancePercent != 0 {
		t.Fatalf("%+v", got)
	}
	base := config.QuotaConfig{}
	with := base
	with.Settings = &config.QuotaSettings{MaxTools: 7}
	if config.QuotaBaseFingerprint(base) != config.QuotaBaseFingerprint(with) {
		t.Fatal("settings changed the approval fingerprint")
	}
	if err := config.ValidateQuotaConfig(config.QuotaConfig{Settings: &config.QuotaSettings{MaxItems: config.QuotaMaxItemsBound + 1}}); err == nil {
		t.Fatal("max_items over its bound accepted")
	}
	rate := config.QuotaRate{ProviderID: "up-p", Model: "model-1", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "matrix_v1", ImageFloor: "ceiling"}
	q := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "p1", Subject: "key", SubjectID: "test", TPM: 10}}, Rates: []config.QuotaRate{rate}}
	if config.ValidateQuotaConfig(q) == nil {
		t.Fatal("image_floor without a ceiling accepted")
	}
	q.Rates[0].ImageInputTokens = 100
	if err := config.ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	q.Rates[0].ImageFloor = "none"
	if config.ValidateQuotaConfig(q) == nil {
		t.Fatal("unknown image_floor accepted")
	}
	if !errors.Is(&store.QuotaProfileLimit{Reason: "tool_limit"}, store.ErrQuotaProfile) {
		t.Fatal("a limit refusal is not a profile refusal")
	}
}
