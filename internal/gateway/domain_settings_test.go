package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDomainSettingsUnknownAndVisibility(t *testing.T) {
	s, cookie := adminFixture(t)
	defer s.CloseIdleConnections()
	c := s.config.Load()
	c.Features["boot_settings_view"] = true
	response := adminGet(s, "/api/v1/admin/config", cookie)
	var body struct {
		Infrastructure map[string]json.RawMessage `json:"infrastructure"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil {
		t.Fatal("metadata GET failed")
	}
	for _, key := range []string{"realtime_settings", "vector_settings", "integration_settings"} {
		if len(body.Infrastructure[key]) == 0 {
			t.Fatal("bounded projection missing")
		}
	}
	var realtime config.DomainPolicySettings
	if json.Unmarshal(body.Infrastructure["realtime_settings"], &realtime) != nil || realtime.Settings[0].Value != nil {
		t.Fatal("custom factory inferred decoded origin")
	}
	c.Features["boot_settings_view"] = false
	response = adminGet(s, "/api/v1/admin/config", cookie)
	if strings.Contains(response.Body.String(), "realtime_settings") || strings.Contains(response.Body.String(), "vector_settings") || strings.Contains(response.Body.String(), "integration_settings") {
		t.Fatal("disabled visibility leaked metadata")
	}
}

func TestDomainSettingsRealPostgresRefreshAndPrivateClone(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	loaded := poolLoadedFixture(t, 512)
	s, cookie := adminFixture(t)
	defer s.CloseIdleConnections()
	s.base.Realtime, s.base.VectorStores, s.base.SecretManager, s.base.LogDestinations = loaded.Realtime, loaded.VectorStores, loaded.SecretManager, loaded.LogDestinations
	s.base.Features["boot_settings_view"], s.base.Features["feature_management"] = true, true
	s.base.Storage.DatabaseURLEnv = "DOMAIN_METADATA_DB"
	t.Setenv("DOMAIN_METADATA_DB", dsn)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	read := func() map[string]json.RawMessage {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/v1/admin/config", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Cookie", cookie)
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var body struct {
			Infrastructure map[string]json.RawMessage `json:"infrastructure"`
		}
		if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&body) != nil {
			t.Fatal("actual HTTP metadata read failed")
		}
		out := map[string]json.RawMessage{}
		for _, key := range []string{"realtime_settings", "vector_settings", "integration_settings"} {
			out[key] = body.Infrastructure[key]
		}
		return out
	}
	before := read()
	var realtime config.DomainPolicySettings
	if json.Unmarshal(before["realtime_settings"], &realtime) != nil || realtime.Settings[0].Value == nil || *realtime.Settings[0].Source != "default" {
		t.Fatal("decoded default origin missing after initial refresh")
	}
	csrf := strings.Split(cookie, ".")[1]
	for _, method := range []string{"PUT", "DELETE"} {
		payload := fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load())
		if method == "DELETE" {
			payload = fmt.Sprintf(`{"version":%d}`, s.version.Load())
		}
		if got := adminProviderRequest(s, method, "/api/v1/admin/features/metrics_endpoint", cookie, csrf, payload); got.Code != 200 {
			t.Fatal("controlled unrelated mutation failed")
		}
		if !reflect.DeepEqual(before, read()) {
			t.Fatal("refresh dropped fixed private policy origins")
		}
	}
	clone, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	clone.Realtime.KeySessionLimits = map[string]int{"private-id": 3}
	if s.config.Load().Realtime.KeySessionLimits != nil {
		t.Fatal("clone changed source key map")
	}
	if !reflect.DeepEqual(s.config.Load().Realtime.PolicySettings(false), s.base.Realtime.PolicySettings(false)) {
		t.Fatal("clone metadata/source changed")
	}
}
