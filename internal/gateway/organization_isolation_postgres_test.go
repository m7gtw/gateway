package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Organization isolation in multi-tenant mode (organization_admins).
// Each test runs two organizations, Acme and Globex, with an organization
// admin of Acme, a team administrator in each organization, one key per
// organization and a W3C trace both organizations' requests share. Every
// check is made as the other organization's sessions and keys.

const (
	globexToken  = "gw_globex_team_token_with_enough_entropy"
	sharedTrace  = "5bf92f3577b34da6a3ce929d0e0e4736"
	sharedParent = "00-" + sharedTrace + "-00f067aa0ba902b7-01"
)

type tenantLab struct {
	*orgAdminLab
	orgAdmin, orgAdminCSRF     string // organization admin of Acme
	acmeUser, acmeUserCSRF     string // team administrator of the Acme team
	globexUser, globexUserCSRF string // team administrator of the Globex team
}

// newTenantLab builds the two organizations. The YAML key "test"
// (testToken) belongs to the Acme team, the key "globex" (globexToken) to
// the Globex team.
func newTenantLab(t *testing.T, upstream string) *tenantLab {
	t.Helper()
	l := &tenantLab{orgAdminLab: newOrgAdminLabWith(t, upstream)}
	hash := sha256.Sum256([]byte(globexToken))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Keys[0].Team = l.acmeTeam
		c.Keys = append(c.Keys, config.Key{ID: "globex", Principal: "globex-app", Kind: "service_account", Team: l.globTeam, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	})
	_, secret := l.user(`{"name":"Acme admin","role":"org_admin","organization_id":"` + l.acme + `"}`)
	l.orgAdmin, l.orgAdminCSRF = l.login(secret)
	_, secret = l.user(`{"name":"Acme member","role":"team_admin","organization_id":"` + l.acme + `","team_ids":["` + l.acmeTeam + `"]}`)
	l.acmeUser, l.acmeUserCSRF = l.login(secret)
	_, secret = l.user(`{"name":"Globex member","role":"team_admin","organization_id":"` + l.globex + `","team_ids":["` + l.globTeam + `"]}`)
	l.globexUser, l.globexUserCSRF = l.login(secret)
	return l
}

// send makes one inference call with the shared trace.
func (l *tenantLab) send(token, method, path, requestID, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("traceparent", sharedParent)
	if requestID != "" {
		r.Header.Set("X-Request-Id", requestID)
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	l.s.awaitAfterResponse(context.Background())
	return w
}

func (l *tenantLab) count(query string, args ...any) int {
	l.t.Helper()
	var n int
	if err := l.sql.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		l.t.Fatal(query, err)
	}
	return n
}

func (l *tenantLab) waitFor(what string, done func() bool) {
	l.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			l.t.Fatal("timed out waiting for", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// recordingUpstream answers chat completions with the question echoed,
// judge calls (response_format set) with a passing verdict, and Responses
// creates with a stored response. It records every judge prompt and
// counts Responses calls.
type recordingUpstream struct {
	mu        sync.Mutex
	judged    []string
	responses int
}

func (u *recordingUpstream) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/responses") {
			u.mu.Lock()
			u.responses++
			u.mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"resp_globex_upstream","object":"response","created_at":1,"status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
			return
		}
		var in struct {
			Messages       []map[string]any `json:"messages"`
			ResponseFormat json.RawMessage  `json:"response_format"`
		}
		_ = json.Unmarshal(raw, &in)
		content := "answer"
		if len(in.ResponseFormat) > 0 {
			u.mu.Lock()
			u.judged = append(u.judged, string(raw))
			u.mu.Unlock()
			content = `{"explanation":"looks right","score":1}`
		} else if len(in.Messages) > 0 {
			content = "answer to " + textOf(in.Messages[len(in.Messages)-1]["content"])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": "upstream-model", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": content}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (u *recordingUpstream) judgedText() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return strings.Join(u.judged, "\n")
}

