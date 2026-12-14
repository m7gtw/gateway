package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSafeParameterCatalogUsesExistingVisibilityAndCaptureBoundary(t *testing.T) {
	s, cookie := adminFixture(t)
	s.base.Features["boot_settings_view"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	get := func() map[string]json.RawMessage {
		t.Helper()
		r := adminGet(s, "/api/v1/admin/config", cookie)
		if r.Code != 200 {
			t.Fatal(r.Code)
		}
		var v struct {
			Infrastructure map[string]json.RawMessage `json:"infrastructure"`
		}
		if json.Unmarshal(r.Body.Bytes(), &v) != nil {
			t.Fatal("invalid config response")
		}
		return v.Infrastructure
	}
	got := get()
	expected, _ := json.Marshal(config.ParameterDefinitions())
	if string(got["parameter_catalog"]) != string(expected) {
		t.Fatal("catalog not sourced from the typed registry")
	}
	for _, forbidden := range []string{"GATEWAY_HTTP_READ_TIMEOUT", "GATEWAY_DRAIN_DELAY", "GATEWAY_SHUTDOWN_TIMEOUT", "http://", "https://"} {
		if strings.Contains(string(got["parameter_catalog"]), forbidden) {
			t.Fatal("private selector/URL disclosed")
		}
	}
	var rows []config.BootSetting
	if json.Unmarshal(got["settings"], &rows) != nil {
		t.Fatal("missing captured rows")
	}
	for _, row := range rows {
		if row.Value != nil || row.Source != nil {
			t.Fatal("definitions invented a factory observation")
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = false })
	if _, present := get()["parameter_catalog"]; present {
		t.Fatal("catalog bypassed existing visibility flag")
	}
	if r := adminGet(s, "/api/v1/admin/config", ""); r.Code != 401 {
		t.Fatal("catalog bypassed authorization")
	}
}

func TestParameterRegistryCapturedPoliciesSurviveTwoReplicaPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	t.Setenv("PARAMETER_REGISTRY_DB", dsn)
	server, err := (config.ServerConfig{ReadTimeout: "30s", ReadHeaderTimeout: "5s", IdleTimeout: "1m"}).Capture(func(k string) string {
		if k == "GATEWAY_HTTP_READ_TIMEOUT" {
			return "30s"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := (config.LifecycleConfig{DrainDelay: "0s", ShutdownTimeout: "2m10s"}).Capture(func(name string) string {
		if name == "GATEWAY_SHUTDOWN_TIMEOUT" {
			return "130s"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	// Validation normalizes trusted_proxies to its canonical list, as a
	// validated YAML boot already has it; nil and empty both trust no peer.
	if server.TrustedProxies, err = config.NormalizeSourceCIDRs(server.TrustedProxies); err != nil {
		t.Fatal(err)
	}
	first, cookie := adminFixture(t)
	second, secondCookie := adminFixture(t)
	for _, s := range []*Server{first, second} {
		s.base.Storage.DatabaseURLEnv = "PARAMETER_REGISTRY_DB"
		s.base.Features["boot_settings_view"], s.base.Features["feature_management"] = true, true
		s.base.Server, s.base.Lifecycle = server, lifecycle
		s.SetStore(db, 0)
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
	}
	read := func(s *Server, cookie string, visible bool) {
		t.Helper()
		res := adminGet(s, "/api/v1/admin/config", cookie)
		if res.Code != 200 {
			t.Fatal(res.Code)
		}
		var body struct {
			Infrastructure map[string]json.RawMessage `json:"infrastructure"`
		}
		if json.Unmarshal(res.Body.Bytes(), &body) != nil {
			t.Fatal("invalid config response")
		}
		raw, present := body.Infrastructure["parameter_catalog"]
		if present != visible {
			t.Fatal("catalog visibility mismatch")
		}
		if visible {
			want, _ := json.Marshal(config.ParameterDefinitions())
			if string(raw) != string(want) {
				t.Fatal("catalog changed after refresh")
			}
			for key, want := range map[string][]config.BootSetting{"settings": server.SettingsForCatalog(1), "lifecycle_settings": lifecycle.Settings()} {
				var rows []config.BootSetting
				if json.Unmarshal(body.Infrastructure[key], &rows) != nil || !reflect.DeepEqual(rows, want) {
					t.Fatal("captured value/source changed")
				}
			}
		}
		if !reflect.DeepEqual(s.config.Load().Server, server) || !reflect.DeepEqual(s.config.Load().Lifecycle, lifecycle) {
			t.Fatal("refresh rewrote consumed boot snapshots")
		}
	}
	read(first, cookie, true)
	read(second, secondCookie, true)
	// Refresh never rereads process overrides after the owned startup capture.
	t.Setenv("GATEWAY_HTTP_READ_TIMEOUT", "PRIVATE_LATE_ENV_CANARY")
	t.Setenv("GATEWAY_SHUTDOWN_TIMEOUT", "PRIVATE_LATE_ENV_CANARY")
	csrf := strings.Split(cookie, ".")[1]
	for _, visible := range []bool{false, true} {
		raw, _ := json.Marshal(map[string]any{"version": first.version.Load(), "enabled": visible})
		res := adminProviderRequest(first, "PUT", "/api/v1/admin/features/boot_settings_view", cookie, csrf, string(raw))
		if res.Code != 200 {
			t.Fatal("versioned visibility mutation failed")
		}
		if err := second.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
		read(first, cookie, visible)
		read(second, secondCookie, visible)
	}
}

func TestParameterCatalogNegotiationPreservesDefaultAndAuthorization(t *testing.T) {
	s, cookie := adminFixture(t)
	s.base.Features["boot_settings_view"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	read := func(query string) (int, json.RawMessage) {
		t.Helper()
		res := adminGet(s, "/api/v1/admin/config"+query, cookie)
		var body struct {
			Infrastructure map[string]json.RawMessage `json:"infrastructure"`
		}
		if res.Code == 200 && json.Unmarshal(res.Body.Bytes(), &body) != nil {
			t.Fatal("invalid response")
		}
		return res.Code, body.Infrastructure["parameter_catalog"]
	}
	v1, _ := json.Marshal(config.ParameterDefinitions())
	v2, _ := json.Marshal(config.ParameterDefinitionsV2())
	v3, _ := json.Marshal(config.ParameterDefinitionsV3())
	v4, _ := json.Marshal(config.ParameterDefinitionsV4())
	v5, _ := json.Marshal(config.ParameterDefinitionsV5())
	v6, _ := json.Marshal(config.ParameterDefinitionsV6())
	v7, _ := json.Marshal(config.ParameterDefinitionsV7())
	v8, _ := json.Marshal(config.ParameterDefinitionsV8())
	v9, _ := json.Marshal(config.ParameterDefinitionsV9())
	v10, _ := json.Marshal(config.ParameterDefinitionsV10())
	v11, _ := json.Marshal(config.ParameterDefinitionsV11())
	v12, _ := json.Marshal(config.ParameterDefinitionsV12())
	v13, _ := json.Marshal(config.ParameterDefinitionsV13())
	for _, q := range []string{"", "?parameter_catalog_version=1", "?unrelated=%zz", "?other=2&parameter_catalog_version=1"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v1) {
			t.Fatal("legacy catalog/query changed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=2", "?%70arameter_catalog_version=%32", "?other=%zz&parameter_catalog_version=2"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v2) {
			t.Fatal("V2 optin failed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=3", "?%70arameter_catalog_version=%33"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v3) {
			t.Fatal("V3 opt-in failed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=4", "?%70arameter_catalog_version=%34"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v4) {
			t.Fatal("V4 opt-in failed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=5", "?%70arameter_catalog_version=%35"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v5) {
			t.Fatal("V5 opt-in failed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=6", "?%70arameter_catalog_version=%36"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v6) {
			t.Fatal("V6 opt-in failed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=7", "?%70arameter_catalog_version=%37"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v7) {
			t.Fatal("V7 opt-in failed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=8", "?%70arameter_catalog_version=%38"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v8) {
			t.Fatal("V8 opt-in failed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=9", "?%70arameter_catalog_version=%39"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v9) {
			t.Fatal("V9 opt-in failed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=10", "?%70arameter_catalog_version=%31%30"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v10) {
			t.Fatal("V10 opt-in failed")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=11", "?%70arameter_catalog_version=%31%31"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v11) {
			t.Fatal("V11 opt-in")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=12", "?%70arameter_catalog_version=%31%32"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v12) {
			t.Fatal("V12 opt-in")
		}
	}
	for _, q := range []string{"?parameter_catalog_version=13", "?%70arameter_catalog_version=%31%33"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v13) {
			t.Fatal("V13 opt-in")
		}
	}
	v14, _ := json.Marshal(config.ParameterDefinitionsV14())
	for _, q := range []string{"?parameter_catalog_version=14", "?%70arameter_catalog_version=%31%34"} {
		status, raw := read(q)
		if status != 200 || string(raw) != string(v14) {
			t.Fatal("V14 opt-in")
		}
	}
	for _, q := range []string{"?parameter_catalog_version", "?parameter_catalog_version=", "?parameter_catalog_version=28", "?parameter_catalog_version=27&parameter_catalog_version=27", "?parameter_catalog_version=26&parameter_catalog_version=26", "?parameter_catalog_version=25&parameter_catalog_version=25", "?parameter_catalog_version=16&parameter_catalog_version=16", "?parameter_catalog_version=15&parameter_catalog_version=15", "?parameter_catalog_version=14&parameter_catalog_version=14", "?parameter_catalog_version=13&parameter_catalog_version=13", "?parameter_catalog_version=11&parameter_catalog_version=11", "?parameter_catalog_version=10&parameter_catalog_version=10", "?parameter_catalog_version=9&parameter_catalog_version=9", "?parameter_catalog_version=8&parameter_catalog_version=8", "?parameter_catalog_version=7&parameter_catalog_version=7", "?parameter_catalog_version=6&parameter_catalog_version=6", "?parameter_catalog_version=2.0", "?parameter_catalog_version=%zz", "?parameter_catalog_version=2;bad=1", "?parameter_catalog_version=1&parameter_catalog_version=2", "?%70arameter_catalog_version=2&parameter_catalog_version=2", "?parameter_catalog_version=5&parameter_catalog_version=5", "?%70arameter_catalog_version=5&parameter_catalog_version=4", "?parameter_catalog_version=4&parameter_catalog_version=4", "?%70arameter_catalog_version=4&parameter_catalog_version=3", "?parameter_catalog_version=3&parameter_catalog_version=3", "?%70arameter_catalog_version=3&parameter_catalog_version=2", "?parameter_catalog_version=PRIVATE_CANARY"} {
		res := adminGet(s, "/api/v1/admin/config"+q, cookie)
		if res.Code != 400 || strings.Contains(res.Body.String(), "PRIVATE_CANARY") || strings.Contains(res.Body.String(), "infrastructure") {
			t.Fatal("invalid negotiation accepted/disclosed")
		}
	}
	if res := adminGet(s, "/api/v1/admin/config?parameter_catalog_version=bad", ""); res.Code != 401 {
		t.Fatal("query evaluated before authentication")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = false })
	for _, query := range []string{"?parameter_catalog_version=2", "?parameter_catalog_version=3", "?parameter_catalog_version=4", "?parameter_catalog_version=5", "?parameter_catalog_version=6", "?parameter_catalog_version=7", "?parameter_catalog_version=8", "?parameter_catalog_version=9", "?parameter_catalog_version=10", "?parameter_catalog_version=11", "?parameter_catalog_version=12", "?parameter_catalog_version=13", "?parameter_catalog_version=14", "?parameter_catalog_version=15", "?parameter_catalog_version=16"} {
		status, raw := read(query)
		if status != 200 || len(raw) != 0 {
			t.Fatal("negotiation bypassed visibility")
		}
	}
}
