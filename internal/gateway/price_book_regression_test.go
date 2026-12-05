package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestPriceBookRequestLimitsAndNamedRoleIsolationWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	for _, flag := range []string{"manual_price_catalog", "price_book_management", "console_users", "granular_rbac", "team_scoped_console", "team_admin_console", "team_management", "identity_management"} {
		s.base.Features[flag] = true
	}
	t.Setenv("TEST_PRICE_REVIEW_DATABASE", url)
	s.base.Storage.DatabaseURLEnv = "TEST_PRICE_REVIEW_DATABASE"
	s.SetStore(db, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	oversize := `{"version":0,"prices":[{"provider_id":"test","model_id":"` + strings.Repeat("x", 4<<20) + `"}]}`
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/price-book", cookie, csrf, oversize); got.Code != 400 {
		t.Fatalf("oversize body=%d", got.Code)
	}
	prices := make([]config.ManualPrice, 10001)
	for i := range prices {
		prices[i] = config.ManualPrice{ProviderID: "test", ModelID: fmt.Sprintf("model-%d", i), InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}
	}
	body, _ := json.Marshal(map[string]any{"version": 0, "prices": prices})
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/price-book", cookie, csrf, string(body)); got.Code != 422 {
		t.Fatalf("oversized entry count=%d", got.Code)
	}
	history, err := db.PriceBookHistory(ctx, 0, 10)
	if err != nil || len(history) != 0 || s.version.Load() != 0 {
		t.Fatal("invalid request committed a revision")
	}
	for _, role := range []string{"viewer", "operator", "user", "team_viewer", "team_admin"} {
		input := map[string]any{"name": "Price reviewer " + role, "role": role}
		if corekit.ScopedConsoleRole(role) {
			input["team_ids"] = []string{"platform"}
		}
		raw, _ := json.Marshal(input)
		created := adminProviderRequest(s, "POST", "/api/v1/admin/users", cookie, csrf, string(raw))
		if created.Code != 201 {
			t.Fatalf("create %s=%d", role, created.Code)
		}
		var user struct {
			User   store.ConsoleUser `json:"user"`
			Secret string            `json:"secret"`
		}
		_ = json.Unmarshal(created.Body.Bytes(), &user)
		login := adminProviderRequest(s, "POST", "/api/v1/admin/login", "", "", `{"token":"`+user.Secret+`"}`)
		if login.Code != 200 {
			t.Fatalf("login %s=%d", role, login.Code)
		}
		userCookie := login.Result().Cookies()[0].String()
		userCSRF := strings.Split(userCookie, ".")[2]
		for _, path := range []string{"/price-book", "/price-book/history"} {
			got := adminGet(s, "/api/v1/admin"+path, userCookie)
			expected := 403
			if role == "viewer" {
				expected = 200
			}
			if got.Code != expected {
				t.Fatalf("%s read %s=%d", role, path, got.Code)
			}
		}
		for _, method := range []string{"PUT", "DELETE"} {
			if got := adminProviderRequest(s, method, "/api/v1/admin/price-book", userCookie, userCSRF, `{"version":0,"prices":[]}`); got.Code != 403 {
				t.Fatalf("%s %s=%d", role, method, got.Code)
			}
		}
	}
}