// A client-chosen X-Request-Id is shared by two organizations. Acme's live
// evaluation rule must never judge, score or show Globex's captured
// conversation, and Acme's own capture still gets judged. The backfill
// reads the facts of the capture's own team's request.
func TestOrganizationIsolationEvalCapturePostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	t.Setenv("TEST_EVAL_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_EVAL_ENCRYPTION_KEY"
		for _, f := range []string{"evals", "eval_capture", "durable_usage"} {
			c.Features[f] = true
		}
		c.Models = append(c.Models, config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
	})
	for team, session := range map[string][2]string{l.acmeTeam: {l.acmeUser, l.acmeUserCSRF}, l.globTeam: {l.globexUser, l.globexUserCSRF}} {
		if got := l.do(session[0], session[1], "PUT", "/api/v1/admin/evals/capture-policies/"+team, `{"enabled":true,"sample_rate":1,"retention_days":7}`); got.Code != 200 {
			t.Fatal("capture policy", got.Code, got.Body.String())
		}
	}
	var ev store.EvalEvaluator
	if got := l.do(l.orgAdmin, l.orgAdminCSRF, "POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"copy","judge_model":"judge","prompt":"Repeat {{input}} and {{output}}","output":{"data_type":"boolean"}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ev) != nil {
		t.Fatal("evaluator", got.Code, got.Body.String())
	}
	_ = ev
	chat := func(token, requestID, question string) {
		t.Helper()
		if got := l.send(token, "POST", "/v1/chat/completions", requestID, `{"model":"public","messages":[{"role":"user","content":"`+question+`"}]}`); got.Code != 200 {
			t.Fatal(requestID, got.Code, got.Body.String())
		}
	}
	// Globex owns the capture of the shared request ID; Acme sends the
	// same ID afterwards.
	chat(globexToken, "shared-request", "Globex merger plan")
	l.waitFor("Globex capture", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_team_captures WHERE request_id='shared-request' AND team_id=$1`, l.globTeam) == 1
	})
	chat(testToken, "shared-request", "Acme question")
	// Since migration 199 each team keeps its own capture of a shared
	// request ID: Acme's is Acme's conversation.
	l.waitFor("Acme's own capture of the shared ID", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_team_captures WHERE request_id='shared-request' AND team_id=$1`, l.acmeTeam) == 1
	})
	chat(globexToken, "globex-only", "Globex only plan")
	l.waitFor("Globex-only capture", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_team_captures WHERE request_id='globex-only' AND team_id=$1`, l.globTeam) == 1
	})
	if got := adminGet(l.s, "/api/v1/admin/evals/scores?target_id=globex-only", l.orgAdmin); got.Code != 200 || strings.Contains(got.Body.String(), "globex-only") {
		t.Fatal("a score on Globex's capture", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/shared-request", l.orgAdmin); got.Code != 200 || strings.Contains(got.Body.String(), "Globex merger") || !strings.Contains(got.Body.String(), "Acme question") {
		t.Fatal("the organization admin's capture of the shared ID", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/globex-only", l.orgAdmin); got.Code != 404 {
		t.Fatal("another organization's capture must be 404", got.Code)
	}
}

// A team or organization administrator shares a vector store only with
// teams of its own organization; another organization's team answers
// like an unknown one. The global administrator and the single-tenant
// mode keep cross-team sharing.
func TestOrganizationIsolationVectorStoreSharingPostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["vector_stores"] = true
		c.Keys[1].Scopes = append(c.Keys[1].Scopes, "vector_store:read")
		c.Models = append(c.Models, config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "embedder"}}})
	})
	acmeSecond := l.team("Acme second", l.acme)
	var vs store.VectorStore
	if got := l.do(l.orgAdmin, l.orgAdminCSRF, "POST", "/api/admin/vector-stores", `{"team":"`+l.acmeTeam+`","name":"Acme docs","embedding_model":"embed"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &vs) != nil {
		t.Fatal("create", got.Code, got.Body.String())
	}
	share := func(cookie, csrf string, teams ...string) *httptest.ResponseRecorder {
		cur, err := l.db.GetVectorStore(context.Background(), vs.ID, store.VectorScope{All: true})
		if err != nil {
			t.Fatal(err)
		}
		list, _ := json.Marshal(teams)
		return l.do(cookie, csrf, "PUT", "/api/admin/vector-stores/"+vs.ID+"/sharing", `{"shared_with":`+string(list)+`,"version":`+strconv.FormatInt(cur.Version, 10)+`}`)
	}
	unknown := share(l.orgAdmin, l.orgAdminCSRF, "team_missing")
	if unknown.Code != 400 {
		t.Fatal("unknown team", unknown.Code, unknown.Body.String())
	}
	for name, session := range map[string][2]string{"organization admin": {l.orgAdmin, l.orgAdminCSRF}, "team admin": {l.acmeUser, l.acmeUserCSRF}} {
		got := share(session[0], session[1], l.globTeam)
		if got.Code != unknown.Code || got.Body.String() != unknown.Body.String() {
			t.Fatal(name, "shared with another organization's team", got.Code, got.Body.String())
		}
	}
	if got := adminGet(l.s, "/api/admin/vector-stores", l.globexUser); got.Code != 200 || strings.Contains(got.Body.String(), vs.ID) {
		t.Fatal("Globex sees Acme's store", got.Code, got.Body.String())
	}
	if got := l.send(globexToken, "GET", "/v1/vector_stores/"+vs.ID, "", ""); got.Code != 404 {
		t.Fatal("Globex key reads Acme's store", got.Code, got.Body.String())
	}
	// Inside the organization, sharing works.
	if got := share(l.orgAdmin, l.orgAdminCSRF, acmeSecond); got.Code != 200 {
		t.Fatal("share inside the organization", got.Code, got.Body.String())
	}
	// The global administrator is not confined, and its cross-organization
	// share does not block the owner's later edits that keep it.
	if got := share(l.admin, l.csrf, l.globTeam); got.Code != 200 {
		t.Fatal("global admin", got.Code, got.Body.String())
	}
	if got := share(l.orgAdmin, l.orgAdminCSRF, l.globTeam, acmeSecond); got.Code != 200 {
		t.Fatal("keeping the global admin's share", got.Code, got.Body.String())
	}
	globexSecond := l.team("Globex second", l.globex)
	if got := share(l.orgAdmin, l.orgAdminCSRF, l.globTeam, acmeSecond, globexSecond); got.Code != unknown.Code || got.Body.String() != unknown.Body.String() {
		t.Fatal("added another organization's team next to a kept one", got.Code, got.Body.String())
	}
	// Single-tenant mode: a team administrator shares across teams as before.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = false })
	if got := share(l.acmeUser, l.acmeUserCSRF, l.globTeam); got.Code != 200 {
		t.Fatal("single-tenant sharing", got.Code, got.Body.String())
	}
}

