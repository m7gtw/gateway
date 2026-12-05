package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Prompt revision on traffic and prompt events, on PostgreSQL 16 with the two-organization lab: the Acme key
// (testToken) and the Globex key (globexToken) each own a prompt.

func newPromptLab(t *testing.T, analyticsStore bool) *resultsLab {
	t.Helper()
	l := newResultsLabWith(t, analyticsStore, costUpstream(t))
	t.Setenv("TEST_PROMPT_HOOK", "http://127.0.0.1:9/hook")
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"prompt_registry", "prompt_management", "prompt_api", "prompt_api_render", "trace_query", "usage_valuation", "manual_price_catalog", "alert_channels", "alert_rules", traceExplorerFlag} {
			c.Features[f] = true
		}
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "prompts:read", "prompts:render")
		}
		c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
		c.Alerting.Channels = []config.AlertChannel{{ID: "prompts", Name: "Prompts", Kind: "webhook", URLEnv: "TEST_PROMPT_HOOK", Events: []string{config.PromptCreatedEvent, config.PromptPublishedEvent, config.PromptDeletedEvent}}}
	})
	return l
}

// savePrompt writes a revision of a console prompt and returns its version.
func (l *resultsLab) savePrompt(id, team, text string, version int64) int64 {
	l.t.Helper()
	body, _ := json.Marshal(map[string]any{"version": version, "expected_base_fingerprint": "", "prompt": map[string]any{
		"id": id, "team": team, "name": "Prompt " + id, "disabled": false, "schema_profile": "flat_strings_v1",
		"messages":       []map[string]string{{"role": "system", "content": "Answer from the context: {{context}}"}, {"role": "user", "content": text}},
		"variables":      map[string]any{"question": map[string]any{"required": true, "max_length": 200}, "context": map[string]any{"required": true, "max_length": 2000}},
		"variable_roles": map[string]string{"context": "context"},
	}})
	got := l.asAdmin("PUT", "/api/admin/prompts/"+id, string(body))
	if got.Code != 200 {
		l.t.Fatal("save", id, got.Code, got.Body.String())
	}
	var out struct{ Version int64 }
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	return out.Version
}

func (l *resultsLab) publishPrompt(id string, version int64, revision int) int64 {
	l.t.Helper()
	got := l.asAdmin("POST", "/api/admin/prompts/"+id+"/publish", `{"version":`+strconv.FormatInt(version, 10)+`,"expected_base_fingerprint":"","revision":`+strconv.Itoa(revision)+`}`)
	if got.Code != 200 {
		l.t.Fatal("publish", id, got.Code, got.Body.String())
	}
	var out struct{ Version int64 }
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	return out.Version
}

