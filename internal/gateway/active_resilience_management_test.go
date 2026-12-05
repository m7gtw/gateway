package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResilienceGlobalPresenceNullAndLegacyPreservation(t *testing.T) {
	n := 4
	base := config.ResiliencyConfig{HealthChecks: &config.HealthChecksConfig{Interval: "10s", MaxConcurrent: &n}, SharedCircuit: &config.SharedCircuitConfig{HalfOpenLease: "20s"}, StateRetention: "2h", StateTimeout: "3s"}
	prefix := `{"version":0,"resiliency":{"circuit_breaker":{"failure_threshold":3,"open_duration":"30s"}`
	for _, tc := range []struct {
		tail     string
		explicit bool
	}{{`}}`, false}, {`,"health_checks":null,"shared_circuit":null,"state_retention":null,"state_timeout":null}}`, true}, {`,"health_checks":{},"shared_circuit":{},"state_retention":"24h","state_timeout":"2s"}}`, true}} {
		out, ok := decodeResiliencyWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(prefix+tc.tail)), false)
		if !ok || out.HealthProvided != tc.explicit || out.SharedProvided != tc.explicit || out.StateRetentionProvided != tc.explicit || out.StateTimeoutProvided != tc.explicit {
			t.Fatal("presence", tc.tail)
		}
		preserveResiliencyProfiles(&out, base)
		if !tc.explicit {
			if out.Resiliency.StateRetention != "2h" || out.Resiliency.StateTimeout != "3s" || out.Resiliency.HealthChecks.Interval != "10s" {
				t.Fatal("omitted policy lost")
			}
			*out.Resiliency.HealthChecks.MaxConcurrent = 7
			if *base.HealthChecks.MaxConcurrent != 4 {
				t.Fatal("clone alias")
			}
		} else if strings.Contains(tc.tail, "null") && (out.Resiliency.HealthChecks != nil || out.Resiliency.SharedCircuit != nil || out.Resiliency.StateRetention != "" || out.Resiliency.StateTimeout != "") {
			t.Fatal("null did not clear")
		}
	}
	// A second JSON document after the policy is refused on the legacy and
	// the profile paths alike (had dropped this check on the legacy one).
	for _, tail := range []string{`}} {}`, `}}{}`, `}} null`, `,"state_timeout":"2s"}} {}`} {
		if _, ok := decodeResiliencyWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(prefix+tail)), false); ok {
			t.Fatal("trailing document accepted", tail)
		}
	}
	for _, tail := range []string{`,"Health_Checks":{}}}`, `,"health_checks":{"interval":null}}}`, `,"health_checks":{"max_concurrent":null}}}`, `,"health_checks":{"Interval":"30s"}}}`, `,"health_checks":{},"health_checks":null}}`, `,"shared_circuit":{"half_open_lease":null}}}`, `,"state_timeout":2}}`, `,"state_retention":{}}}`, `,"state_timeout":null,"State_Timeout":"3s"}}`} {
		if _, ok := decodeResiliencyWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(prefix+tail)), false); ok {
			t.Fatal("ambiguous new input", tail)
		}
	}
}
func TestResilienceTargetRawProfileAndInheritedActionPresence(t *testing.T) {
	for _, raw := range []string{`{"version":0,"model":{"id":"health","targets":[{"provider":"openai","model":"reported","health_check":{"path":"/health","method":"HEAD","success_statuses":[204]}}]}}`, `{"version":0,"model":{"id":"health","targets":[{"provider":"openai","model":"reported","health_check":null}]}}`} {
		if _, ok := decodeModelWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(raw))); !ok {
			t.Fatal("valid target health")
		}
	}
	for _, field := range []string{`"Health_Check":{"path":"/health"}`, `"health_check":{"path":null}`, `"health_check":{"path":"/health","method":null}`, `"health_check":{"path":"/health","success_statuses":null}`, `"health_check":{"path":"/health","Path":"/other"}`} {
		raw := `{"version":0,"model":{"id":"health","targets":[{"provider":"openai","model":"reported",` + field + `}]}}`
		if _, ok := decodeModelWriteInput(httptest.NewRecorder(), httptest.NewRequest("PUT", "/", strings.NewReader(raw))); ok {
			t.Fatal("ambiguous target health")
		}
	}
	c := &config.Config{Models: []config.Model{{ID: "health", Targets: []config.Target{{Provider: "openai", Model: "reported", HealthCheck: &config.TargetHealthCheck{Path: "/health"}}}}, {ID: "alias", AliasOf: "health"}}}
	if !modelPolicyPresence(c, "alias").HealthChecks {
		t.Fatal("inherited presence missing")
	}
}
func TestResilienceLegacyProjectionAndV2TypedDefaults(t *testing.T) {
	n := 3
	p := config.ResiliencyConfig{CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: &n, OpenDuration: "30s"}, HealthChecks: &config.HealthChecksConfig{}, SharedCircuit: &config.SharedCircuitConfig{}, StateRetention: "24h", StateTimeout: "2s"}
	raw, e := json.Marshal(legacyResiliencyPolicy(p))
	if e != nil || string(raw) != `{"circuit_breaker":{"failure_threshold":3,"open_duration":"30s"}}` {
		t.Fatal("V1 changed")
	}
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Resiliency = p
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Cookie", cookie)
	v := s.resiliencyV2View(r, c, 0, "yaml")
	if v["schema_version"] != 2 || len(v) != 9 {
		t.Fatal("V2 wrapper")
	}
	body := v["resiliency"].(map[string]any)
	if len(body) != 5 || body["health_checks"] == nil || body["shared_circuit"] == nil || body["state_retention"] != "24h" || body["state_timeout"] != "2s" {
		t.Fatal("raw policy")
	}
	defaults := v["defaults"].(map[string]any)
	if len(defaults) != 4 || defaults["state_timeout"] != "2s" || defaults["state_retention"] != "24h0m0s" {
		t.Fatal("typed defaults", defaults)
	}
	for _, q := range []string{"", "?version=1", "?version=2"} {
		w := httptest.NewRecorder()
		version, ok := resilienceAPIVersion(w, httptest.NewRequest("GET", "/"+q, nil))
		if !ok || version != map[bool]int{true: 2, false: 1}[q == "?version=2"] {
			t.Fatal("selector")
		}
	}
	for _, q := range []string{"?version=3", "?version=2&version=2", "?version=", "?version=%zz"} {
		if _, ok := resilienceAPIVersion(httptest.NewRecorder(), httptest.NewRequest("GET", "/"+q, nil)); ok {
			t.Fatal("ambiguous selector")
		}
	}
	c.Features["resilience_management"] = true
	catalog := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"health_based_routing": {"resilience:manage"}}}
	a := resilienceAccessFor(c, catalog, true)
	if a.HealthWrite || !a.SharedWrite {
		t.Fatal("health routing readonly bypass")
	}
	if resilienceFieldScopedCatalog(catalog, "PUT /api/admin/resiliency").Protects("resilience:manage") || !resilienceFieldScopedCatalog(catalog, "PUT /unrelated").Protects("resilience:manage") {
		t.Fatal("deferral scope")
	}
}