// The background responses summary of the durable usage view counts only
// the reader's team in multi-tenant mode.
func TestOrganizationIsolationDurableUsagePostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"durable_usage", "quota_background_responses", "responses_lifecycle", "openai_responses"} {
			c.Features[f] = true
		}
	})
	for i, team := range []string{l.acmeTeam, l.acmeTeam, l.globTeam, l.globTeam, l.globTeam} {
		key := map[bool]string{true: "test", false: "globex"}[team == l.acmeTeam]
		l.exec(`INSERT INTO gateway_background_responses(reservation_id,key_id,team_id,provider_id,connection,upstream_id,request_id,trace_id,expires_at,next_poll_at) VALUES($1,$2,$3,'a',$4,$5,$6,$7,now()+interval '1 hour',now()+interval '1 hour')`,
			"res-"+strconv.Itoa(i), key, team, strings.Repeat("a", 64), "resp_"+strconv.Itoa(i), "bg-"+strconv.Itoa(i), sharedTrace)
	}
	pending := func(cookie, query string) int64 {
		t.Helper()
		got := adminGet(l.s, "/api/admin/durable-usage"+query, cookie)
		var report store.DurableUsageReport
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil || report.Background == nil {
			t.Fatal("durable usage", got.Code, got.Body.String())
		}
		return report.Background.Pending
	}
	if n := pending(l.orgAdmin, "?team="+l.acmeTeam); n != 2 {
		t.Fatal("organization admin counts other organizations' background responses", n)
	}
	if n := pending(l.globexUser, ""); n != 3 {
		t.Fatal("Globex team admin", n)
	}
	if n := pending(l.admin, ""); n != 5 {
		t.Fatal("global admin", n)
	}
	// Single-tenant mode keeps the installation-wide summary.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = false })
	if n := pending(l.acmeUser, ""); n != 5 {
		t.Fatal("single-tenant summary", n)
	}
}

// The GitOps plan does not list another organization's rate policies to a
// team-scoped session in multi-tenant mode.
func TestOrganizationIsolationSourceOfTruthPostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"rate_limits", "rate_policy_management", "gitops_source_of_truth"} {
			c.Features[f] = true
		}
	})
	if got := l.putRate(l.admin, l.csrf, "globex-rpm", `{"id":"globex-rpm","subject":"team","subject_id":"`+l.globTeam+`","rpm":5}`); got.Code != 200 {
		t.Fatal("rate policy", got.Code, got.Body.String())
	}
	plan := func(cookie string) string {
		t.Helper()
		got := adminGet(l.s, "/api/admin/source-of-truth", cookie)
		if got.Code != 200 {
			t.Fatal("plan", got.Code, got.Body.String())
		}
		return got.Body.String()
	}
	for name, cookie := range map[string]string{"organization admin": l.orgAdmin, "team admin": l.acmeUser} {
		body := plan(cookie)
		var v SourceOfTruthPlan
		if strings.Contains(body, "globex-rpm") || json.Unmarshal([]byte(body), &v) != nil || v.Digest != "" || v.Version != 0 {
			t.Fatal(name, "sees another organization's rate policy or the control version", body)
		}
	}
	if !strings.Contains(plan(l.admin), "globex-rpm") {
		t.Fatal("global admin plan lost the policy")
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = false })
	if !strings.Contains(plan(l.acmeUser), "globex-rpm") {
		t.Fatal("single-tenant plan changed")
	}
}

