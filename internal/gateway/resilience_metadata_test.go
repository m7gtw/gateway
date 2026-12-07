package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"go.yaml.in/yaml/v3"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func resilienceLoadedPolicy(t *testing.T) config.ResiliencyConfig {
	t.Helper()
	c := poolLoadedFixture(t, 0)
	n := 3
	c.Resiliency.CircuitBreaker.FailureThreshold = &n
	// Reload an actual strict YAML document: equal-default threshold is explicit,
	// while the empty duration remains a default, not inferred by value equality.
	raw, err := yaml.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "resilience.yaml")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return loaded.Resiliency
}
func TestResilienceMetadataCloneOriginsArePrivateAndIndependent(t *testing.T) {
	c := poolLoadedFixture(t, 0)
	c.Resiliency = resilienceLoadedPolicy(t)
	before := c.Resiliency.Settings("")
	copied, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, copied.Resiliency.Settings("")) {
		t.Fatal("clone lost origin")
	}
	*copied.Resiliency.CircuitBreaker.FailureThreshold = 4
	if *c.Resiliency.CircuitBreaker.FailureThreshold != 3 || copied.Resiliency.Settings("")[0].Value != nil {
		t.Fatal("alias or changed untrusted policy presented")
	}
	copied.Resiliency = copied.Resiliency.WithManagedOrigin()
	copied.ResiliencySource = "console"
	if *copied.Resiliency.Settings("console")[0].Value != "4" || *c.Resiliency.Settings("")[0].Source != "yaml" {
		t.Fatal("managed policy/source changed base")
	}
	raw, err := json.Marshal(c.Resiliency)
	if err != nil || strings.Contains(string(raw), "metadata") {
		t.Fatal("private metadata serialized")
	}
}

func TestResilienceMetadataPostgresSourcesRefreshAndVisibility(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	one, cookie := adminFixture(t)
	one.base.Features["circuit_breaker"], one.base.Features["resilience_management"], one.base.Features["boot_settings_view"] = true, true, true
	one.base.Features["feature_management"] = true
	one.base.Features["stream_timeouts"], one.base.Features["stream_timeout_management"] = true, true
	one.base.Storage.DatabaseURLEnv = "TEST_RESILIENCE_METADATA_DB"
	t.Setenv("TEST_RESILIENCE_METADATA_DB", url)
	one.base.Resiliency = resilienceLoadedPolicy(t)
	one.SetStore(db, 0)
	two := New(one.base, one.log)
	t.Cleanup(two.CloseIdleConnections)
	two.SetStore(db, 0)
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	read := func(s *Server) (int64, []config.BootSetting) {
		t.Helper()
		w := adminGet(s, "/api/v1/admin/resiliency", cookie)
		if w.Code != 200 {
			t.Fatalf("policy read%d", w.Code)
		}
		var v struct {
			Version  int64                `json:"version"`
			Settings []config.BootSetting `json:"settings"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.Version, v.Settings
	}
	version, rows := read(one)
	if len(rows) != 2 || *rows[0].Value != "3" || *rows[0].Source != "yaml" || *rows[1].Source != "default" || !rows[0].RestartRequired {
		t.Fatal("base field origins")
	}
	csrf := strings.Split(cookie, ".")[1]
	write := func(s *Server, method, body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/admin/resiliency", strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("X-Request-Id", "resilience-metadata")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	body := fmt.Sprintf(`{"version":%d,"resiliency":{"circuit_breaker":{"failure_threshold":3,"open_duration":"30s"}}}`, version)
	if got := write(one, "PUT", body, "wrong"); got.Code != 403 {
		t.Fatal("CSRF denied")
	}
	if got := write(one, "PUT", body, csrf); got.Code != 204 {
		t.Fatalf("write%d %s", got.Code, got.Body.String())
	}
	if got := write(two, "PUT", body, csrf); got.Code != 409 {
		t.Fatal("stale version accepted")
	}
	for _, s := range []*Server{one, two} {
		_, current := read(s)
		for _, row := range current {
			if *row.Source != "console" || row.RestartRequired {
				t.Fatal("console whole-policy source/runtime")
			}
		}
	}
	version, _ = read(one)
	if got := write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, version), csrf); got.Code != 204 {
		t.Fatalf("revert%d", got.Code)
	}
	_, restored := read(two)
	if !reflect.DeepEqual(rows, restored) {
		t.Fatal("revert did not restore YAML origins")
	}
	w := adminGet(one, "/api/v1/admin/stream-timeouts", cookie)
	if w.Code != 200 {
		t.Fatalf("clocks%d", w.Code)
	}
	var clocks struct {
		Defaults map[string]string `json:"defaults"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &clocks); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]time.Duration{"first_byte": time.Minute, "idle": 2 * time.Minute, "max_duration": 30 * time.Minute, "write_stall": time.Minute} {
		got, err := time.ParseDuration(clocks.Defaults[key])
		if err != nil || got != want {
			t.Fatal("stream default mismatch")
		}
	}
	toggle := func(flag string, enabled bool) {
		t.Helper()
		current, _ := read(one)
		r := httptest.NewRequest("PUT", "/api/v1/admin/features/"+flag, strings.NewReader(fmt.Sprintf(`{"version":%d,"enabled":%t}`, current, enabled)))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		one.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("feature %s=%d %s", flag, w.Code, w.Body.String())
		}
		var result struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
			Version int64  `json:"version"`
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.ID != flag || result.Enabled != enabled || result.Version != current+1 {
			t.Fatal("feature mutation response/version mismatch")
		}
	}
	toggle("boot_settings_view", false)
	for _, path := range []string{"/api/v1/admin/resiliency", "/api/v1/admin/stream-timeouts"} {
		w = adminGet(one, path, cookie)
		if w.Code != 200 {
			t.Fatal("view OFF changed management")
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(w.Body.Bytes(), &fields) != nil {
			t.Fatal("JSON")
		}
		if _, ok := fields["settings"]; ok {
			t.Fatal("settings visible OFF")
		}
		if _, ok := fields["defaults"]; ok {
			t.Fatal("defaults visible OFF")
		}
	}
	toggle("resilience_management", false)
	if w = adminGet(one, "/api/v1/admin/resiliency", cookie); w.Code != 404 {
		t.Fatal("management flag boundary")
	}
}