// render renders the key team's publication and returns the render token
// header (empty when none) and the messages.
func (l *resultsLab) render(token, id string, vars map[string]string) (string, []map[string]string) {
	l.t.Helper()
	body, _ := json.Marshal(map[string]any{"variables": vars})
	r := httptest.NewRequest("POST", "/v1/prompts/"+id+"/render", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		l.t.Fatal("render", id, w.Code, w.Body.String())
	}
	var out struct {
		Messages []map[string]string `json:"messages"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Header().Get(promptRenderHeader), out.Messages
}

// chatWith sends a chat request with the given headers.
func (l *resultsLab) chatWith(token, requestID string, messages []map[string]string, headers map[string]string) *httptest.ResponseRecorder {
	l.t.Helper()
	body, _ := json.Marshal(map[string]any{"model": "public", "max_tokens": 10, "messages": messages})
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", requestID)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

type promptMetricsAnswer struct {
	Team      string                    `json:"team"`
	Revisions []promptRevisionMetrics   `json:"revisions"`
	Evals     []promptEvaluationMetrics `json:"evaluations"`
	Series    []promptSeriesPoint       `json:"series"`
}

func (l *resultsLab) promptMetrics(cookie, id string) (promptMetricsAnswer, int) {
	l.t.Helper()
	// The results are stamped by the database's clock and the default end
	// of the period is the gateway's now: on a host whose database clock
	// runs ahead (a container VM's clock drifts), a result written a moment
	// ago fell past that end and was not counted. The period names
	// its end a minute ahead, the most the range accepts, so the read does
	// not depend on the two clocks agreeing.
	now := time.Now()
	from, to := now.Add(-time.Hour).UTC().Format(time.RFC3339), now.Add(time.Minute).UTC().Format(time.RFC3339)
	got := adminGet(l.s, "/api/admin/prompts/"+id+"/metrics?from="+from+"&to="+to, cookie)
	var a promptMetricsAnswer
	if got.Code == 200 {
		if err := json.Unmarshal(got.Body.Bytes(), &a); err != nil {
			l.t.Fatal(err)
		}
	}
	return a, got.Code
}

func revisionOf(a promptMetricsAnswer, rev int) *promptRevisionMetrics {
	for i := range a.Revisions {
		if a.Revisions[i].Revision == rev {
			return &a.Revisions[i]
		}
	}
	return nil
}

// A prompt ID is its owner team's own, on PostgreSQL 16 with the
// two-organization lab: the Globex team creates shared-id while the Acme
// team holds a prompt of that ID, and the create answers exactly like a
// create of an ID nobody uses. Each team's prompt is read, published,
// labeled and rendered on its own; the admin routes name the team with
// ?team= and answer 409 prompt_ambiguous without it; each key renders its
// own team's prompt.
func TestPromptIDsAreEachTeamsOwnPostgres(t *testing.T) {
	l := newPromptLab(t, false)
	editLiveConfig(l.s, func(c *config.Config) { c.Features[config.PromptLabelsFlag] = true })
	save := func(id, team, text string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"version": 0, "expected_base_fingerprint": "", "prompt": map[string]any{
			"id": id, "team": team, "name": "Shared", "disabled": false, "schema_profile": "flat_strings_v1",
			"messages":  []map[string]string{{"role": "user", "content": text + " {{question}}"}},
			"variables": map[string]any{"question": map[string]any{"required": true, "max_length": 200}},
		}})
		return l.asAdmin("PUT", "/api/admin/prompts/"+id, string(body))
	}
	if got := save("shared-id", l.acmeTeam, "Acme:"); got.Code != 200 {
		t.Fatal("Acme creates shared-id", got.Code, got.Body.String())
	}
	unused := save("unused-id", l.globTeam, "Globex:")
	created := save("shared-id", l.globTeam, "Globex:")
	if created.Code != unused.Code || created.Body.String() != unused.Body.String() {
		t.Fatalf("Globex's create of shared-id answers %d %s; an unused ID's %d %s", created.Code, created.Body.String(), unused.Code, unused.Body.String())
	}
	// Without a team the ID names two prompts; with one, that team's.
	if got := adminGet(l.s, "/api/admin/prompts/shared-id", l.admin); got.Code != 409 || !strings.Contains(got.Body.String(), "prompt_ambiguous") {
		t.Fatal("a shared ID without its team", got.Code, got.Body.String())
	}
	for team, text := range map[string]string{l.acmeTeam: "Acme:", l.globTeam: "Globex:"} {
		got := adminGet(l.s, "/api/admin/prompts/shared-id?team="+team, l.admin)
		var detail struct {
			Entry  promptEntry             `json:"entry"`
			Prompt config.PromptDefinition `json:"prompt"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &detail)
		if got.Code != 200 || detail.Entry.Team != team || detail.Prompt.Team != team || !strings.HasPrefix(detail.Prompt.Messages[0].Content, text) {
			t.Fatal("detail of", team, got.Code, got.Body.String())
		}
		if got := adminGet(l.s, "/api/admin/prompts/shared-id/versions?team="+team, l.admin); got.Code != 200 || strings.Count(got.Body.String(), `"revision":`) != 1 {
			t.Fatal("versions of", team, got.Code, got.Body.String())
		}
		if got := l.asAdmin("POST", "/api/admin/prompts/shared-id/publish?team="+team, `{"version":1,"expected_base_fingerprint":"","revision":1}`); got.Code != 200 {
			t.Fatal("publish of", team, got.Code, got.Body.String())
		}
		if got := l.asAdmin("PUT", "/api/v1/admin/prompts/shared-id/labels/production?team="+team, `{"revision":1,"expected_revision":0}`); got.Code != 200 {
			t.Fatal("label of", team, got.Code, got.Body.String())
		}
		got = adminGet(l.s, "/api/admin/prompts/shared-id/labels?team="+team, l.admin)
		if got.Code != 200 || !strings.Contains(got.Body.String(), `"team":"`+team+`"`) || strings.Count(got.Body.String(), `"label":`) != 1 {
			t.Fatal("labels of", team, got.Code, got.Body.String())
		}
	}
	if got := l.asAdmin("POST", "/api/admin/prompts/shared-id/publish", `{"version":2,"expected_base_fingerprint":"","revision":1}`); got.Code != 409 || !strings.Contains(got.Body.String(), "prompt_ambiguous") {
		t.Fatal("a publication without its team", got.Code, got.Body.String())
	}
	// The registry lists both; each key renders its own team's prompt.
	list := adminGet(l.s, "/api/admin/prompts", l.admin)
	var listed struct {
		Items []promptEntry `json:"items"`
	}
	_ = json.Unmarshal(list.Body.Bytes(), &listed)
	teams := map[string]bool{}
	for _, e := range listed.Items {
		if e.ID == "shared-id" {
			teams[e.Team] = true
		}
	}
	if len(teams) != 2 || !teams[l.acmeTeam] || !teams[l.globTeam] {
		t.Fatalf("the registry lists %v", teams)
	}
	for token, text := range map[string]string{testToken: "Acme: Where?", globexToken: "Globex: Where?"} {
		_, messages := l.render(token, "shared-id", map[string]string{"question": "Where?"})
		if len(messages) != 1 || messages[0]["content"] != text {
			t.Fatalf("a key renders %+v, want %q", messages, text)
		}
	}
	if n := l.count(`SELECT count(*) FROM gateway_prompt_labels WHERE prompt_id='shared-id'`); n != 2 {
		t.Fatal("one label per team", n)
	}
}