// With signed response IDs on, a raw previous_response_id could name
// another organization's stored response in the shared provider account;
// in multi-tenant mode it answers 404 before the provider. A signed ID of
// another key answers 404 too. Single-tenant mode passes raw IDs as before.
func TestOrganizationIsolationResponsesContinuationPostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["openai_responses"], c.Features["responses_lifecycle"] = true, true
		c.Models[0].Capabilities = []string{"chat", "responses"}
	})
	created := l.send(globexToken, "POST", "/v1/responses", "globex-response", `{"model":"public","input":"Globex secret"}`)
	var resp struct {
		ID string `json:"id"`
	}
	if created.Code != 200 || json.Unmarshal(created.Body.Bytes(), &resp) != nil || !strings.HasPrefix(resp.ID, wrappedResponsePrefix) {
		t.Fatal("create", created.Code, created.Body.String())
	}
	calls := func() int {
		up.mu.Lock()
		defer up.mu.Unlock()
		return up.responses
	}
	before := calls()
	for _, prev := range []string{resp.ID, "resp_globex_upstream"} {
		got := l.send(testToken, "POST", "/v1/responses", "", `{"model":"public","input":"repeat","previous_response_id":"`+prev+`"}`)
		if got.Code != 404 || !strings.Contains(got.Body.String(), "response_not_found") {
			t.Fatal("Acme continued Globex's response", prev, got.Code, got.Body.String())
		}
	}
	if got := l.send(testToken, "POST", "/v1/responses/input_tokens", "", `{"model":"public","input":"repeat","previous_response_id":"resp_globex_upstream"}`); got.Code != 404 || !strings.Contains(got.Body.String(), "response_not_found") {
		t.Fatal("Acme counted Globex's response", got.Code, got.Body.String())
	}
	if calls() != before {
		t.Fatal("a refused continuation reached the provider")
	}
	// Globex continues its own response.
	if got := l.send(globexToken, "POST", "/v1/responses", "", `{"model":"public","input":"more","previous_response_id":"`+resp.ID+`"}`); got.Code != 200 {
		t.Fatal("own continuation", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = false })
	if got := l.send(testToken, "POST", "/v1/responses", "", `{"model":"public","input":"repeat","previous_response_id":"resp_globex_upstream"}`); got.Code != 200 {
		t.Fatal("single-tenant raw ID", got.Code, got.Body.String())
	}
}

// Regression for the chat answer cache: an answer cached for Acme is a
// hit for Acme's teams when the policy shares it within the organization,
// and never for Globex, even with the same question, alias and trace.
func TestOrganizationIsolationChatCachePostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	acmeSecond := l.team("Acme second", l.acme)
	secondToken := "gw_acme_second_token_with_enough_entropy"
	hash := sha256.Sum256([]byte(secondToken))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["semantic_cache"], c.Features["exact_chat_cache"], c.Features["chat_cache_cross_tenant"] = true, true, true
		c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h", Scope: "team", Share: "organization"}
		c.Keys = append(c.Keys, config.Key{ID: "acme-second", Principal: "acme-second", Kind: "service_account", Team: acmeSecond, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	})
	body := `{"model":"public","messages":[{"role":"user","content":"Acme quarterly numbers"}]}`
	state := func(token string) string {
		t.Helper()
		got := l.send(token, "POST", "/v1/chat/completions", "", body)
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		return got.Header().Get("X-Gateway-Cache")
	}
	if got := state(testToken); got != "miss" {
		t.Fatal("first", got)
	}
	// The answer is stored off the request path.
	l.waitFor("the cached answer", func() bool { return l.count(`SELECT count(*) FROM gateway_semantic_cache`) == 1 })
	if got := state(secondToken); got != "hit" {
		t.Fatal("the organization's other team", got)
	}
	if got := state(globexToken); got != "miss" {
		t.Fatal("another organization hit Acme's cached answer", got)
	}
}