func TestResilienceManagementPostRefreshFlagLossPostgres(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	one, cookie := adminFixture(t)
	one.base.Features["resilience_management"], one.base.Features["feature_management"], one.base.Features["circuit_breaker"] = true, true, true
	t.Setenv("RESILIENCE_FLAG_DB", dsn)
	one.base.Storage.DatabaseURLEnv = "RESILIENCE_FLAG_DB"
	one.SetStore(db, 0)
	if e := one.RefreshControl(context.Background()); e != nil {
		t.Fatal(e)
	}
	two := New(one.base, one.log)
	two.SetStore(db, 0)
	defer two.CloseIdleConnections()
	disabled := false
	v, e := db.SetFeatureOverride(context.Background(), "resilience_management", &disabled, one.version.Load(), "disable-management")
	if e != nil {
		t.Fatal(e)
	}
	csrf := strings.Split(cookie, ".")[1]
	body := fmt.Sprintf(`{"version":%d,"resiliency":{"circuit_breaker":{"failure_threshold":3,"open_duration":"30s"},"health_checks":{}}}`, v)
	w := adminProviderRequest(one, "PUT", "/api/v1/admin/resiliency", cookie, csrf, body)
	if w.Code != 404 {
		t.Fatalf("stale flag allowed PUT%d %s", w.Code, w.Body.String())
	}
	if w = adminGet(two, "/api/v1/admin/resiliency?version=2", cookie); w.Code != 404 {
		t.Fatal("stale flag allowed GET", w.Code)
	}
	snapshot, e := db.ControlSnapshot(context.Background())
	if e != nil || snapshot.Resiliency != nil || snapshot.Version != v {
		t.Fatal("disabled writer persisted policy", e)
	}
}
