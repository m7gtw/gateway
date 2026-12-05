package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func TestPublicModelHubUnpublishLicenseExceptionIsRestrictive(t *testing.T) {
	s, _ := adminFixture(t)
	catalog, err := config.ParseEnterpriseCatalog([]byte(`{"version":1,"features":{"public_model_hub":["models:manage"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, pattern string
		allowed         bool
	}{
		{"POST", "POST /api/admin/models/{id}/unpublish", true},
		{"PUT", "PUT /api/admin/models/{id}", false},
		{"DELETE", "DELETE /api/admin/models/{id}", false},
		{"POST", "POST /api/admin/models/{id}/test", false},
	} {
		req := httptest.NewRequest(tc.method, "/api/admin/models/public", nil)
		req.Pattern = tc.pattern
		rec := httptest.NewRecorder()
		if got := s.requireLicenseCatalogWrite(rec, req, catalog); got != tc.allowed || !got && rec.Code != 403 {
			t.Fatal("incorrect license exception", tc.pattern, got, rec.Code)
		}
	}
}

func TestPublicModelHubUnpublishOnlyPreservesModelWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	s, cookie := adminFixture(t)
	s.base.Features["admin_model_editor"] = true
	s.base.Features["public_model_hub"] = true
	s.base.Features["admin_viewer"] = true
	viewerToken := "gw_hub_recovery_viewer_test_token"
	hash := sha256.Sum256([]byte(viewerToken))
	t.Setenv("TEST_HUB_RECOVERY_VIEWER", hex.EncodeToString(hash[:]))
	s.base.Admin.ViewerSHA256Env = "TEST_HUB_RECOVERY_VIEWER"
	t.Setenv("TEST_HUB_RECOVERY_DB", url)
	s.base.Storage.DatabaseURLEnv = "TEST_HUB_RECOVERY_DB"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	model := s.base.Models[0]
	model.RequestTimeout = "17s"
	model.Hub = &config.ModelHubPublication{Published: true, Title: "Keep title", Description: "Keep description", Tags: []string{"keep-tag"}}
	if _, err := db.UpsertModel(ctx, model, s.version.Load(), "seed-publication"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	before := s.version.Load()
	path := "/api/v1/admin/models/" + model.ID + "/unpublish"
	body := `{"version":` + strconv.FormatInt(before, 10) + `}`
	csrf := strings.Split(cookie, ".")[1]
	for _, raw := range []string{`{}`, `{"version":null}`, `{"Version":1}`, `{"version":1,"version":2}`, `{"version":1} {}`, `{"version":-1}`, `{"version":1,"targets":[]}`, `{"version":1,"model":{}}`, `{"version":1,"hub":{"published":true}}`} {
		if r := adminProviderRequest(s, "POST", path, cookie, csrf, raw); r.Code != 400 {
			t.Fatal("noncanonical/broad recovery body accepted", raw, r.Code)
		}
		if s.version.Load() != before {
			t.Fatal("rejected recovery changed version")
		}
	}
	if r := adminProviderRequest(s, "POST", path, cookie, csrf, strings.Repeat(" ", 1025)+body); r.Code != 413 {
		t.Fatal("unbounded recovery body", r.Code)
	}
	if r := adminProviderRequest(s, "POST", path, "", "", body); r.Code != 401 {
		t.Fatal("anonymous recovery", r.Code)
	}
	if r := adminProviderRequest(s, "POST", path, cookie, "wrong", body); r.Code != 403 {
		t.Fatal("recovery CSRF", r.Code)
	}
	login := adminProviderRequest(s, "POST", "/api/v1/admin/login", "", "", `{"token":"`+viewerToken+`"}`)
	if login.Code != 200 {
		t.Fatal("viewer setup", login.Code)
	}
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(login.Body.Bytes(), &session)
	if r := adminProviderRequest(s, "POST", path, login.Result().Cookies()[0].String(), session.CSRF, body); r.Code != 403 {
		t.Fatal("viewer recovery", r.Code)
	}
	if r := adminProviderRequest(s, "POST", path, cookie, csrf, `{"version":0}`); r.Code != 409 {
		t.Fatal("stale recovery", r.Code)
	}
	if r := adminProviderRequest(s, "POST", path, cookie, csrf, `{"version":`+strconv.FormatInt(before+1, 10)+`}`); r.Code != 409 {
		t.Fatal("speculative future-version recovery", r.Code)
	}
	if r := adminGet(s, "/v1/hub/models", ""); !strings.Contains(r.Body.String(), "Keep title") {
		t.Fatal("refused recovery removed publication")
	}
	result := adminProviderRequest(s, "POST", path, cookie, csrf, body)
	if result.Code != 200 {
		t.Fatal("unpublish", result.Code, result.Body.String())
	}
	var reply map[string]json.RawMessage
	if json.Unmarshal(result.Body.Bytes(), &reply) != nil || len(reply) != 1 || string(reply["version"]) != strconv.FormatInt(before+1, 10) {
		t.Fatal("unsafe mutation result", result.Body.String())
	}
	snapshot, err := db.ControlSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expected := model
	expected.Hub = config.CloneModelHub(model.Hub)
	expected.Hub.Published = false
	if !reflect.DeepEqual(snapshot.Models[model.ID], expected) {
		t.Fatal("unpublish changed fields other than publication")
	}
	if r := adminGet(s, "/v1/hub/models", ""); r.Body.String() != "{\"data\":[]}\n" {
		t.Fatal("unpublish still public", r.Body.String())
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	if err = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='model.upsert' AND target_id=$1 AND version=$2 AND request_id=$3`, model.ID, before+1, result.Header().Get("X-Request-Id")).Scan(&count); err != nil || count != 1 {
		t.Fatal("recovery audit/correlation", count, err)
	}
	if r := adminProviderRequest(s, "POST", path, cookie, csrf, `{"version":`+strconv.FormatInt(before+1, 10)+`}`); r.Code != 404 {
		t.Fatal("inactive publication recovery", r.Code)
	}
	if s.version.Load() != before+1 {
		t.Fatal("inactive publication changed version")
	}
}
