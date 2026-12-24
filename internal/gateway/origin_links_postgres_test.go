package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// originUpstream answers chat, embeddings and moderations with usage; a
// chat whose prompt says TOO-LONG on the primary model is refused as a
// context-window overflow, so the semantic fallback answers it.
func originUpstream(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Model string          `json:"model"`
			Input json.RawMessage `json:"input"`
		}
		_ = json.Unmarshal(raw, &in)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models"):
			_, _ = w.Write([]byte(`{"data":[{"id":"discovered-model","supported_parameters":["max_tokens"]},{"id":"inactive-model","active":false}]}`))
		case strings.HasSuffix(r.URL.Path, "/embeddings"):
			var inputs []string
			if json.Unmarshal(in.Input, &inputs) != nil {
				inputs = []string{""}
			}
			data := []any{}
			for i := range inputs {
				data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": []float64{1, float64(i + 1), 0.5}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "model": in.Model, "data": data, "usage": map[string]int{"prompt_tokens": 4, "total_tokens": 4}})
		case strings.HasSuffix(r.URL.Path, "/moderations"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "modr", "model": in.Model, "results": []any{map[string]any{"flagged": false, "categories": map[string]bool{}, "category_scores": map[string]float64{}}}, "usage": map[string]int{"prompt_tokens": 4, "total_tokens": 4}})
		default:
			if in.Model == "upstream-model" && strings.Contains(string(raw), "TOO-LONG") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"context_length_exceeded","message":"maximum context length exceeded"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": in.Model, "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "simple"}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// originLab is the two-organization lab with labelled traffic, priced
// models for every helper and the session Playground.
func newOriginLab(t *testing.T) *tenantLab {
	t.Helper()
	l := newTenantLab(t, originUpstream(t))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"evals", evaltypes.EvaluationResultsFlag, evaltypes.EvaluationTracingFlag, "usage_valuation", "manual_price_catalog", "usage_analytics", "request_logs", "playground", "ask_ai", "semantic_fallbacks", "semantic_cache", "model_test"} {
			c.Features[f] = true
		}
		c.Keys[0].AllowedModels = []string{"*"}
		c.Models[0].ContextWindowFallback = "big"
		for _, m := range []struct{ id, upstream, capability string }{{"big", "big-model", "chat"}, {"clf", "clf-model", "chat"}, {"summ", "summ-model", "chat"}, {"emb", "emb-model", "embeddings"}, {"mod", "mod-model", "moderations"}} {
			c.Models = append(c.Models, config.Model{ID: m.id, Capabilities: []string{m.capability}, Targets: []config.Target{{Provider: "a", Model: m.upstream}}})
		}
		c.PriceBook = nil
		for _, model := range []string{"upstream-model", "big-model", "clf-model", "summ-model", "emb-model", "mod-model"} {
			c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: "a", ModelID: model, InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"})
		}
	})
	return l
}

// playground sends one request through the session route.
func playgroundSend(l *tenantLab, cookie, csrf, team, path, requestID, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/v1/admin/playground"+path, strings.NewReader(body))
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-CSRF-Token", csrf)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", requestID)
	r.Header.Set(playgroundTeamHeader, team)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

type originRow struct {
	origin, kind, parent, batch, team, org, principal, key, state, amount, reason string
	status                                                                        int
}

func originRowOf(l *tenantLab, requestID string) originRow {
	l.t.Helper()
	var o originRow
	if err := l.sql.QueryRow(context.Background(), `SELECT coalesce(e.origin,''),coalesce(e.helper_kind,''),coalesce(e.parent_request_id,''),coalesce(e.batch_id,''),e.team,coalesce(e.organization_id,''),e.principal,e.key_id,coalesce(v.state,''),coalesce(v.amount_usd::text,''),coalesce(v.reason,''),e.status
 FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id=$1`, requestID).Scan(&o.origin, &o.kind, &o.parent, &o.batch, &o.team, &o.org, &o.principal, &o.key, &o.state, &o.amount, &o.reason, &o.status); err != nil {
		l.t.Fatal(requestID, err)
	}
	return o
}

// requestContext is a client request of the Acme key, as a helper's call
// site sees it: its request ID on the span and its bearer header.
func requestContext(l *tenantLab, requestID string) (*http.Request, *config.Key) {
	span := telemetry.NewRoot("")
	span.RequestID = requestID
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", requestID)
	r = r.WithContext(context.WithValue(telemetry.ContextWithSpan(context.Background(), span), configContextKey{}, l.s.config.Load()))
	k := l.s.config.Load().Keys[0]
	return r, &k
}

