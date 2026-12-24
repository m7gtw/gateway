package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func catalogReviewFixture(t *testing.T) (*Server, string, string, *store.Store, string) {
	t.Helper()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	for _, flag := range []string{"external_model_catalog", "automatic_price_catalog", "price_source_modelsdev", "catalog_review", "wildcard_aliases"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "CATALOG_REVIEW_TEST_DATABASE_URL"
	t.Setenv("CATALOG_REVIEW_TEST_DATABASE_URL", databaseURL)
	s.base.Providers = append(s.base.Providers, config.Provider{ID: "oa", Protocol: "openai", BaseURL: "https://api.openai.com/v1", Preset: "openai", APIKeyEnv: "TEST_PROVIDER_KEY"})
	s.base.Models = append(s.base.Models, config.Model{ID: "chat-a", Targets: []config.Target{{Provider: "oa", Model: "gpt-test"}}}, config.Model{ID: "oa/*", Targets: []config.Target{{Provider: "oa", Model: "*"}}})
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, cookie, strings.Split(cookie, ".")[1], db, databaseURL
}

func setModelsDev(s *Server, pricing string, listed bool) {
	snapshot := catalogSnapshot{Source: "modelsdev", SourceURL: "https://models.dev/api.json", FetchedAt: time.Now()}
	if listed {
		snapshot.Models = []catalogModel{{ID: "gpt-test", Source: "modelsdev", Provider: "openai", OutputModalities: []string{"text"}, Pricing: json.RawMessage(pricing)}}
	}
	s.catalogMu.Lock()
	s.catalogCache["modelsdev"] = snapshot
	s.catalogMu.Unlock()
}

func priceOf(t *testing.T, s *Server, alias string, at time.Time) resolvedPrice {
	t.Helper()
	c := s.config.Load()
	s.catalogMu.Lock()
	feeds := map[string]pricingFeed{"modelsdev": {snapshot: s.catalogCache["modelsdev"]}}
	s.catalogMu.Unlock()
	for _, item := range resolvePrices(c, feeds, at) {
		if item.Alias == alias {
			return item
		}
	}
	t.Fatalf("no price for %s", alias)
	return resolvedPrice{}
}

func createDraft(t *testing.T, s *Server, cookie, csrf, source string) store.CatalogDraft {
	t.Helper()
	got := adminProviderRequest(s, "POST", "/api/v1/admin/catalog/drafts", cookie, csrf, `{"source":"`+source+`"}`)
	if got.Code != 201 {
		t.Fatalf("draft %d %s", got.Code, got.Body.String())
	}
	var draft store.CatalogDraft
	if err := json.Unmarshal(got.Body.Bytes(), &draft); err != nil {
		t.Fatal(err)
	}
	return draft
}

func TestCatalogReviewDraftApprovalAndArchivePostgres(t *testing.T) {
	s, cookie, csrf, db, databaseURL := catalogReviewFixture(t)
	ctx := context.Background()
	setModelsDev(s, `{"input":0.5,"output":1.5}`, true)

	// Published pricing applies before the first archive decision.
	if p := priceOf(t, s, "chat-a", time.Now()); p.Status != "available" || p.Source != "modelsdev" || p.InputPerMillion != "0.5" {
		t.Fatalf("published price missing: %+v", p)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/catalog/drafts", cookie, "wrong", `{"source":"modelsdev"}`); got.Code != 403 {
		t.Fatalf("CSRF %d", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/catalog/drafts", cookie, csrf, `{"source":"anything"}`); got.Code != 400 {
		t.Fatalf("unknown source %d", got.Code)
	}
	// A fresh cost map in the cache: without it the draft fetched the public
	// file over the internet.
	s.catalogMu.Lock()
	s.catalogCache["cost_map"] = catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: time.Now()}
	s.catalogMu.Unlock()
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/catalog/drafts", cookie, csrf, `{"source":"cost_map"}`); got.Code != 422 {
		t.Fatalf("source not read by any connection %d %s", got.Code, got.Body.String())
	}
	first := createDraft(t, s, cookie, csrf, "modelsdev")
	if first.Status != "open" || len(first.Items) != 1 || first.Items[0].Change != "new" || first.Items[0].InputPerMillion != "0.5" || first.Items[0].OutputPerMillion != "1.5" {
		t.Fatalf("first draft %+v", first)
	}
	// Creating the draft changed nothing.
	if p := priceOf(t, s, "chat-a", time.Now()); p.Source != "modelsdev" || p.InputPerMillion != "0.5" {
		t.Fatalf("draft replaced the published rate: %+v", p)
	}
	decide := func(id, body string) (int, string) {
		got := adminProviderRequest(s, "POST", "/api/v1/admin/catalog/drafts/"+id+"/decisions", cookie, csrf, body)
		return got.Code, got.Body.String()
	}
	if code, body := decide(first.ID, `{"approve":[1],"effective_from":"2020-01-01T00:00:00Z"}`); code != 422 {
		t.Fatalf("backdated %d %s", code, body)
	}
	if code, body := decide(first.ID, `{"approve":[9]}`); code != 422 {
		t.Fatalf("missing entry %d %s", code, body)
	}
	if code, body := decide(first.ID, `{"approve":[1]}`); code != 200 || !strings.Contains(body, `"status":"closed"`) {
		t.Fatalf("approve %d %s", code, body)
	}
	if code, _ := decide(first.ID, `{"reject":[1]}`); code != 409 {
		t.Fatalf("decided twice %d", code)
	}
	approved := priceOf(t, s, "chat-a", time.Now())
	if approved.Status != "available" || approved.Source != "catalog_review" || approved.Confidence != "approved" || approved.InputPerMillion != "0.5" || approved.EffectiveFrom == "" {
		t.Fatalf("approved price %+v", approved)
	}
	// A replica reads the same archive from the control snapshot.
	replica := New(s.base, s.log)
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if row, ok := replica.config.Load().CatalogApprovalAt("price", "oa", "gpt-test", time.Now()); !ok || row.Kind != "price" {
		t.Fatal("replica misses the approved price")
	}

	// A price change is a new draft; a newer import supersedes an open one.
	setModelsDev(s, `{"input":0.6,"output":1.5}`, true)
	older := createDraft(t, s, cookie, csrf, "modelsdev")
	newer := createDraft(t, s, cookie, csrf, "modelsdev")
	if len(older.Items) != 1 || len(newer.Items) != 1 || older.Items[0].Change != "changed" || older.Items[0].PreviousInput != "0.5" || newer.Items[0].InputPerMillion != "0.6" {
		t.Fatalf("changed drafts %+v %+v", older.Items, newer.Items)
	}
	if code, body := decide(older.ID, `{"approve_all":true}`); code != 409 || !strings.Contains(body, "draft_closed") {
		t.Fatalf("superseded draft %d %s", code, body)
	}
	future := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	if code, body := decide(newer.ID, `{"approve_all":true,"effective_from":"`+future.Format(time.RFC3339)+`"}`); code != 200 {
		t.Fatalf("scheduled approve %d %s", code, body)
	}
	if p := priceOf(t, s, "chat-a", time.Now()); p.InputPerMillion != "0.5" {
		t.Fatalf("scheduled price applied early: %+v", p)
	}
	// The snapshot marks rows by the database clock: the immediate one is in
	// effect, the scheduled one is not.
	seen := 0
	for _, row := range s.config.Load().CatalogArchive {
		if row.Kind == "price" && row.ModelID == "gpt-test" {
			seen++
			if row.InEffect != row.EffectiveFrom.Before(future) {
				t.Fatalf("archive row %d in effect %t, effective %s", row.ID, row.InEffect, row.EffectiveFrom)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("serving archive holds %d gpt-test price rows, want the current and the scheduled one", seen)
	}
	if p := priceOf(t, s, "chat-a", future.Add(time.Minute)); p.InputPerMillion != "0.6" {
		t.Fatalf("scheduled price not applied: %+v", p)
	}
	// No row lands before a scheduled row of the same target.
	setModelsDev(s, `{"input":0.7,"output":1.5}`, true)
	early := createDraft(t, s, cookie, csrf, "modelsdev")
	if code, body := decide(early.ID, `{"approve":[1]}`); code != 422 {
		t.Fatalf("before scheduled %d %s", code, body)
	}
	archive := adminGet(s, "/api/v1/admin/catalog/archive?provider_id=oa&model_id=gpt-test", cookie)
	var history struct {
		Data []store.CatalogArchiveRow `json:"data"`
	}
	if archive.Code != 200 || json.Unmarshal(archive.Body.Bytes(), &history) != nil || len(history.Data) != 2 {
		t.Fatalf("archive %d %s", archive.Code, archive.Body.String())
	}
	if history.Data[0].State != "scheduled" || history.Data[1].State != "current" || history.Data[1].EffectiveTo == nil || !history.Data[1].EffectiveTo.Equal(future) {
		t.Fatalf("windows %+v", history.Data)
	}

	// The archive is append-only at the storage level.
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE gateway_catalog_archive SET input_per_million='0' WHERE provider_id='oa'`); err == nil {
		t.Fatal("archive row edited in place")
	}
	if _, err := conn.Exec(ctx, `DELETE FROM gateway_catalog_archive`); err == nil {
		t.Fatal("archive row deleted")
	}

	// A draft compared against a row that has since changed is stale.
	if code, body := decide(early.ID, `{"reject_all":true}`); code != 200 {
		t.Fatalf("reject %d %s", code, body)
	}
	stale := createDraft(t, s, cookie, csrf, "modelsdev")
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_catalog_archive(kind,provider_id,model_id,input_per_million,output_per_million,effective_from,source,source_url,draft_id,entry,approved_by,request_id) VALUES('price','oa','gpt-test','0.9','1.5',now()+interval '3 hours','modelsdev','https://models.dev/api.json',$1,1,'test','test')`, stale.ID); err != nil {
		t.Fatal(err)
	}
	if code, body := decide(stale.ID, `{"approve":[1],"effective_from":"`+time.Now().Add(4*time.Hour).UTC().Format(time.RFC3339)+`"}`); code != 409 || !strings.Contains(body, "entry_stale") {
		t.Fatalf("stale %d %s", code, body)
	}

	// The source dropping the model retires the price: unpriced, never free.
	setModelsDev(s, `{}`, false)
	removed := createDraft(t, s, cookie, csrf, "modelsdev")
	if len(removed.Items) != 1 || removed.Items[0].Change != "removed" {
		t.Fatalf("removed %+v", removed.Items)
	}
	if code, body := decide(removed.ID, `{"approve":[1],"effective_from":"`+time.Now().Add(5*time.Hour).UTC().Format(time.RFC3339)+`"}`); code != 200 {
		t.Fatalf("retire %d %s", code, body)
	}
	if p := priceOf(t, s, "chat-a", time.Now().Add(6*time.Hour)); p.Status != "unknown" || p.Reason != "price_not_approved" {
		t.Fatalf("retired price %+v", p)
	}

	// Every decision is audited.
	var audited int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action IN('catalog_draft.approve','catalog_draft.reject')`).Scan(&audited); err != nil || audited < 4 {
		t.Fatalf("audit %d %v", audited, err)
	}
}

func TestCatalogReviewWildcardModelsPostgres(t *testing.T) {
	s, _, _, db, _ := catalogReviewFixture(t)
	ctx := context.Background()
	if _, ok := s.config.Load().ResolveModel("oa/new-model"); !ok {
		t.Fatal("an empty review archive blocked the declared wildcard")
	}
	if _, ok := s.config.Load().ResolveModel("chat-a"); !ok {
		t.Fatal("declared alias needs no approval")
	}
	entries := catalogModelDiff("oa", catalogSnapshot{Models: []catalogModel{{ID: "new-model"}, {ID: "bad..id"}}}, nil)
	if len(entries) != 1 || entries[0].Change != "new" || entries[0].ModelID != "new-model" {
		t.Fatalf("model diff %+v", entries)
	}
	draft, err := db.CreateCatalogDraft(ctx, store.CatalogDraft{ID: newCatalogDraftID(), Source: "provider:oa", SourceURL: "https://api.openai.com/v1/models"}, entries, "req")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.DecideCatalogDraft(ctx, draft.ID, store.CatalogDecision{Approve: []int{1}}, "req"); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if m, ok := s.config.Load().ResolveModel("oa/new-model"); !ok || m == nil || len(m.Targets) != 1 || m.Targets[0].Model != "new-model" {
		t.Fatal("approved model not routable")
	}
	if _, ok := s.config.Load().ResolveModel("oa/other"); ok {
		t.Fatal("unapproved model routable after model review began")
	}
	// A gateway clock behind the database's must not delay an approval the
	// database already applied (it did, for the length of the skew).
	if !s.config.Load().CatalogModelApproved("oa", "new-model", time.Now().Add(-time.Hour)) {
		t.Fatal("approval in effect only by the gateway clock")
	}
	latest, err := db.LatestCatalogApprovals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gone := catalogModelDiff("oa", catalogSnapshot{}, latest)
	if len(gone) != 1 || gone[0].Change != "removed" {
		t.Fatalf("removed model %+v", gone)
	}
	off := *s.config.Load()
	off.Features = map[string]bool{}
	for k, v := range s.config.Load().Features {
		off.Features[k] = v
	}
	off.Features["catalog_review"] = false
	if _, ok := off.ResolveModel("oa/other"); !ok {
		t.Fatal("flag off keeps wildcard behavior")
	}
}

func TestCatalogReviewAuthorizationAndFlag(t *testing.T) {
	s, cookie := adminFixture(t)
	s.config.Load().Features["catalog_review"] = false
	if got := adminGet(s, "/api/v1/admin/catalog/drafts", cookie); got.Code != 404 {
		t.Fatalf("flag off %d", got.Code)
	}
	for _, role := range []string{"operator", "user", "team_admin", "team_viewer"} {
		for _, path := range []string{"GET /api/admin/catalog/drafts", "POST /api/admin/catalog/drafts", "POST /api/admin/catalog/drafts/{id}/decisions", "GET /api/admin/catalog/archive"} {
			if consoleRouteAllowed(role, &http.Request{Pattern: path}) {
				t.Fatalf("%s may %s", role, path)
			}
		}
	}
	if !consoleRouteAllowed("viewer", &http.Request{Pattern: "GET /api/admin/catalog/archive"}) || consoleRouteAllowed("viewer", &http.Request{Pattern: "POST /api/admin/catalog/drafts/{id}/decisions"}) {
		t.Fatal("viewer reads, never decides")
	}
	if _, ok := organizationAdminRoutes["POST /api/admin/catalog/drafts/{id}/decisions"]; ok {
		t.Fatal("catalog approval is gateway-wide")
	}
	_ = strconv.Itoa
}