// The same isolation when reads come from the analytics store (ClickHouse):
// request log pages, the analytics view and a trace read from the span
// copy show an organization admin only its organization's rows, before
// counting and paging, for a W3C trace both organizations share.
func TestOrganizationIsolationPostgresClickHouse(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	withClickHouse(t, l.s, clickhouseTestConfig(t))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"span_store", "request_journey", "analytics_store_usage", "analytics_store_request_logs", "analytics_store_spans"} {
			c.Features[f] = true
		}
	})
	l.s.spans = newSpanWriter(l.s, l.db, config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	for i := 0; i < 3; i++ {
		for token, prefix := range map[string]string{testToken: "ch-acme-", globexToken: "ch-globex-"} {
			if got := l.send(token, "POST", "/v1/chat/completions", prefix+strconv.Itoa(i), `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
				t.Fatal(got.Code, got.Body.String())
			}
		}
	}
	l.waitFor("the span queue", func() bool {
		return l.s.spans.snapshot().QueueDepth == 0 && l.count(`SELECT count(DISTINCT request_id) FROM gateway_spans WHERE trace_id=$1`, sharedTrace) == 6
	})
	drainCopy(t, l.s, l.db)
	ctx := context.Background()
	sink := classifiedSpanSink{l.s.analyticsStore.Spans()}
	if err := sink.k.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	// A waiting pass waits for every older transaction of the server to end
	// (other suites share it) and copies nothing: wait for it, bounded,
	// instead of taking it for a drained copy.
	waitDeadline := time.Now().Add(2 * time.Minute)
	for i := 0; ; i++ {
		p, err := l.db.CopySpansPass(ctx, sink, store.AnalyticsCopyOptions{BatchSize: 1000, GapSettle: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		if p.Waiting {
			if time.Now().After(waitDeadline) {
				t.Fatal("the span copy still waits for older transactions")
			}
			i--
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if !p.More && !p.Enabled && !p.Truncated {
			break
		}
		if i > 20 {
			t.Fatal("span copy did not drain")
		}
	}
	now := time.Now().UTC()
	window := "from=" + now.Add(-time.Hour).Format(time.RFC3339) + "&to=" + now.Add(time.Minute).Format(time.RFC3339)
	// The log page reads ClickHouse only while the copy is current; on a
	// loaded runner one drain can leave it behind and the page falls back to
	// PostgreSQL. Drain again until the page reads ClickHouse, bounded.
	l.waitFor("the log page to read ClickHouse", func() bool {
		drainCopy(t, l.s, l.db)
		page := logPage(t, l.s, "/api/admin/logs?limit=100&trace_id="+sharedTrace+"&"+window, l.orgAdmin)
		return page.ReadStore != nil && page.ReadStore.Source == "clickhouse"
	})
	for name, v := range map[string]struct{ cookie, team string }{"organization admin": {l.orgAdmin, l.acmeTeam}, "Globex team admin": {l.globexUser, l.globTeam}} {
		page := logPage(t, l.s, "/api/admin/logs?limit=100&trace_id="+sharedTrace+"&"+window, v.cookie)
		if page.ReadStore == nil || page.ReadStore.Source != "clickhouse" || len(page.Items) != 3 {
			t.Fatal(name, "log page", page.ReadStore, len(page.Items))
		}
		for _, e := range page.Items {
			if e.Team != v.team {
				t.Fatal(name, "sees another organization's request", e.RequestID)
			}
		}
		report := analyticsReport(t, l.s, "/api/admin/analytics?"+window, v.cookie)
		if report.ReadStore == nil || report.ReadStore.Source != "clickhouse" || report.Summary.Requests != 3 {
			t.Fatal(name, "analytics", report.ReadStore, report.Summary)
		}
		for _, row := range report.ByTeam {
			if row.Name != v.team {
				t.Fatal(name, "analytics count another organization's team", row.Name)
			}
		}
	}
	if got := adminGet(l.s, "/api/admin/analytics?organization="+l.globex+"&"+window, l.orgAdmin); got.Code < 400 {
		t.Fatal("an organization admin filtered by another organization", got.Code)
	}
	// Past the database's span retention, the trace is read from the copy:
	// still only the reader's organization's spans.
	l.exec(`DELETE FROM gateway_spans WHERE trace_id=$1`, sharedTrace)
	got := adminGet(l.s, "/api/v1/admin/traces/"+sharedTrace, l.orgAdmin)
	var trace struct {
		Source string           `json:"source"`
		Spans  []map[string]any `json:"spans"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &trace) != nil || trace.Source != "analytics_store" || len(trace.Spans) == 0 {
		t.Fatal("copied trace", got.Code, got.Body.String())
	}
	for _, sp := range trace.Spans {
		if sp["organization_id"] != l.acme || !strings.HasPrefix(sp["request_id"].(string), "ch-acme-") {
			t.Fatal("an organization admin sees another organization's copied span", sp)
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/traces/"+sharedTrace, l.admin); !strings.Contains(got.Body.String(), "ch-globex-") {
		t.Fatal("global admin lost the other organization's copied spans", got.Code)
	}
}

// With spans.engine analytics_store the spans are written to and
// read from ClickHouse: for the W3C trace both organizations share, an
// organization admin and the other organization's team admin read only
// their own spans, a request or span of the other organization is not
// found, and the global admin reads both.
func TestOrganizationIsolationSpanEngineClickHouse(t *testing.T) {
	conf := clickhouseTestConfig(t)
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	withClickHouse(t, l.s, conf)
	l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"span_store", "request_journey"} {
			c.Features[f] = true
		}
	})
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	for i := 0; i < 3; i++ {
		for token, prefix := range map[string]string{testToken: "en-acme-", globexToken: "en-globex-"} {
			if got := l.send(token, "POST", "/v1/chat/completions", prefix+strconv.Itoa(i), `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
				t.Fatal(got.Code, got.Body.String())
			}
		}
	}
	ctx := context.Background()
	l.waitFor("the spans in the analytics store", func() bool {
		read, err := l.s.analyticsStore.Spans().ReadEngineTrace(ctx, sharedTrace, nil, 2000)
		requests := 0
		for _, sp := range read.Spans {
			if sp.Kind == store.SpanKindRequest {
				requests++
			}
		}
		return err == nil && requests == 6
	})
	if n := l.count(`SELECT count(*) FROM gateway_spans`); n != 0 {
		t.Fatal("the analytics store engine wrote spans to the database", n)
	}
	for name, v := range map[string]struct{ cookie, prefix, other string }{"organization admin": {l.orgAdmin, "en-acme-", "en-globex-0"}, "Globex team admin": {l.globexUser, "en-globex-", "en-acme-0"}} {
		got := adminGet(l.s, "/api/v1/admin/traces/"+sharedTrace, v.cookie)
		var trace struct {
			Source string           `json:"source"`
			Spans  []map[string]any `json:"spans"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &trace) != nil || trace.Source != "analytics_store" || len(trace.Spans) == 0 {
			t.Fatal(name, "trace", got.Code, got.Body.String())
		}
		for _, sp := range trace.Spans {
			if !strings.HasPrefix(sp["request_id"].(string), v.prefix) {
				t.Fatal(name, "sees another organization's span", sp["request_id"])
			}
		}
		if got := adminGet(l.s, "/api/v1/admin/requests/"+v.other+"/trace", v.cookie); got.Code != 404 {
			t.Fatal(name, "another organization's request trace", got.Code)
		}
		if got := adminGet(l.s, "/api/v1/admin/requests/"+v.prefix+"0/trace", v.cookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"source":"analytics_store"`) {
			t.Fatal(name, "own request trace", got.Code, got.Body.String())
		}
	}
	all, err := l.s.analyticsStore.Spans().ReadEngineTrace(ctx, sharedTrace, nil, 2000)
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range all.Spans {
		if strings.HasPrefix(sp.RequestID, "en-globex-") {
			if got := adminGet(l.s, "/api/v1/admin/traces/"+sharedTrace+"/spans/"+sp.SpanID, l.orgAdmin); got.Code != 404 {
				t.Fatal("an organization admin read another organization's span", got.Code)
			}
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/traces/"+sharedTrace, l.admin); !strings.Contains(got.Body.String(), "en-globex-") || !strings.Contains(got.Body.String(), "en-acme-") {
		t.Fatal("global admin lost an organization's spans", got.Code)
	}
}

// fakeA2AAgent is one agent both organizations call with the gateway's
// single credential. It creates a task per message and answers any task
// ID and every task in ListTasks, as an agent that cannot tell callers
// apart does. It counts the calls that reach it.
type fakeA2AAgent struct {
	mu    sync.Mutex
	tasks []string
	calls map[string]int
}

func (f *fakeA2AAgent) serve(t *testing.T) string {
	f.calls = map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		f.calls[in.Method]++
		n := len(f.tasks) + 1
		f.mu.Unlock()
		task := func(id, ctx string) map[string]any {
			history := []any{map[string]any{"kind": "message", "role": "user", "parts": []any{map[string]any{"kind": "text", "text": "secret of " + id}}}}
			// The client's message is echoed into the history, as agents do.
			if msg, ok := in.Params["message"]; ok {
				history = append(history, msg)
			}
			return map[string]any{"kind": "task", "id": id, "contextId": ctx, "status": map[string]any{"state": "completed"}, "history": history}
		}
		answer := func(result any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": in.ID, "result": result})
		}
		switch in.Method {
		case "message/send", "message/stream":
			id, ctx := "task-"+strconv.Itoa(n), "ctx-"+strconv.Itoa(n)
			f.mu.Lock()
			f.tasks = append(f.tasks, id)
			f.mu.Unlock()
			if in.Method == "message/stream" {
				w.Header().Set("Content-Type", "text/event-stream")
				// One data line well over the binder's 64 KiB read buffer.
				ev, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": in.ID, "result": map[string]any{"kind": "status-update", "taskId": id, "contextId": ctx, "status": map[string]any{"state": "completed"}, "final": true, "metadata": map[string]any{"padding": strings.Repeat("x", 200<<10)}}})
				_, _ = w.Write([]byte("data: " + string(ev) + "\n\n"))
				return
			}
			answer(task(id, ctx))
		case "tasks/get", "tasks/cancel":
			id, _ := in.Params["id"].(string)
			answer(task(id, "ctx-of-"+id))
		case "ListTasks":
			if in.Params["broken"] != nil {
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","result":{"tasks":[`))
				return
			}
			all := []any{}
			f.mu.Lock()
			for _, id := range f.tasks {
				all = append(all, task(id, "ctx-of-"+id))
			}
			f.mu.Unlock()
			answer(map[string]any{"tasks": all, "totalSize": len(all)})
		default:
			answer(map[string]any{})
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (f *fakeA2AAgent) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

// An A2A agent shared by teams of two organizations: a task or context of
// one organization answers 404 to the other before reaching the agent,
// ListTasks shows only the caller's tasks, and a streamed task is bound
// before the client sees it. Single-tenant mode is unchanged.
func TestOrganizationIsolationA2ATasksPostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	agent := &fakeA2AAgent{}
	agentURL := agent.serve(t)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["a2a_agents"] = true
		c.Agents = []config.Agent{{ID: "shared", Name: "Shared", URL: agentURL + "/rpc", Teams: []string{l.acmeTeam, l.globTeam}}}
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "agents:invoke")
		}
	})
	rpc := func(token, method, params string) (int, map[string]any) {
		t.Helper()
		got := l.send(token, "POST", "/a2a/shared", "", `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`)
		var out map[string]any
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	code, out := rpc(globexToken, "message/send", `{"message":{"role":"user","messageId":"m1","parts":[{"kind":"text","text":"Globex plan"}]}}`)
	if code != 200 || out["result"].(map[string]any)["id"] != "task-1" {
		t.Fatal("Globex message", code, out)
	}
	before := agent.count("tasks/get") + agent.count("tasks/cancel") + agent.count("message/send")
	for name, call := range map[string][2]string{
		"get":       {"tasks/get", `{"id":"task-1"}`},
		"cancel":    {"tasks/cancel", `{"id":"task-1"}`},
		"continue":  {"message/send", `{"message":{"role":"user","messageId":"m2","taskId":"task-1","parts":[{"kind":"text","text":"more"}]}}`},
		"context":   {"message/send", `{"message":{"role":"user","messageId":"m3","contextId":"ctx-1","parts":[{"kind":"text","text":"more"}]}}`},
		"reference": {"message/send", `{"message":{"role":"user","messageId":"m4","referenceTaskIds":["task-1"],"parts":[{"kind":"text","text":"more"}]}}`},
		"unbound":   {"tasks/get", `{"id":"task-never-seen"}`},
		"snake":     {"message/send", `{"message":{"role":"user","messageId":"m6","task_id":"task-1","parts":[{"kind":"text","text":"more"}]}}`},
		"1.0 name":  {"GetTask", `{"name":"tasks/task-1"}`},
		"request":   {"SendMessage", `{"request":{"role":"user","messageId":"m7","taskId":"task-1","parts":[{"kind":"text","text":"more"}]}}`},
	} {
		code, out := rpc(testToken, call[0], call[1])
		if code != 404 || out["error"] == nil || out["error"].(map[string]any)["code"] != float64(-32001) {
			t.Fatal("Acme", name, "reached Globex's task", code, out)
		}
	}
	// Names the agent could read differently from the gateway are refused.
	for name, params := range map[string]string{
		"other case": `{"id":"task-mine","ID":"task-1"}`,
		"repeated":   `{"id":"task-1","id":"task-mine"}`,
	} {
		if code, out := rpc(testToken, "tasks/get", params); code != 200 || out["error"] == nil || out["error"].(map[string]any)["code"] != float64(-32600) {
			t.Fatal("ambiguous params", name, code, out)
		}
	}
	if after := agent.count("tasks/get") + agent.count("tasks/cancel") + agent.count("message/send") + agent.count("GetTask") + agent.count("SendMessage"); after != before {
		t.Fatal("a refused call reached the agent", after-before)
	}
	// An ID a client plants in its own message, which the agent echoes in
	// the history, is never bound to that client.
	if code, out := rpc(testToken, "message/send", `{"message":{"role":"user","messageId":"m8","metadata":{"taskId":"task-planted","contextId":"ctx-planted"},"parts":[{"kind":"data","data":{"taskId":"task-planted"}}]}}`); code != 200 || out["result"] == nil {
		t.Fatal("Acme message", code, out)
	}
	if code, out := rpc(testToken, "tasks/get", `{"id":"task-planted"}`); code != 404 {
		t.Fatal("a planted task ID was bound", code, out)
	}
	// A ListTasks answer that cannot be filtered is not relayed.
	if code, out := rpc(testToken, "ListTasks", `{"broken":true}`); code != 502 || out["error"] == nil {
		t.Fatal("unfilterable ListTasks", code, out)
	}
	if code, out := rpc(globexToken, "tasks/get", `{"id":"task-1"}`); code != 200 || out["result"] == nil {
		t.Fatal("Globex reads its own task", code, out)
	}
	// A streamed task is Acme's as soon as the event arrives.
	stream := l.send(testToken, "POST", "/a2a/shared", "", `{"jsonrpc":"2.0","id":2,"method":"message/stream","params":{"message":{"role":"user","messageId":"m5","parts":[{"kind":"text","text":"Acme"}]}}}`)
	if stream.Code != 200 || !strings.Contains(stream.Body.String(), "task-3") {
		t.Fatal("Acme stream", stream.Code, stream.Body.String())
	}
	if code, out := rpc(testToken, "tasks/get", `{"id":"task-3"}`); code != 200 || out["result"] == nil {
		t.Fatal("Acme reads its streamed task", code, out)
	}
	// ListTasks: only Acme's tasks, and no total counting Globex's.
	code, out = rpc(testToken, "ListTasks", `{}`)
	result, _ := out["result"].(map[string]any)
	if code != 200 || result == nil || result["totalSize"] != nil || len(result["tasks"].([]any)) != 2 {
		t.Fatal("Acme ListTasks", code, out)
	}
	for _, task := range result["tasks"].([]any) {
		if id := task.(map[string]any)["id"]; id != "task-2" && id != "task-3" {
			t.Fatal("Acme ListTasks shows another organization's task", id)
		}
	}
	// Single-tenant mode forwards as before.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = false })
	if code, out := rpc(testToken, "tasks/get", `{"id":"task-1"}`); code != 200 || out["result"] == nil {
		t.Fatal("single-tenant tasks/get", code, out)
	}
	if code, out := rpc(testToken, "ListTasks", `{}`); code != 200 || out["result"].(map[string]any)["totalSize"] == nil {
		t.Fatal("single-tenant ListTasks", code, out)
	}
}

