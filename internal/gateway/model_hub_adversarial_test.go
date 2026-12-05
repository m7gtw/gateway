package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Only prefix/* is a wildcard in the existing alias contract. An explicit
// literal asterisk and a long ID with an explicit title remain valid aliases.
func TestPublicModelHubIndependentLiteralAliasAndEffectiveTitle(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["public_model_hub"] = true
	c.Features["chat_completions"] = true
	c.Features["usage_analytics"] = false
	c.Features["request_logs"] = false
	for _, path := range []string{"/hub/unknown", "/hub/unknown/nested"} {
		if r := adminGet(s, path, ""); r.Code != 404 {
			t.Fatal("unknown hub path falls into administrative SPA", path, r.Code)
		}
	}
	c.Models[0].ID = "literal*model"
	c.Keys[0].AllowedModels = []string{c.Models[0].ID}
	c.Models[0].Hub = &config.ModelHubPublication{Published: true}
	if err := c.ValidateCandidate(); err != nil {
		t.Fatal("literal alias rejected", err)
	}
	get := func() []publicHubModel {
		t.Helper()
		response := adminGet(s, "/v1/hub/models", "")
		var out struct {
			Data []publicHubModel `json:"data"`
		}
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &out) != nil {
			t.Fatal("invalid public response", response.Code)
		}
		return out.Data
	}
	if rows := get(); len(rows) != 1 || rows[0].ID != "literal*model" || rows[0].Title != "literal*model" {
		t.Fatal("literal alias omitted or retargeted", rows)
	}
	c.Models[0].ID = strings.Repeat("x", 129)
	c.Keys[0].AllowedModels = []string{c.Models[0].ID}
	if err := c.ValidateCandidate(); err == nil {
		t.Fatal("overlong fallback could poison public UI")
	}
	c.Models[0].Hub.Title = "Explicit reviewed title"
	if err := c.ValidateCandidate(); err != nil {
		t.Fatal("explicit public title changed private alias compatibility", err)
	}
	if rows := get(); len(rows) != 1 || rows[0].Title != "Explicit reviewed title" {
		t.Fatal("explicit title lost", rows)
	}
	c.Models[0].ID = "hidden\x00alias"
	c.Keys[0].AllowedModels = []string{c.Models[0].ID}
	if err := c.ValidateCandidate(); err == nil {
		t.Fatal("published ID permits invisible controls")
	}
}

// This calls the real guard with a synthetic classification, not a second
// guard implementation. Unavailable activation cannot stop narrow privacy
// recovery, while ordinary classified model edits stay read-only.
func TestPublicModelHubIndependentUnavailableLicenseOnlyAllowsUnpublish(t *testing.T) {
	s, _ := adminFixture(t)
	catalog, err := config.ParseEnterpriseCatalog([]byte(`{"version":1,"features":{"public_model_hub":["models:manage"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		s.base.Features["enterprise_license"] = enabled
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["enterprise_license"] = enabled })
		s.base.License.Key = "invalid-independent-activation"
		editLiveConfig(s, func(cfg *liveConfig) { cfg.License.Key = "invalid-independent-activation" })
		for _, tc := range []struct {
			method, path, pattern string
			allowed               bool
		}{
			{"POST", "/api/admin/models/review/unpublish", "POST /api/admin/models/{id}/unpublish", true},
			{"PUT", "/api/admin/models/review", "PUT /api/admin/models/{id}", false},
			{"DELETE", "/api/admin/models/review", "DELETE /api/admin/models/{id}", false},
		} {
			request := httptest.NewRequest(tc.method, tc.path, nil)
			request.Pattern = tc.pattern
			response := httptest.NewRecorder()
			if got := s.requireLicenseCatalogWrite(response, request, catalog); got != tc.allowed || !got && response.Code != 403 {
				t.Fatal("license scope widened or privacy recovery blocked", enabled, tc.pattern, got, response.Code)
			}
		}
	}
}

// Observe the real row-lock edge rather than a timing margin. A client must
// not guess the next version, wait for a different writer, then replace its
// newly committed targets with the old request snapshot during unpublication.
func TestPublicModelHubIndependentFutureVersionCannotRestoreOldTargetsPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, cookie := adminFixture(t)
	s.base.Features["admin_model_editor"] = true
	s.base.Features["public_model_hub"] = true
	s.base.Models[0].Hub = &config.ModelHubPublication{Published: true, Title: "Approved"}
	t.Setenv("INDEPENDENT_HUB_DB", url)
	s.base.Storage.DatabaseURLEnv = "INDEPENDENT_HUB_DB"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	model := s.config.Load().Models[0]
	model.Targets = append([]config.Target{}, model.Targets...)
	initial := s.version.Load()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	hold, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	var locked int64
	if err = hold.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&locked); err != nil || locked != initial {
		t.Fatal("control lock", err, locked, initial)
	}
	csrf := strings.Split(cookie, ".")[1]
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		request := httptest.NewRequest("POST", "/api/v1/admin/models/"+model.ID+"/unpublish", strings.NewReader(fmt.Sprintf(`{"version":%d}`, initial+1))).WithContext(ctx)
		request.Header.Set("Cookie", cookie)
		request.Header.Set("X-CSRF-Token", csrf)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		s.Handler().ServeHTTP(response, request)
		done <- response
	}()
	observer, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	var response *httptest.ResponseRecorder
	for response == nil {
		select {
		case response = <-done:
		default:
		}
		if response != nil {
			break
		}
		var blocked bool
		if err = observer.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, int32(conn.PgConn().PID())).Scan(&blocked); err != nil {
			t.Fatal("lock barrier", err)
		}
		if blocked {
			model.Targets[0].Model = "newly-committed-target"
			body, _ := json.Marshal(model)
			if _, err = hold.Exec(ctx, `INSERT INTO gateway_model_overrides(id,body,updated_at) VALUES($1,$2,now()) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, model.ID, body); err != nil {
				t.Fatal(err)
			}
			if _, err = hold.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, initial+1); err != nil {
				t.Fatal(err)
			}
			if err = hold.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			response = <-done
			break
		}
		if ctx.Err() != nil {
			t.Fatal("future-version request neither refused nor reached an observable row lock", ctx.Err())
		}
		runtime.Gosched()
	}
	if response.Code != 409 {
		t.Fatal("future version admitted an old configuration snapshot", response.Code)
	}
	if err = hold.Rollback(ctx); err != nil && err != pgx.ErrTxClosed {
		t.Fatal(err)
	}
	// A subsequent legitimate update followed by the current-version recovery
	// must preserve the newly committed routing destination exactly.
	// The other writer committed only on the row-lock path (the
	// refresh itself waits for that lock); the update builds on what is there.
	current, err := db.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	model.Targets[0].Model = "newly-committed-target"
	next, err := db.UpsertModel(ctx, model, current.Version, "independent-current-target")
	if err != nil {
		t.Fatal(err)
	}
	got := adminProviderRequest(s, "POST", "/api/v1/admin/models/"+model.ID+"/unpublish", cookie, csrf, fmt.Sprintf(`{"version":%d}`, next))
	if got.Code != 200 {
		t.Fatal("current unpublish", got.Code, got.Body.String())
	}
	snapshot, err := db.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	final := snapshot.Models[model.ID]
	if final.Hub == nil || final.Hub.Published || final.Targets[0].Model != "newly-committed-target" {
		t.Fatal("recovery changed routing or failed to revoke", final.ID)
	}
}