// Origin links, on PostgreSQL with
// two organizations.
func TestOriginLinksPostgres(t *testing.T) {
	l := newOriginLab(t)
	ctx := context.Background()
	// --- decision 1: the session Playground ---
	chat := `{"model":"public","messages":[{"role":"user","content":"hi"}],"metadata":{"origin":"app"}}`
	if got := playgroundSend(l, l.acmeUser, l.acmeUserCSRF, l.acmeTeam, "/v1/chat/completions", "s3b-pg-acme", chat, "X-Gateway-Origin", "app"); got.Code != 200 {
		t.Fatal("playground", got.Code, got.Body.String())
	}
	pg := originRowOf(l, "s3b-pg-acme")
	if pg.origin != "playground" || pg.team != l.acmeTeam || pg.org != l.acme || pg.parent != "" || pg.key != "playground:"+l.acmeTeam+":"+pg.principal || pg.principal == "" || pg.state != "known" || !sameDecimal(pg.amount, "0.000011") {
		t.Fatalf("playground row %+v", pg)
	}
	if got := playgroundSend(l, l.globexUser, l.globexUserCSRF, l.globTeam, "/v1/chat/completions", "s3b-pg-globex", chat); got.Code != 200 {
		t.Fatal("playground globex", got.Code, got.Body.String())
	}
	if g := originRowOf(l, "s3b-pg-globex"); g.origin != "playground" || g.team != l.globTeam || g.org != l.globex {
		t.Fatalf("globex playground row %+v", g)
	}
	// Another organization's team, a missing team, a viewer's route
	// outside the list, and no CSRF are refused before any inference.
	for name, got := range map[string]*httptest.ResponseRecorder{
		"other organization": playgroundSend(l, l.acmeUser, l.acmeUserCSRF, l.globTeam, "/v1/chat/completions", "s3b-deny-1", chat),
		"org admin, other":   playgroundSend(l, l.orgAdmin, l.orgAdminCSRF, l.globTeam, "/v1/chat/completions", "s3b-deny-2", chat),
		"unknown team":       playgroundSend(l, l.acmeUser, l.acmeUserCSRF, "team_missing", "/v1/chat/completions", "s3b-deny-3", chat),
		"stateful route":     playgroundSend(l, l.acmeUser, l.acmeUserCSRF, l.acmeTeam, "/v1/batches", "s3b-deny-4", `{}`),
		"no csrf":            playgroundSend(l, l.acmeUser, "", l.acmeTeam, "/v1/chat/completions", "s3b-deny-5", chat),
	} {
		if got.Code < 400 || got.Code >= 500 {
			t.Fatalf("%s: %d %s", name, got.Code, got.Body.String())
		}
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id LIKE 's3b-deny-%'`); n != 0 {
		t.Fatalf("a refused playground request reached inference (%d rows)", n)
	}
	// The organization admin may send as a team of its organization.
	if got := playgroundSend(l, l.orgAdmin, l.orgAdminCSRF, l.acmeTeam, "/v1/chat/completions", "s3b-pg-orgadmin", chat); got.Code != 200 {
		t.Fatal("org admin playground", got.Code, got.Body.String())
	}
	if g := originRowOf(l, "s3b-pg-orgadmin"); g.origin != "playground" || g.org != l.acme {
		t.Fatalf("org admin playground row %+v", g)
	}
	// The global administrator may send as any team.
	if got := playgroundSend(l, l.admin, l.csrf, l.globTeam, "/v1/chat/completions", "s3b-pg-admin", chat); got.Code != 200 {
		t.Fatal("admin playground", got.Code, got.Body.String())
	}
	if g := originRowOf(l, "s3b-pg-admin"); g.origin != "playground" || g.org != l.globex {
		t.Fatalf("admin playground row %+v", g)
	}
	// A typed key claiming playground, in a header and a body field, is app.
	if got := l.send(testToken, "POST", "/v1/chat/completions", "s3b-claimed", `{"model":"public","messages":[{"role":"user","content":"hi"}],"metadata":{"origin":"playground"}}`); got.Code != 200 {
		t.Fatal("claimed", got.Code, got.Body.String())
	}
	if g := originRowOf(l, "s3b-claimed"); g.origin != "app" {
		t.Fatalf("a client-claimed origin was kept: %+v", g)
	}

	// --- decision 2: fallback attempts and batch lines ---
	if got := l.send(testToken, "POST", "/v1/chat/completions", "s3b-fb", `{"model":"public","messages":[{"role":"user","content":"TOO-LONG"}]}`); got.Code != 200 {
		t.Fatal("fallback", got.Code, got.Body.String())
	}
	parent, attempt := originRowOf(l, "s3b-fb"), originRowOf(l, "s3b-fb.fallback")
	if parent.origin != "app" || parent.parent != "" || attempt.origin != "app" || attempt.parent != "s3b-fb" || attempt.team != l.acmeTeam || attempt.org != l.acme || attempt.state != "known" || !sameDecimal(attempt.amount, "0.000011") {
		t.Fatalf("fallback rows: parent %+v attempt %+v", parent, attempt)
	}
	// The attempt keeps a playground caller's origin.
	if got := playgroundSend(l, l.acmeUser, l.acmeUserCSRF, l.acmeTeam, "/v1/chat/completions", "s3b-pg-fb", `{"model":"public","messages":[{"role":"user","content":"TOO-LONG"}]}`); got.Code != 200 {
		t.Fatal("playground fallback", got.Code, got.Body.String())
	}
	if a := originRowOf(l, "s3b-pg-fb.fallback"); a.origin != "playground" || a.parent != "s3b-pg-fb" || a.org != l.acme {
		t.Fatalf("playground fallback attempt %+v", a)
	}
	bctx, _ := requestContext(l, "")
	k := l.s.config.Load().Keys[0]
	_ = l.s.executeBatchItem(bctx.Context(), store.Batch{ID: "batch_s3b", Endpoint: "/v1/chat/completions", TeamID: l.acmeTeam, KeyID: k.ID}, &k, store.BatchItem{BatchID: "batch_s3b", Line: 1, Body: json.RawMessage(`{"model":"public","messages":[{"role":"user","content":"line"}]}`)})
	if b := originRowOf(l, "batch.batch_s3b.1"); b.origin != "app" || b.batch != "batch_s3b" || b.parent != "" || b.org != l.acme || b.state != "known" {
		t.Fatalf("batch line %+v", b)
	}

	// --- decision 3: every helper sub-kind, billed to the team ---
	r, key := requestContext(l, "s3b-helper")
	if _, _, err := l.s.checkModeration(r.Context(), config.Guardrail{ID: "mod", Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}, "hello", key, "s3b-helper.guardrail"); err != nil {
		t.Fatal("moderation", err)
	}
	_, _ = l.s.classifyTier(r.Context(), key, &config.Model{ID: "auto", AutoRoute: &config.AutoRoute{Strategy: "complexity", Default: "public", Classifier: &config.ComplexityClassifier{Model: "clf"}}}, "how hard is this", "s3b-helper.classifier")
	semantic := &config.Model{ID: "semantic", AutoRoute: &config.AutoRoute{EmbeddingModel: "emb", Default: "public", Routes: []config.AutoRouteRoute{{Name: "r1", Target: "public", Utterances: []string{"alpha", "beta"}}}}}
	_ = l.s.decideAutoRoute(r.Context(), l.s.config.Load(), key, semantic, promptInput("alpha question", nil, "s3b-helper"))
	if _, ok := l.s.summarize(r, key, "public", &config.ContextOverflowPolicy{SummarizeModel: "summ"}, "user: a\nassistant: b"); !ok {
		t.Fatal("summary failed")
	}
	entries := 16
	if _, _, err := l.s.rankTools(r.Context(), r, key, "find a tool", []toolDoc{{ServerID: "srv", Tool: "lookup", Description: "looks things up"}}, config.MCPToolSearchConfig{Mode: config.MCPToolSearchEmbedding, EmbeddingModel: "emb", MaxResults: 5, MaxEmbeddingInputs: 8, CacheEntries: &entries}); err != nil {
		t.Fatal("tool search", err)
	}
	if _, ok := l.s.embedTexts(httptest.NewRecorder(), r, "emb", []string{"a chunk"}, nil); !ok {
		t.Fatal("vector store embedding failed")
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h", EmbeddingModel: "emb"}
	})
	if got := l.send(testToken, "POST", "/v1/chat/completions", "s3b-cache", `{"model":"public","messages":[{"role":"user","content":"cache me"}]}`); got.Code != 200 {
		t.Fatal("cache", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Models[0].SemanticCache = nil })
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/ask", `{"question":"how many requests?","model":"public"}`); got.Code != 200 {
		t.Fatal("m7 ai", got.Code, got.Body.String())
	}
	// m7 ai never bills a team the asker may not use.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/ask", `{"question":"how many requests?","model":"public","team":"`+l.globTeam+`"}`); got.Code != 403 {
		t.Fatal("m7 ai as another organization's team", got.Code, got.Body.String())
	}
	// (Topics' own calls and a comparison summary's call are helper calls
	// too: TestTopicHelperCallsPostgres in ee/topicsapi and
	// TestSummaryHelperCallPostgres in ee/evals.)
	// Improve's call (prompt_improve).
	if rec := l.s.improveChat(r.Context(), key, "s3b-helper", "s3b-helper.prompt_improve", "public", "a prompt"); rec.Code != 200 {
		t.Fatal("improve", rec.Code, rec.Body.String())
	}
	// An administrator's model test is a helper call with no team.
	var test struct {
		RequestID string `json:"request_id"`
	}
	if got := l.asAdmin("POST", "/api/v1/admin/models/public/test", ``); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &test) != nil {
		t.Fatal("model test", got.Code, got.Body.String())
	}
	if mt := originRowOf(l, test.RequestID); mt.origin != "helper" || mt.kind != "model_test" || mt.team != "" || mt.parent == "" {
		t.Fatalf("model test row %+v", mt)
	}

	want := map[string]string{"guardrail": "s3b-helper.guardrail", "classifier": "s3b-helper.classifier", "summary": "s3b-helper.summary", "tool_search": "s3b-helper.tool-search", "vector_store": "s3b-helper.e0", "cache_embedding": "s3b-cache.cache", "prompt_improve": "s3b-helper.prompt_improve"}
	for kind, id := range want {
		h := originRowOf(l, id)
		wantParent := strings.SplitN(id, ".", 2)[0]
		// The moderation provider omits usage. Its priced call estimates the
		// token counts, while the other helpers have measured usage.
		priced := h.state == "known" && h.amount != ""
		if kind == "guardrail" {
			priced = h.state == "estimated" && h.reason == "token_count_estimate" && sameDecimal(h.amount, "0.000004")
		}
		if h.origin != "helper" || h.kind != kind || h.parent != wantParent || h.team != l.acmeTeam || h.org != l.acme || !priced {
			t.Fatalf("%s row %+v", kind, h)
		}
	}
	// The router's two embeddings: the index build and the query.
	if n := l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id IN ('s3b-helper.route-index','s3b-helper.route') AND e.helper_kind='classifier' AND e.parent_request_id='s3b-helper' AND e.organization_id=$1 AND v.state='known'`, l.acme); n != 2 {
		t.Fatalf("route embeddings: %d known classifier rows", n)
	}
	var askOrg, askKind, askState string
	if err := l.sql.QueryRow(ctx, `SELECT coalesce(e.organization_id,''),coalesce(e.helper_kind,''),coalesce(v.state,'') FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.key_id='console-ask-ai' AND e.team=$1`, l.acmeTeam).Scan(&askOrg, &askKind, &askState); err != nil {
		t.Fatal("m7 ai row", err)
	}
	if askOrg != l.acme || askKind != "ask_ai" || askState != "known" {
		t.Fatalf("m7 ai row: org %q kind %q state %q", askOrg, askKind, askState)
	}

	// --- reads: counts, Cost lines and isolation ---
	var report struct {
		Summary      store.Summary     `json:"summary"`
		ByOrigin     []store.Breakdown `json:"by_origin"`
		ByHelperKind []store.Breakdown `json:"by_helper_kind"`
	}
	got := adminGet(l.s, "/api/v1/admin/analytics?team="+l.acmeTeam, l.acmeUser)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil {
		t.Fatal("analytics", got.Code, got.Body.String())
	}
	clientRequests := l.count(`SELECT count(*) FROM gateway_usage_events WHERE team=$1 AND coalesce(origin,'app')<>'helper' AND parent_request_id IS NULL`, l.acmeTeam)
	calls := l.count(`SELECT count(*) FROM gateway_usage_events WHERE team=$1`, l.acmeTeam)
	if report.Summary.Requests != int64(clientRequests) || calls <= clientRequests {
		t.Fatalf("summary requests %d, client requests %d, calls %d", report.Summary.Requests, clientRequests, calls)
	}
	kinds := map[string]int64{}
	for _, b := range report.ByHelperKind {
		kinds[b.Name] = b.Requests
	}
	// The helper kinds whose calls the modules' own tests make.
	elsewhere := map[string]bool{"model_test": true, "topic_summary": true, "topic_naming": true, "topic_embedding": true, "experiment_summary": true}
	for _, kind := range store.HelperKinds {
		if kinds[kind] == 0 && !elsewhere[kind] {
			t.Fatalf("by_helper_kind misses %s: %+v", kind, report.ByHelperKind)
		}
	}
	var cost struct {
		ByOrigin     []store.ValuationBreakdown `json:"by_origin"`
		ByHelperKind []store.ValuationBreakdown `json:"by_helper_kind"`
	}
	got = adminGet(l.s, "/api/v1/admin/valuation?team="+l.acmeTeam, l.acmeUser)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &cost) != nil {
		t.Fatal("valuations", got.Code, got.Body.String())
	}
	spent := map[string]bool{}
	for _, b := range cost.ByHelperKind {
		spent[b.Name] = b.KnownAmountUSD != nil && b.Coverage.Known == b.Coverage.Events
		if b.Name == "guardrail" {
			spent[b.Name] = b.Coverage.Events == 1 && b.Coverage.Estimated == 1 && b.Coverage.Known == 0 &&
				b.Coverage.EstimatedAmountUSD != nil && sameDecimal(*b.Coverage.EstimatedAmountUSD, "0.000004")
		}
	}
	for _, kind := range store.HelperKinds {
		if !spent[kind] && !elsewhere[kind] {
			t.Fatalf("Cost has no known line for %s: %+v", kind, cost.ByHelperKind)
		}
	}
	// The helper filter narrows Cost to one sub-kind.
	got = adminGet(l.s, "/api/v1/admin/valuation?team="+l.acmeTeam+"&origin=helper&helper_kind=guardrail", l.acmeUser)
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &cost) != nil || len(cost.ByHelperKind) != 1 || cost.ByHelperKind[0].Name != "guardrail" {
		t.Fatal("helper filter", got.Code, got.Body.String())
	}
	if got = adminGet(l.s, "/api/v1/admin/valuation?team="+l.acmeTeam+"&helper_kind=guardrail", l.acmeUser); got.Code != 400 {
		t.Fatal("helper_kind without origin=helper", got.Code)
	}
	// Globex reads none of Acme's playground or helper rows.
	got = adminGet(l.s, "/api/v1/admin/analytics?team="+l.acmeTeam, l.globexUser)
	if got.Code != 403 {
		t.Fatal("globex read acme analytics", got.Code)
	}
	got = adminGet(l.s, "/api/v1/admin/analytics?team="+l.globTeam, l.globexUser)
	report.ByHelperKind = nil
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil || len(report.ByHelperKind) != 0 {
		t.Fatal("globex analytics", got.Code, got.Body.String())
	}
	for _, o := range report.ByOrigin {
		if o.Name == "helper" {
			t.Fatalf("globex sees helper calls: %+v", report.ByOrigin)
		}
	}
	t.Run("session Playground without evaluation tracing", func(t *testing.T) {
		userID, secret := l.user(`{"name":"Playground read-only","role":"team_admin","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
		customRoles := config.CustomRolesConfig{
			Roles:    []config.CustomRole{{ID: "playground-readonly", Name: "Read only", BaseRole: "team_admin", Permissions: []string{"session:read", "config:read"}}},
			Bindings: []config.CustomRoleBinding{{UserID: userID, RoleID: "playground-readonly"}},
		}
		if err := l.db.EnsureCustomRoleBase(ctx, customRoles); err != nil {
			t.Fatal(err)
		}
		editLiveConfig(l.s, func(c *config.Config) {
			c.Features[evaltypes.EvaluationTracingFlag] = false
			c.Features["custom_roles"] = true
			c.CustomRoles = customRoles
			c.Features["team_policy_enforcement"] = true
			c.TeamPolicies = []config.TeamPolicy{{Team: l.acmeTeam, AllowedModels: []string{"public"}, Scopes: []string{"route:chat", "route:models"}}}
		})
		send := func(cookie, csrf, id, body string, status int, code string) {
			t.Helper()
			got := playgroundSend(l, cookie, csrf, l.acmeTeam, "/v1/chat/completions", id, body)
			var answer struct {
				Error struct{ Code string }
			}
			if got.Code != status || json.Unmarshal(got.Body.Bytes(), &answer) != nil || answer.Error.Code != code {
				t.Fatalf("%s: status %d, body %s", id, got.Code, got.Body.String())
			}
		}
		send(l.acmeUser, l.acmeUserCSRF, "pg-community", chat, 200, "")
		l.s.awaitAfterResponse(ctx)
		if row := originRowOf(l, "pg-community"); row.origin != "" || row.team != l.acmeTeam ||
			row.org != l.acme || row.principal == "" || row.state != "known" || !sameDecimal(row.amount, "0.000011") {
			t.Fatalf("ordinary team request: %+v", row)
		}

		send(l.acmeUser, l.acmeUserCSRF, "pg-policy", strings.Replace(chat, `"public"`, `"big"`, 1), 403, "model_forbidden")
		readonly, readonlyCSRF := l.login(secret)
		send(readonly, readonlyCSRF, "pg-no-permission", chat, 403, "role_forbidden")

		var catalog struct {
			Team   string
			Models []playgroundModelOption
		}
		path := "/api/v1/admin/playground/catalog"
		got := adminGet(l.s, path, l.acmeUser)
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &catalog) != nil ||
			catalog.Team != l.acmeTeam || len(catalog.Models) != 1 ||
			catalog.Models[0].Alias != "public" || catalog.Models[0].Provider != "a" ||
			catalog.Models[0].Model != "upstream-model" {
			t.Fatalf("team catalog: %d %s", got.Code, got.Body.String())
		}
		if got := adminGet(l.s, path+"?team="+l.globTeam, l.acmeUser); got.Code != 403 {
			t.Fatalf("other organization's catalog: %d %s", got.Code, got.Body.String())
		}
		if got := adminGet(l.s, path, readonly); got.Code != 403 {
			t.Fatalf("catalog without playground:use: %d %s", got.Code, got.Body.String())
		}

		editLiveConfig(l.s, func(c *config.Config) {
			c.Features["wildcard_aliases"] = true
			c.Features["provider_model_discovery"] = true
			c.TeamPolicies[0].AllowedModels = []string{"public", "lab/*"}
			c.Models = append(c.Models, config.Model{ID: "lab/*", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "*"}}})
		})
		got = adminGet(l.s, path, l.acmeUser)
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &catalog) != nil ||
			len(catalog.Models) != 2 || catalog.Models[1].Alias != "lab/*" {
			t.Fatalf("catalog before discovery: %d %s", got.Code, got.Body.String())
		}
		got = adminProviderRequest(l.s, http.MethodGet, path+"?team="+l.acmeTeam+"&discover_provider=a", l.acmeUser, l.acmeUserCSRF, "")
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &catalog) != nil ||
			len(catalog.Models) != 3 || catalog.Models[2].Alias != "lab/discovered-model" ||
			catalog.Models[2].Model != "discovered-model" || !slices.Equal(catalog.Models[2].Parameters, []string{"max_tokens"}) {
			t.Fatalf("discovered team catalog: %d %s", got.Code, got.Body.String())
		}

		editLiveConfig(l.s, func(c *config.Config) { c.Features["playground"] = false })
		send(l.acmeUser, l.acmeUserCSRF, "pg-disabled", chat, 404, "feature_disabled")
		if got := adminGet(l.s, path, l.acmeUser); got.Code != 404 {
			t.Fatalf("disabled catalog: %d %s", got.Code, got.Body.String())
		}
	})

}

func TestPlaygroundSessionRequiresTeamPolicyPostgres(t *testing.T) {
	l := newOriginLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["team_policy_enforcement"] = true
		c.Features["team_policy_management"] = true
		c.Features["a2a_agents"] = true
		c.Features["mcp_registry"] = true
		c.Features["mcp_execution"] = true
		c.TeamPolicies = []config.TeamPolicy{
			{Team: l.globTeam, AllowedModels: []string{"public"}, Scopes: []string{"route:models"}},
		}
	})
	const base = "/api/v1/admin/playground"
	for _, empty := range []bool{false, true} {
		name := "missing"
		if empty {
			name = "empty"
			editLiveConfig(l.s, func(c *config.Config) {
				c.TeamPolicies = append(c.TeamPolicies, config.TeamPolicy{
					Team: l.acmeTeam, AllowedModels: []string{"public"}, Scopes: []string{"route:models"},
				})
			})
			w := l.asAdmin("PUT", "/api/v1/admin/teams/"+l.acmeTeam+"/policy",
				`{"version":`+l.teamVersion(l.acmeTeam)+`,"allowed_models":[],"scopes":[]}`)
			if w.Code != http.StatusOK {
				t.Fatalf("save empty override: %d %s", w.Code, w.Body.String())
			}
		}
		t.Run(name, func(t *testing.T) {
			w := adminGet(l.s, base+"/catalog", l.admin)
			var body struct {
				Team  string
				Teams []struct{ ID string }
				Error struct{ Code string }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil ||
				w.Code != http.StatusForbidden || body.Error.Code != "team_policy_required" ||
				body.Team != l.acmeTeam || len(body.Teams) != 2 ||
				body.Teams[0].ID != l.acmeTeam || body.Teams[1].ID != l.globTeam {
				t.Fatalf("catalog: %d %s", w.Code, w.Body.String())
			}
			for _, route := range []struct{ method, path string }{
				{"POST", "/v1/chat/completions"},
				{"GET", "/a2a/agent/.well-known/agent-card.json"},
				{"POST", "/v1/mcp/servers/reference/tools/call"},
			} {
				r := httptest.NewRequest(route.method, base+route.path, nil)
				r.Header.Set("Cookie", l.admin)
				r.Header.Set("X-CSRF-Token", l.csrf)
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set(playgroundTeamHeader, l.acmeTeam)
				w := httptest.NewRecorder()
				l.s.Handler().ServeHTTP(w, r)
				if w.Code != http.StatusForbidden || problemCode(w) != "team_policy_required" {
					t.Errorf("%s %s: %d %s", route.method, route.path, w.Code, w.Body.String())
				}
			}
		})
	}
	if w := adminGet(l.s, base+"/catalog?team="+l.globTeam, l.admin); w.Code != http.StatusOK {
		t.Fatalf("switch to a team with a policy: %d %s", w.Code, w.Body.String())
	}
}

func TestPlaygroundCatalogDiscoveryRequiresCSRF(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(c *config.Config) { c.Features["playground"] = true })
	const path = "/api/v1/admin/playground/catalog"
	if got := adminGet(s, path, cookie); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("local catalog should reach the storage check: %d %s", got.Code, got.Body.String())
	}
	if got := adminGet(s, path+"?discover_provider=a", cookie); got.Code != http.StatusForbidden ||
		!strings.Contains(got.Body.String(), "CSRF check failed") {
		t.Fatalf("discovery without CSRF: %d %s", got.Code, got.Body.String())
	}
}

func TestPlaygroundSessionEndpointMethods(t *testing.T) {
	for _, tc := range []struct {
		method string
		route  string
		allow  bool
	}{
		{"POST", "v1/images/edits", true},
		{"GET", "v1/images/edits", false},
		{"POST", "v1beta/interactions", true},
		{"GET", "v1beta/interactions/int_gw1.part.signature", true},
		{"POST", "v1beta/interactions/int_gw1.part.signature/cancel", true},
		{"DELETE", "v1beta/interactions/int_gw1.part.signature", false},
		{"POST", "v1beta/interactions/int_gw1.part.signature/delete", false},
		{"POST", "a2a/reviewer", true},
		{"GET", "a2a/reviewer/.well-known/agent-card.json", true},
		{"GET", "a2a/reviewer/.well-known/agent.json", false},
		{"GET", "v1/mcp/servers/reference/tools", true},
		{"POST", "v1/mcp/servers/reference/tools/call", true},
		{"POST", "v1/mcp/servers/reference/mcp", false},
		{"POST", "v1/mcp/servers/reference/tools/../call", false},
		{"POST", "v1/mcp/servers/../tools/call", false},
		{"POST", "v1/mcp/servers/%2e%2e/tools/call", false},
		{"GET", "v1beta/interactions/../cancel", false},
		{"GET", "v1/files/report", false},
	} {
		if got := playgroundSessionRoute(tc.method, tc.route); got != tc.allow {
			t.Errorf("%s %s = %t, want %t", tc.method, tc.route, got, tc.allow)
		}
	}
}

func TestPlaygroundAgentSessionIsolationPostgres(t *testing.T) {
	l := newOriginLab(t)
	seen := make(chan http.Header, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"Reviewer","capabilities":{"streaming":false}}`))
	}))
	t.Cleanup(upstream.Close)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["a2a_agents"] = true
		c.Agents = []config.Agent{{ID: "reviewer", Name: "Reviewer", URL: upstream.URL, Teams: []string{l.acmeTeam}}}
	})
	const path = "/api/v1/admin/playground/a2a/reviewer/.well-known/agent-card.json"
	const traceparent = "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"
	send := func(path, cookie, csrf, team string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set(playgroundTeamHeader, team)
		r.Header.Set("X-Request-Id", "playground-card-isolation")
		r.Header.Set("traceparent", traceparent)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		cookie string
		csrf   string
		team   string
		status int
	}{
		{l.acmeUser, "", l.acmeTeam, 403},
		{l.globexUser, l.globexUserCSRF, l.acmeTeam, 403},
		{l.globexUser, l.globexUserCSRF, l.globTeam, 404},
	} {
		if got := send(path, tc.cookie, tc.csrf, tc.team); got.Code != tc.status {
			t.Fatalf("denied card status: got %d want %d", got.Code, tc.status)
		}
	}
	if len(seen) != 0 {
		t.Fatal("a refused card read reached the upstream")
	}
	if got := send(path, l.acmeUser, l.acmeUserCSRF, l.acmeTeam); got.Code != 200 ||
		!strings.Contains(got.Body.String(), "Reviewer") {
		t.Fatalf("authorized card status: %d %s", got.Code, got.Body)
	}
	select {
	case headers := <-seen:
		if headers.Get("X-Request-Id") != "playground-card-isolation" ||
			!strings.HasPrefix(headers.Get("traceparent"), "00-0123456789abcdef0123456789abcdef-") ||
			headers.Get("Cookie") != "" || headers.Get("X-CSRF-Token") != "" {
			t.Fatal("the upstream request did not preserve only its correlation headers")
		}
	default:
		t.Fatal("the card handler did not reach the upstream")
	}
	for _, tc := range []struct {
		cookie, team string
		visible      bool
	}{
		{l.acmeUser, l.acmeTeam, true},
		{l.globexUser, l.globTeam, false},
	} {
		w := send("/api/v1/admin/playground/catalog?team="+tc.team, tc.cookie, "", tc.team)
		var catalog struct {
			Agents []playgroundTarget `json:"agents"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &catalog) != nil {
			t.Fatalf("catalog failed: %d %s", w.Code, w.Body)
		}
		if listed := slices.ContainsFunc(catalog.Agents, func(a playgroundTarget) bool { return a.ID == "reviewer" }); listed != tc.visible {
			t.Fatalf("agent visibility for team %s = %t, want %t", tc.team, listed, tc.visible)
		}
	}
}

func TestPlaygroundMCPDirectSessionPostgres(t *testing.T) {
	l := newOriginLab(t)
	received := make(chan string, 12)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if json.NewDecoder(r.Body).Decode(&call) != nil {
			w.WriteHeader(400)
			return
		}
		if r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
			t.Error("MCP request missing correlation")
		}
		var result json.RawMessage
		switch call.Method {
		case "initialize":
			result = json.RawMessage(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{}}}`)
		case "notifications/initialized":
			w.WriteHeader(202)
			return
		case "tools/list":
			result = json.RawMessage(`{"tools":[{"name":"lookup","inputSchema":{"type":"object","required":["query"],"properties":{"query":{"type":"string"}}}}]}`)
		case "tools/call":
			if !strings.Contains(string(call.Params), `"query":"roadmap"`) {
				t.Error("expected the supplied tool arguments")
			}
			result = json.RawMessage(`{"content":[{"type":"text","text":"MCP session result"}]}`)
		default:
			t.Errorf("unexpected MCP method %q", call.Method)
			w.WriteHeader(400)
			return
		}
		select {
		case received <- call.Method:
		default:
			t.Error("too many MCP requests")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": result})
	}))
	t.Cleanup(upstream.Close)
	l.s.base.MCPExecution = config.MCPExecutionConfig{
		ProtocolVersion:   "2025-11-25",
		AllowedOrigins:    []string{upstream.URL},
		AllowLoopbackHTTP: true,
		Servers: []config.MCPExecutionServer{{
			ID:          "reference",
			EndpointURL: upstream.URL,
			Tools:       []config.MCPToolGrant{{Name: "lookup", AllowedTeamIDs: []string{l.acmeTeam}}},
		}},
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["mcp_registry"], c.Features["mcp_execution"] = true, true
		c.MCP = []config.MCPServer{{ID: "reference", Name: "Reference", URL: upstream.URL, Transport: "streamable_http"}}
	})
	const path = "/api/v1/admin/playground/v1/mcp/servers/reference/tools"
	request := func(method, suffix, cookie, csrf, team, id, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path+suffix, strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set(playgroundTeamHeader, team)
		r.Header.Set("X-Request-Id", id)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(mcpExecutionRecorder{w}, r)
		return w
	}
	if w := request("GET", "", l.globexUser, l.globexUserCSRF, l.globTeam, "pg-mcp-other", ""); w.Code != 404 || len(received) != 0 {
		t.Fatalf("another team's discovery reached MCP: %d", w.Code)
	}
	if w := request("GET", "", l.acmeUser, l.acmeUserCSRF, l.acmeTeam, "pg-mcp-list", ""); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `"name":"lookup"`) {
		t.Fatalf("MCP listing failed: %d %s", w.Code, w.Body)
	}
	if w := request("POST", "/call", l.acmeUser, l.acmeUserCSRF, l.acmeTeam, "pg-mcp-call", `{"name":"lookup","arguments":{"query":"roadmap"}}`); w.Code != 200 ||
		!strings.Contains(w.Body.String(), "MCP session result") {
		t.Fatalf("MCP call failed: %d %s", w.Code, w.Body)
	}
	if row := originRowOf(l, "pg-mcp-call"); row.origin != "playground" || row.team != l.acmeTeam || row.org != l.acme {
		t.Fatalf("incorrect MCP execution attribution: %+v", row)
	}
}