// Two teams of two organizations send the same X-Request-Id: each keeps
// its own capture, read and judged separately, so a missing capture no
// longer tells one that the other used the ID.
func TestOrganizationIsolationCaptureKeyPostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	t.Setenv("TEST_EVAL_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_EVAL_ENCRYPTION_KEY"
		for _, f := range []string{"evals", "eval_capture", "durable_usage"} {
			c.Features[f] = true
		}
		c.Models = append(c.Models, config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
	})
	for team, session := range map[string][2]string{l.acmeTeam: {l.acmeUser, l.acmeUserCSRF}, l.globTeam: {l.globexUser, l.globexUserCSRF}} {
		if got := l.do(session[0], session[1], "PUT", "/api/v1/admin/evals/capture-policies/"+team, `{"enabled":true,"sample_rate":1,"retention_days":7}`); got.Code != 200 {
			t.Fatal("capture policy", got.Code, got.Body.String())
		}
	}
	var ev store.EvalEvaluator
	if got := l.do(l.orgAdmin, l.orgAdminCSRF, "POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"copy","judge_model":"judge","prompt":"Repeat {{input}} and {{output}}","output":{"data_type":"boolean"}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ev) != nil {
		t.Fatal("evaluator", got.Code, got.Body.String())
	}
	_ = ev
	chat := func(token, question string) {
		t.Helper()
		if got := l.send(token, "POST", "/v1/chat/completions", "same-id", `{"model":"public","messages":[{"role":"user","content":"`+question+`"}]}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	chat(globexToken, "Globex merger plan")
	l.waitFor("Globex capture", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_team_captures WHERE request_id='same-id' AND team_id=$1`, l.globTeam) == 1
	})
	chat(testToken, "Acme question")
	l.waitFor("Acme's own capture of the same ID", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_team_captures WHERE request_id='same-id' AND team_id=$1 AND content_context='team'`, l.acmeTeam) == 1
	})
	for name, v := range map[string]struct{ cookie, own, foreign string }{
		"organization admin": {l.orgAdmin, "Acme question", "Globex merger"},
		"Globex team admin":  {l.globexUser, "Globex merger", "Acme question"},
	} {
		got := adminGet(l.s, "/api/v1/admin/evals/captures/same-id", v.cookie)
		if got.Code != 200 || !strings.Contains(got.Body.String(), v.own) || strings.Contains(got.Body.String(), v.foreign) {
			t.Fatal(name, "capture", got.Code, got.Body.String())
		}
	}
	// A capture stored before migration 199 is read with its own legacy
	// context, never with another team's.
	legacy, err := encryptProviderSecret(l.s.base, "eval_capture:legacy-id", `{"input":[{"role":"user","content":"legacy question"}],"output":"legacy answer"}`)
	if err != nil {
		t.Fatal(err)
	}
	l.exec(`INSERT INTO gateway_eval_team_captures(request_id,team_id,model,content,expires_at,content_context) VALUES('legacy-id',$1,'public',$2,now()+interval '1 day','request')`, l.acmeTeam, legacy)
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/legacy-id", l.orgAdmin); got.Code != 200 || !strings.Contains(got.Body.String(), "legacy question") {
		t.Fatal("legacy capture", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/legacy-id", l.globexUser); got.Code != 404 {
		t.Fatal("another organization's legacy capture", got.Code)
	}
}

// In multi-tenant mode a provider ID the gateway cannot attribute is
// refused before the provider, with the setting that fixes it.
func TestOrganizationIsolationProviderStatePostgres(t *testing.T) {
	up := &recordingUpstream{}
	l := newTenantLab(t, up.serve(t))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["openai_responses"] = true
		c.Models[0].Capabilities = []string{"chat", "responses"}
	})
	calls := func() int {
		up.mu.Lock()
		defer up.mu.Unlock()
		return up.responses
	}
	before := calls()
	for name, v := range map[string]struct{ path, body, fix string }{
		"previous_response_id": {"/v1/responses", `{"model":"public","input":"x","previous_response_id":"resp_globex"}`, "responses_lifecycle"},
		"conversation":         {"/v1/responses", `{"model":"public","input":"x","conversation":"conv_globex"}`, "conversations"},
		"item_reference":       {"/v1/responses", `{"model":"public","input":[{"type":"item_reference","id":"msg_globex"}]}`, "previous_response_id"},
		"container":            {"/v1/responses", `{"model":"public","input":"x","tools":[{"type":"code_interpreter","container":"cntr_globex"}]}`, "containers"},
		"count":                {"/v1/responses/input_tokens", `{"model":"public","input":"x","previous_response_id":"resp_globex"}`, "responses_lifecycle"},
	} {
		got := l.send(testToken, "POST", v.path, "", v.body)
		if got.Code != 422 || !strings.Contains(got.Body.String(), "provider_state_not_isolated") || !strings.Contains(got.Body.String(), v.fix) {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if calls() != before {
		t.Fatal("a refused request reached the provider")
	}
	// Single-tenant mode passes them as before.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["organization_admins"] = false })
	if got := l.send(testToken, "POST", "/v1/responses", "", `{"model":"public","input":"x","previous_response_id":"resp_globex"}`); got.Code != 200 {
		t.Fatal("single-tenant", got.Code, got.Body.String())
	}
}
