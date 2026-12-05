package gateway

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func TestPublicModelHubLifecycleAndOwnershipWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	s, cookie := adminFixture(t)
	s.base.Features["public_model_hub"] = true
	s.base.Features["admin_model_editor"] = true
	t.Setenv("TEST_HUB_DATABASE_URL", url)
	s.base.Storage.DatabaseURLEnv = "TEST_HUB_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	model := s.base.Models[0]
	model.Hub = &config.ModelHubPublication{Published: true, Title: "Approved publication", Tags: []string{"approved"}}
	body := func() string {
		raw, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": model})
		return string(raw)
	}
	// A public route does not authorize its publication writer or bypass CSRF.
	if r := adminProviderRequest(s, "PUT", "/api/v1/admin/models/"+model.ID, "", "", body()); r.Code != 401 {
		t.Fatal("anonymous publication writer", r.Code)
	}
	if r := adminProviderRequest(s, "PUT", "/api/v1/admin/models/"+model.ID, cookie, "wrong", body()); r.Code != 403 {
		t.Fatal("publication CSRF", r.Code)
	}
	write := adminProviderRequest(s, "PUT", "/api/v1/admin/models/"+model.ID, cookie, csrf, body())
	if write.Code != 200 {
		t.Fatal("publish", write.Code, write.Body.String())
	}
	version := s.version.Load()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='model.upsert' AND target_id=$1 AND version=$2 AND request_id=$3`, model.ID, version, write.Header().Get("X-Request-Id")).Scan(&count); err != nil || count != 1 {
		t.Fatal("publication audit/correlation", count, err)
	}
	listed := adminGet(s, "/v1/hub/models", "")
	if listed.Code != 200 || !strings.Contains(listed.Body.String(), "Approved publication") {
		t.Fatal("managed publication not visible", listed.Code)
	}
	// A persisted snapshot and candidate must not share nested publication data.
	snapshot, err := db.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	candidate, _, err := s.buildControlCandidate(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for i := range candidate.Models {
		if candidate.Models[i].ID == model.ID {
			candidate.Models[i].Hub.Tags[0] = "candidate-only"
		}
	}
	if snapshot.Models[model.ID].Hub.Tags[0] != "approved" {
		t.Fatal("candidate aliased persisted publication")
	}
	owned, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	for i := range owned.Models {
		if owned.Models[i].ID == model.ID {
			owned.Models[i].Hub.Title = "clone-only"
		}
	}
	if strings.Contains(adminGet(s, "/v1/hub/models", "").Body.String(), "clone-only") {
		t.Fatal("clone changed live disclosure")
	}
	// A stale writer cannot undo revocation or republish after a competing edit.
	old := body()
	model.Hub.Published = false
	if r := adminProviderRequest(s, "PUT", "/api/v1/admin/models/"+model.ID, cookie, csrf, body()); r.Code != 200 {
		t.Fatal("revoke", r.Code, r.Body.String())
	}
	if r := adminProviderRequest(s, "PUT", "/api/v1/admin/models/"+model.ID, cookie, csrf, old); r.Code != 409 {
		t.Fatal("stale republish accepted", r.Code)
	}
	if r := adminGet(s, "/v1/hub/models", ""); r.Body.String() != "{\"data\":[]}\n" {
		t.Fatal("revoked publication leaked", r.Body.String())
	}
	// Reverting a console-only publication restores the private YAML base.
	if r := adminProviderRequest(s, "DELETE", "/api/v1/admin/models/"+model.ID, cookie, csrf, `{"version":`+strconv.FormatInt(s.version.Load(), 10)+`}`); r.Code != 204 {
		t.Fatal("revert publication", r.Code, r.Body.String())
	}
	if r := adminGet(s, "/v1/hub/models", ""); r.Body.String() != "{\"data\":[]}\n" {
		t.Fatal("revert invented publication", r.Body.String())
	}
}