func TestPromptTrackingPostgres(t *testing.T)           { runPromptTracking(t, false) }
func TestPromptTrackingPostgresClickHouse(t *testing.T) { runPromptTracking(t, true) }

// Two revisions in live traffic, rendered and declared, show separate
// metrics; the query fields return each revision's requests; nothing of
// another organization is read, counted or linked.
func runPromptTracking(t *testing.T, analyticsStore bool) {
	l := newPromptLab(t, analyticsStore)
	ctx := context.Background()
	v := l.savePrompt("support", l.acmeTeam, "Question: {{question}}", 0)
	v = l.publishPrompt("support", v, 1)
	gv := l.savePrompt("gsupport", l.globTeam, "Globex: {{question}}", 0)
	l.publishPrompt("gsupport", gv, 1)

	// With the flag off nothing changes: no token, headers ignored.
	token, messages := l.render(testToken, "support", map[string]string{"question": "Where is my order?", "context": "Orders ship in 2 days."})
	if token != "" {
		t.Fatal("a render token with prompt_tracking off")
	}
	if got := l.chatWith(testToken, "pt-off", messages, map[string]string{promptIDHeader: "support"}); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[config.PromptTrackingFlag] = true })
	// The traffic reads' partial indexes, built CONCURRENTLY.
	if !l.s.ensurePromptIndexes(ctx) {
		t.Fatal("prompt indexes")
	}
	if n := l.count(`SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid WHERE c.relname IN ('gateway_usage_events_prompt_idx','gateway_usage_events_prompt_time_idx') AND i.indisvalid AND pg_table_is_visible(c.oid)`); n != 2 {
		t.Fatal("valid prompt indexes", n)
	}

	// Revision 1, rendered: two requests.
	token, messages = l.render(testToken, "support", map[string]string{"question": "Where is my order?", "context": "Orders ship in 2 days."})
	if !strings.HasPrefix(token, promptRenderPrefix) {
		t.Fatal("no render token", token)
	}
	for _, id := range []string{"pt-r1-a", "pt-r1-b"} {
		if got := l.chatWith(testToken, id, messages, map[string]string{promptRenderHeader: token}); got.Code != 200 {
			t.Fatal(id, got.Code, got.Body.String())
		}
	}
	// Saving the current draft again is no new revision; a change
	// is.
	if again := l.savePrompt("support", l.acmeTeam, "Question: {{question}}", v); again != v {
		t.Fatal("an identical save made a revision", v, again)
	}
	// Revision 2 published, rendered once and declared once.
	v = l.savePrompt("support", l.acmeTeam, "Q: {{question}}", v)
	l.publishPrompt("support", v, 2)
	token2, messages2 := l.render(testToken, "support", map[string]string{"question": "Refund?", "context": "Refunds take 5 days."})
	if got := l.chatWith(testToken, "pt-r2-a", messages2, map[string]string{promptRenderHeader: token2}); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := l.chatWith(testToken, "pt-r2-d", messages2, map[string]string{promptIDHeader: "support", promptRevisionHeader: "2"}); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	// Globex cannot use Acme's token, and its claim about Acme's prompt
	// stays on Globex's own rows.
	// The revision is attribution, never a refusal: another team's token
	// is answered and records nothing, saying why.
	if got := l.chatWith(globexToken, "pt-g-steal", messages, map[string]string{promptRenderHeader: token}); got.Code != 200 || got.Header().Get(promptTrackingHeader) != "other_team" {
		t.Fatal("another team's token", got.Code, got.Header().Get(promptTrackingHeader), got.Body.String())
	}
	if got := l.chatWith(globexToken, "pt-g-claim", messages, map[string]string{promptIDHeader: "support", promptRevisionHeader: "1"}); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	// A forged token records nothing; a malformed or contradicting
	// declaration is refused.
	forged := token[:len(token)-2] + "xx"
	if got := l.chatWith(testToken, "pt-forged", messages, map[string]string{promptRenderHeader: forged}); got.Code != 200 || got.Header().Get(promptTrackingHeader) != "invalid_signature" {
		t.Fatal("forged token", got.Code, got.Header().Get(promptTrackingHeader))
	}
	// An unusable token with a declaration keeps the declaration.
	if got := l.chatWith(testToken, "pt-forged-claim", messages, map[string]string{promptRenderHeader: forged, promptIDHeader: "support"}); got.Code != 200 || got.Header().Get(promptTrackingHeader) != "invalid_signature" {
		t.Fatal("forged token with a declaration", got.Code)
	}
	if got := l.chatWith(testToken, "pt-bad-rev", messages, map[string]string{promptIDHeader: "support", promptRevisionHeader: "0"}); got.Code != 400 {
		t.Fatal("revision 0", got.Code)
	}
	if got := l.chatWith(testToken, "pt-mismatch", messages, map[string]string{promptRenderHeader: token, promptIDHeader: "other"}); got.Code != 400 {
		t.Fatal("token and declaration differ", got.Code)
	}
	if got := l.chatWith(testToken, "pt-mismatch-rev", messages, map[string]string{promptRenderHeader: token, promptIDHeader: "support", promptRevisionHeader: "2"}); got.Code != 400 {
		t.Fatal("token and declared revision differ", got.Code)
	}
	l.waitFor("the usage rows and request spans", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id LIKE 'pt-%'`) == 9 && (analyticsStore || l.count(`SELECT count(*) FROM gateway_spans WHERE kind='request' AND request_id LIKE 'pt-%'`) >= 6)
	})
	if l.s.base.Spans.AnalyticsStoreEngine() {
		seen := 0
		deadline := time.Now().Add(15 * time.Second)
		for seen != 6 && time.Now().Before(deadline) {
			a, _, _ := l.explore(l.admin, "spans", "span.kind:request prompt.id:support")
			seen = len(a.Data)
			time.Sleep(100 * time.Millisecond)
		}
		if seen != 6 {
			t.Fatal("request spans of the prompt in the analytics store", seen)
		}
	}
	// The usage rows: prompt, revision and source; nothing with the flag off.
	rows := map[string]string{}
	r, err := l.sql.Query(ctx, `SELECT request_id,coalesce(prompt_id,'')||'/'||coalesce(prompt_revision::text,'')||'/'||coalesce(prompt_source,'') FROM gateway_usage_events WHERE request_id LIKE 'pt-%'`)
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var id, v string
		_ = r.Scan(&id, &v)
		rows[id] = v
	}
	r.Close()
	want := map[string]string{"pt-off": "//", "pt-r1-a": "support/1/rendered", "pt-r1-b": "support/1/rendered", "pt-r2-a": "support/2/rendered", "pt-r2-d": "support/2/declared", "pt-g-claim": "support/1/declared", "pt-g-steal": "//", "pt-forged": "//", "pt-forged-claim": "support//declared"}
	for id, w := range want {
		if rows[id] != w {
			t.Fatalf("%s recorded %q, want %q (%v)", id, rows[id], w, rows)
		}
	}
	// The request span carries the same, both engines.
	if !analyticsStore {
		if n := l.count(`SELECT count(*) FROM gateway_spans WHERE kind='request' AND request_id='pt-r2-d' AND attributes->>'prompt_source'='declared' AND (attributes->>'prompt_revision')::int=2`); n != 1 {
			t.Fatal("declared span attributes", n)
		}
	}
	// Results on the requests (feedback through the API): two passes on
	// revision 1, a pass and a fail on revision 2, and one on Globex's
	// claim, which Acme's prompt never counts.
	if !analyticsStore {
		for id, verdict := range map[string]string{"pt-r1-a": "pass", "pt-r1-b": "pass", "pt-r2-a": "pass", "pt-r2-d": "fail"} {
			if got := l.score(testToken, `{"name":"grounded","metric_type":"score","value":1,"assessment":"`+verdict+`","request_id":"`+id+`"}`); got.Code != 201 {
				t.Fatal(id, got.Code, got.Body.String())
			}
		}
		if got := l.score(globexToken, `{"name":"grounded","metric_type":"score","value":1,"assessment":"fail","request_id":"pt-g-claim"}`); got.Code != 201 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	// The metrics per revision, for the prompt's own team only.
	a, code := l.promptMetrics(l.admin, "support")
	if code != 200 {
		t.Fatal("metrics", code)
	}
	r1, r2 := revisionOf(a, 1), revisionOf(a, 2)
	if r1 == nil || r2 == nil || r1.Requests != 2 || r2.Requests != 2 || r1.Sources["rendered"] != 2 || r2.Sources["declared"] != 1 || r2.Sources["rendered"] != 1 || len(a.Revisions) != 3 || revisionOf(a, 0) == nil || revisionOf(a, 0).Sources["declared"] != 1 {
		t.Fatalf("revisions %+v", a.Revisions)
	}
	if r1.CostUSD == nil || r1.InputTokens == 0 {
		t.Fatalf("revision 1 cost and tokens %+v", r1)
	}
	if !analyticsStore {
		rates := map[int]float64{}
		for _, e := range a.Evals {
			if e.Evaluation == "grounded" && e.PassRate != nil {
				rates[e.Revision] = *e.PassRate
			}
		}
		if rates[1] != 1 || rates[2] != 0.5 || len(rates) != 2 {
			t.Fatalf("pass rate per revision %v (%+v)", rates, a.Evals)
		}
	}
	// Globex's team administrator cannot read Acme's prompt at all; the
	// claim of its key is not counted on Acme's prompt.
	if _, code := l.promptMetrics(l.globexUser, "support"); code != 404 && code != 403 {
		t.Fatal("Globex reads Acme's prompt metrics", code)
	}
	ga, code := l.promptMetrics(l.admin, "gsupport")
	if code != 200 || len(ga.Revisions) != 0 {
		t.Fatal("Globex's own prompt has no traffic", code, ga.Revisions)
	}
	// The query fields, in the request log and over the spans.
	logs := func(cookie, q string) []string {
		t.Helper()
		from := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		got := adminGet(l.s, "/api/admin/logs?from="+from+"&q="+urlQuery(q), cookie)
		if got.Code != 200 {
			t.Fatal(q, got.Code, got.Body.String())
		}
		var page store.LogPage
		_ = json.Unmarshal(got.Body.Bytes(), &page)
		ids := []string{}
		for _, e := range page.Items {
			ids = append(ids, e.RequestID)
		}
		return ids
	}
	if ids := logs(l.admin, "prompt.id:support prompt.revision:2"); len(ids) != 2 {
		t.Fatal("revision 2 in the request log", ids)
	}
	if ids := logs(l.admin, "prompt.source:declared"); len(ids) != 3 {
		t.Fatal("declared requests", ids)
	}
	if ids := logs(l.acmeUser, "prompt.id:support"); len(ids) != 5 {
		t.Fatal("Acme reads its own four", ids)
	}
	if ids := logs(l.globexUser, "prompt.id:support"); len(ids) != 1 || ids[0] != "pt-g-claim" {
		t.Fatal("Globex reads only its own claim", ids)
	}
	sp, code, body := l.explore(l.admin, "spans", "span.kind:request prompt.id:support prompt.revision:1 prompt.source:rendered")
	if code != 200 || len(sp.Data) != 2 {
		t.Fatal("spans of revision 1", code, body)
	}
	sp, code, _ = l.explore(l.globexUser, "spans", "span.kind:request prompt.id:support")
	if code != 200 || len(sp.Data) != 1 {
		t.Fatal("Globex's spans", sp.Data)
	}
	// The prompt list counts the last seven days of each prompt's team.
	got := adminGet(l.s, "/api/admin/prompts", l.admin)
	var list struct {
		Items []promptEntry `json:"items"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &list)
	for _, e := range list.Items {
		if e.ID == "support" && (e.Requests7d == nil || *e.Requests7d != 5) {
			t.Fatal("support requests in 7 days", e.Requests7d)
		}
		if e.ID == "gsupport" && (e.Requests7d == nil || *e.Requests7d != 0) {
			t.Fatal("gsupport requests in 7 days", e.Requests7d)
		}
	}
	// An expired token is refused with its own code.
	expired, _ := l.s.mintPromptRender(l.s.config.Load(), l.acmeTeam, "support", 1, "", time.Now().Add(-2*time.Hour))
	if got := l.chatWith(testToken, "pt-expired", messages, map[string]string{promptRenderHeader: expired}); got.Code != 200 || got.Header().Get(promptTrackingHeader) != "expired" {
		t.Fatal("expired token", got.Code, got.Header().Get(promptTrackingHeader))
	}
	// A plan without the right records nothing and says so; the metrics
	// of the team's prompt are refused.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["plan_entitlements"] = true
		c.PlanEntitlements = config.PlanEntitlementsConfig{Plans: []config.EntitlementPlan{{ID: "basic", Name: "Basic", Rights: []string{"prompt_registry"}}}, TeamBindings: []config.TeamPlanBinding{{TeamID: l.acmeTeam, PlanID: "basic"}, {TeamID: l.globTeam, PlanID: "basic"}}}
	})
	if got := l.chatWith(testToken, "pt-unentitled", messages, map[string]string{promptIDHeader: "support"}); got.Code != 200 || got.Header().Get(promptTrackingHeader) != "not_entitled" {
		t.Fatal("unentitled declaration", got.Code, got.Header().Get(promptTrackingHeader))
	}
	if tok, _ := l.render(testToken, "support", map[string]string{"question": "x", "context": "y"}); tok != "" {
		t.Fatal("a token for a plan without the right")
	}
	if _, code := l.promptMetrics(l.admin, "support"); code != 403 {
		t.Fatal("metrics of an unentitled team", code)
	}
}

