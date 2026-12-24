package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func TestPreserveChatBodyFeatureOverridesPostgres(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared bool
		source   string
	}{
		{"omitted-default", false, "default"},
		{"declared-false-yaml", true, "yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, databaseURL := isolatedPostgresStore(t)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			var rec bodyRecorder
			s, cookie := adminFixture(t)
			s.base.DeclaredFeatures = map[string]bool{}
			if tc.declared {
				s.base.Features["preserve_chat_body"] = false
				s.base.DeclaredFeatures["preserve_chat_body"] = true
			} else if _, present := s.base.Features["preserve_chat_body"]; present {
				t.Fatal("omitted fixture unexpectedly declares preserve_chat_body")
			}
			s.base.ApplyFeatureOverrides(nil)
			if err := s.base.CaptureSessionKeyring(); err != nil {
				t.Fatal(err)
			}
			s.base.TeamPolicies = []config.TeamPolicy{{Team: s.base.Keys[0].Team, AllowedModels: []string{"public"}, Scopes: []string{"route:chat"}}}
			s.base.Providers[0].BaseURL = rec.server(t, 200)
			s.base.Models[0].Targets[0].Model = "public"
			addTestTextPrices(s.base, "a", "public")
			s.base.Features["feature_management"] = true
			s.base.Storage.DatabaseURLEnv = "TEST_PRESERVE_CHAT_DATABASE_URL"
			t.Setenv("TEST_PRESERVE_CHAT_DATABASE_URL", databaseURL)
			s.SetStore(db, 0)
			if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
				t.Fatal(err)
			}
			if err := s.RefreshControl(ctx); err != nil {
				t.Fatal(err)
			}
			csrf := strings.Split(cookie, ".")[1]
			conn, err := pgx.Connect(ctx, databaseURL)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)

			state := func(enabled bool, source string) int64 {
				t.Helper()
				got := adminGet(s, "/api/v1/admin/config", cookie)
				var out struct {
					Version  int64           `json:"version"`
					Features map[string]bool `json:"features"`
					Catalog  []struct {
						ID             string `json:"id"`
						Enabled        bool   `json:"enabled"`
						BaseEnabled    bool   `json:"base_enabled"`
						Source         string `json:"source"`
						RuntimeMutable bool   `json:"runtime_mutable"`
					} `json:"feature_catalog"`
				}
				if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
					t.Fatalf("configuration status %d", got.Code)
				}
				for _, f := range out.Catalog {
					if f.ID == "preserve_chat_body" {
						if f.Enabled != enabled || out.Features[f.ID] != enabled || f.BaseEnabled != !tc.declared || f.Source != source || !f.RuntimeMutable {
							t.Fatalf("catalog state %+v, effective %v", f, out.Features[f.ID])
						}
						return out.Version
					}
				}
				t.Fatal("optional flag missing from API/console catalog")
				return 0
			}
			inference := func(preserved bool) {
				t.Helper()
				raw := `{ "model" : "public", "messages" : [{"role":"user","content":"x"}], "temperature":0.50 }`
				want := []byte(raw)
				if !preserved {
					var err error
					want, err = json.Marshal(decodedMembers(t, []byte(raw)))
					if err != nil {
						t.Fatal(err)
					}
				}
				got := call(s, "POST", "/v1/chat/completions", testToken, raw)
				if got.Code != 200 || !bytes.Equal(rec.body(), want) {
					t.Fatalf("effective behavior: status %d, upstream %s", got.Code, rec.body())
				}
			}
			change := func(method, payload, action string) {
				t.Helper()
				got := adminProviderRequest(s, method, "/api/v1/admin/features/preserve_chat_body", cookie, csrf, payload)
				if got.Code != 200 {
					t.Fatalf("%s: %d %s", method, got.Code, got.Body.String())
				}
				var requestID string
				if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_control_audit WHERE action=$1 AND target_id='preserve_chat_body' AND version=$2`, action, s.version.Load()).Scan(&requestID); err != nil {
					t.Fatal(err)
				}
				if requestID == "" || requestID != got.Header().Get("X-Request-Id") {
					t.Fatal("feature mutation lacks correlated audit")
				}
			}
			initial := state(!tc.declared, tc.source)
			inference(!tc.declared)
			bad := adminProviderRequest(s, "PUT", "/api/v1/admin/features/preserve_chat_body", cookie, "wrong", fmt.Sprintf(`{"version":%d,"enabled":true}`, initial))
			if bad.Code != 403 {
				t.Fatalf("CSRF guard = %d", bad.Code)
			}
			change("PUT", fmt.Sprintf(`{"version":%d,"enabled":true}`, initial), "feature.set")
			version := state(true, "console")
			inference(true)
			bad = adminProviderRequest(s, "PUT", "/api/v1/admin/features/chat_completions", cookie, csrf, fmt.Sprintf(`{"version":%d,"enabled":false}`, version))
			if bad.Code != 422 {
				t.Fatalf("runtime chat dependency = %d", bad.Code)
			}
			bad = adminProviderRequest(s, "PUT", "/api/v1/admin/features/preserve_chat_body", cookie, csrf, fmt.Sprintf(`{"version":%d,"enabled":false}`, initial))
			if bad.Code != 409 {
				t.Fatalf("stale version = %d", bad.Code)
			}
			change("PUT", fmt.Sprintf(`{"version":%d,"enabled":false}`, version), "feature.set")
			version = state(false, "console")
			inference(false)
			change("DELETE", fmt.Sprintf(`{"version":%d}`, version), "feature.revert")
			state(!tc.declared, tc.source)
			inference(!tc.declared)
		})
	}
}