// Creating a prompt, publishing a revision and deleting
// a prompt record their events once each, whatever path made the change
// (console session, admin API token, the YAML file), with the prompt's
// team and organization; an organization's alert rule of the prompts
// signal matches its own prompts' events only.
func TestPromptEventsPostgres(t *testing.T) {
	l := newPromptLab(t, false)
	ctx := context.Background()
	events := func(event, prompt string) []map[string]string {
		t.Helper()
		rows, err := l.sql.Query(ctx, `SELECT detail FROM gateway_alert_events WHERE event=$1 AND subject=$2 ORDER BY created_at`, event, prompt)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := []map[string]string{}
		for rows.Next() {
			var raw []byte
			_ = rows.Scan(&raw)
			var d map[string]string
			_ = json.Unmarshal(raw, &d)
			out = append(out, d)
		}
		return out
	}
	// With prompt_events off nothing is recorded.
	l.savePrompt("quiet", l.acmeTeam, "Q {{question}}", 0)
	if n := l.count(`SELECT count(*) FROM gateway_alert_events WHERE event LIKE 'prompt_%'`); n != 0 {
		t.Fatal("events with the flag off", n)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[config.PromptEventsFlag] = true })
	// A rule of Globex's organization over the prompt events.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Alerting.Rules.Items = []config.AlertRule{{ID: "globex-prompts", Name: "Globex prompts", Scope: config.AlertScopeOrganization, OrganizationID: l.globex, Mode: config.AlertModeRealtime, Signal: config.AlertSignalPrompts, Filters: []config.AlertRuleFilter{{Field: "event", Values: []string{config.PromptPublishedEvent}}}}}
	})
	rulesCtx, stopRules := context.WithCancel(ctx)
	rulesDone := l.s.StartAlertRules(rulesCtx)
	t.Cleanup(func() { stopRules(); <-rulesDone })
	l.waitFor("the realtime prompt rule", func() bool {
		set := l.s.alertRules.realtime.Load()
		return set != nil && len(set.prompts) == 1
	})
	// Console session: created then published.
	v := l.savePrompt("acme-p", l.acmeTeam, "Q {{question}}", 0)
	v = l.publishPrompt("acme-p", v, 1)
	// A second save is not a creation.
	v = l.savePrompt("acme-p", l.acmeTeam, "Q2 {{question}}", v)
	created := events(config.PromptCreatedEvent, "acme-p")
	if len(created) != 1 || created[0]["team"] != l.acmeTeam || created[0]["organization"] != l.acme || created[0]["path"] != store.PromptPathConsole {
		t.Fatalf("created %v", created)
	}
	published := events(config.PromptPublishedEvent, "acme-p")
	if len(published) != 1 || published[0]["revision"] != "1" || published[0]["previous_revision"] != "" {
		t.Fatalf("published %v", published)
	}
	// Publishing the same revision again is no new event; another one is.
	got := l.asAdmin("POST", "/api/admin/prompts/acme-p/publish", `{"version":`+strconv.FormatInt(v, 10)+`,"expected_base_fingerprint":"","revision":2}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var out struct{ Version int64 }
	_ = json.Unmarshal(got.Body.Bytes(), &out)
	if p := events(config.PromptPublishedEvent, "acme-p"); len(p) != 2 || p[1]["previous_revision"] != "1" {
		t.Fatalf("second publication %v", p)
	}
	// Admin API token (Bearer): a Globex prompt, path api.
	bearer := true
	editLiveConfig(l.s, func(c *config.Config) { c.Admin.TokenBearer = &bearer })
	body, _ := json.Marshal(map[string]any{"version": 0, "expected_base_fingerprint": "", "prompt": map[string]any{"id": "globex-p", "team": l.globTeam, "name": "Globex", "disabled": false, "schema_profile": "flat_strings_v1", "messages": []map[string]string{{"role": "user", "content": "Hi {{question}}"}}, "variables": map[string]any{"question": map[string]any{"required": true, "max_length": 100}}}})
	r := httptest.NewRequest("PUT", "/api/admin/prompts/globex-p", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer gw_admin_test_token_with_enough_entropy")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("bearer save", w.Code, w.Body.String())
	}
	if c := events(config.PromptCreatedEvent, "globex-p"); len(c) != 1 || c[0]["path"] != store.PromptPathAPI || c[0]["organization"] != l.globex {
		t.Fatalf("bearer created %v", c)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	l.publishPrompt("globex-p", out.Version, 1)
	// Deleting a console prompt.
	st := adminGet(l.s, "/api/admin/prompts/acme-p", l.admin)
	var detail struct {
		Entry promptEntry `json:"entry"`
	}
	_ = json.Unmarshal(st.Body.Bytes(), &detail)
	if got := l.asAdmin("DELETE", "/api/admin/prompts/acme-p", `{"version":`+strconv.FormatInt(detail.Entry.Version, 10)+`,"expected_base_fingerprint":""}`); got.Code != 200 {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	if d := events(config.PromptDeletedEvent, "acme-p"); len(d) != 1 || d[0]["previous_revision"] != "2" || d[0]["team"] != l.acmeTeam {
		t.Fatalf("deleted %v", d)
	}
	// The YAML file: the first run takes the inventory, a prompt added
	// later is reported once across replicas and restarts.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Prompts = []config.PromptDefinition{{ID: "yaml-old", Team: l.acmeTeam, Name: "Old", SchemaProfile: "flat_strings_v1", Messages: []config.PromptMessage{{Role: "user", Content: "Old"}}}}
	})
	if !l.s.reconcileYAMLPrompts(ctx, l.s.config.Load()) {
		t.Fatal("baseline")
	}
	if n := len(events(config.PromptCreatedEvent, "yaml-old")); n != 0 {
		t.Fatal("an existing YAML prompt reported as new", n)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Prompts = append(c.Prompts, config.PromptDefinition{ID: "yaml-new", Team: l.globTeam, Name: "New", SchemaProfile: "flat_strings_v1", Messages: []config.PromptMessage{{Role: "user", Content: "New"}}})
	})
	for i := 0; i < 2; i++ {
		if !l.s.reconcileYAMLPrompts(ctx, l.s.config.Load()) {
			t.Fatal("reconcile")
		}
	}
	if c := events(config.PromptCreatedEvent, "yaml-new"); len(c) != 1 || c[0]["path"] != store.PromptPathYAML || c[0]["organization"] != l.globex {
		t.Fatalf("YAML created %v", c)
	}
	// Globex's organization rule raised one alert, for Globex's own
	// publication, never for Acme's two.
	l.waitFor("the rule's alert", func() bool {
		return l.count(`SELECT count(*) FROM gateway_alerts WHERE rule_id='globex-prompts'`) >= 1
	})
	time.Sleep(1500 * time.Millisecond)
	if n := l.count(`SELECT count(*) FROM gateway_alerts WHERE rule_id='globex-prompts' AND detail::text LIKE '%acme-p%'`); n != 0 {
		t.Fatal("Globex's rule matched Acme's prompt", n)
	}
	if n := l.count(`SELECT coalesce(sum(occurrences),0)::int FROM gateway_alerts WHERE rule_id='globex-prompts'`); n != 1 {
		t.Fatal("Globex's rule occurrences", n)
	}
	// A rule over prompt events is refused with the flag off, and has no
	// backtest.
	got = l.asAdmin("POST", "/api/admin/alert-rules/preview", `{"name":"p","scope":"global","mode":"realtime","signal":"prompts","filters":[{"field":"event","values":["prompt_created"]}]}`)
	if got.Code != 409 {
		t.Fatal("prompts backtest", got.Code, got.Body.String())
	}
}

// The hallucination template: an evaluator reads the
// prompt's question and context by role, from the request's captured
// content through the revision's template, whatever the variables are
// named; a request that does not follow the template is skipped with
// why, never judged with an empty context; another team's prompt is
// never read.
func TestPromptVariablesInEvaluatorsPostgres(t *testing.T) {
	l := &evaluatorLab{tracingLab: newTracingLab(t, false, true)}
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"prompt_registry", "prompt_management", "prompt_api", "prompt_api_render", config.PromptTrackingFlag, corekit.TraceQueryFlag, traceExplorerFlag} {
			c.Features[f] = true
		}
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "prompts:render")
		}
		c.Evaluation = config.EvaluationConfig{SpanDelay: "0s", TraceIdle: "5s", SessionIdle: "6s"}
	})
	r := &resultsLab{l.tenantLab}
	body, _ := json.Marshal(map[string]any{"version": 0, "expected_base_fingerprint": "", "prompt": map[string]any{
		"id": "rag", "team": l.acmeTeam, "name": "RAG", "disabled": false, "schema_profile": "flat_strings_v1",
		"messages":       []map[string]string{{"role": "system", "content": "Use only these passages:\n{{passages}}"}, {"role": "user", "content": "{{ask}}"}},
		"variables":      map[string]any{"ask": map[string]any{"required": true, "max_length": 500}, "passages": map[string]any{"required": true, "max_length": 4000}},
		"variable_roles": map[string]string{"ask": "query", "passages": "context"},
	}})
	got := l.asAdmin("PUT", "/api/admin/prompts/rag", string(body))
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var saved struct{ Version int64 }
	_ = json.Unmarshal(got.Body.Bytes(), &saved)
	r.publishPrompt("rag", saved.Version, 1)
	token, messages := r.render(testToken, "rag", map[string]string{"ask": "When does my order ship?", "passages": "Orders ship within 2 business days."})
	trace := l.traceID()
	send := func(requestID string, msgs []map[string]string, headers map[string]string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"model": "public", "messages": msgs})
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
		req.Header.Set("X-Request-Id", requestID)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(requestID, w.Code, w.Body.String())
		}
		l.waitFor("the capture of "+requestID, func() bool {
			_, err := l.db.GetCapture(t.Context(), l.acmeTeam, requestID, false, []string{l.acmeTeam})
			return err == nil
		})
		l.waitFor("the span of "+requestID, func() bool {
			return l.count(`SELECT count(*) FROM gateway_spans WHERE kind='request' AND request_id=$1`, requestID) == 1
		})
	}
	send("pv-follows", messages, map[string]string{promptRenderHeader: token})
	// The client edited the text: the template no longer matches.
	edited := []map[string]string{{"role": "system", "content": "Something else entirely"}, {"role": "user", "content": "When does my order ship?"}}
	send("pv-edited", edited, map[string]string{promptIDHeader: "rag", promptRevisionHeader: "1"})
	spanOf := func(requestID string) string {
		var id string
		if err := l.sql.QueryRow(t.Context(), `SELECT span_id FROM gateway_spans WHERE kind='request' AND request_id=$1`, requestID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	definition := `"evaluator":{"team_id":"` + l.acmeTeam + `","name":"hallucination","judge_model":"judge","prompt":"QUESTION=[{{prompt.query}}] CONTEXT=[{{prompt.context}}] REV={{prompt.revision}} SOURCE={{prompt.source}} ANSWER={{output}}","output":{"data_type":"boolean"},"scope":"span","filter":"span.kind:request"}`
	test := func(requestID string) map[string]any {
		t.Helper()
		return l.call(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/evaluators/draft/test", `{"mode":"manual","target":{"trace_id":"`+trace+`","span_id":"`+spanOf(requestID)+`"},`+definition+`}`, 200)["rows"].([]any)[0].(map[string]any)
	}
	l.up.mu.Lock()
	before := len(l.up.bodies)
	l.up.mu.Unlock()
	if row := test("pv-follows"); row["status"] != "ok" {
		t.Fatalf("the rendered request: %v", row)
	}
	l.up.mu.Lock()
	judged := strings.Join(l.up.bodies[before:], "\n")
	l.up.mu.Unlock()
	if !strings.Contains(judged, "QUESTION=[When does my order ship?]") || !strings.Contains(judged, "CONTEXT=[Orders ship within 2 business days.]") || !strings.Contains(judged, "REV=1") || !strings.Contains(judged, "SOURCE=rendered") {
		t.Fatalf("the judge did not read the prompt's variables by role: %s", judged)
	}
	if row := test("pv-edited"); row["status"] != "skipped" || row["status_reason"] != "prompt_variables_unavailable" {
		t.Fatalf("the edited request: %v", row)
	}
	// A path of the session scope is refused when saved.
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"s","judge_model":"judge","scope":"session","prompt":"{{prompt.context}} {{output}}","output":{"data_type":"boolean"}}`); got.Code != 400 {
		t.Fatal("a session evaluator over the prompt", got.Code, got.Body.String())
	}
	// (Globex's evaluator over Acme's request span reads no Acme prompt:
	// TestPromptFactsStayInTheTeamPostgres in ee/evals.)
}
