package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// What sits around the pipeline, on both span engines: the
// settings API and the embedding lock, snapshots, maps of sessions and of
// an organization, a team's own facet, the admin MCP server, evaluator
// rules that wait for a topic, a dataset and an evaluator from a topic,
// findings raised as alerts, the purge and the erasure.

func TestTopicsFeaturesPostgres(t *testing.T)           { runTopicsFeatures(t, false) }
func TestTopicsFeaturesPostgresClickHouse(t *testing.T) { runTopicsFeatures(t, true) }

func (l *topicsLab) askIn(token, session, text string) string {
	l.t.Helper()
	l.n++
	id := fmt.Sprintf("tf-%04d", l.n)
	body, _ := json.Marshal(map[string]any{"model": "public", "messages": []any{map[string]string{"role": "user", "content": text}}})
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", id)
	if session != "" {
		r.Header.Set("X-Gateway-Session-Id", session)
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		l.t.Fatal("chat", w.Code, w.Body.String())
	}
	return id
}

func (l *topicsLab) traces(n int) {
	l.t.Helper()
	l.waitFor("the spans", func() bool {
		stats, _ := evalsHost(l.s).ExplorerStats(context.Background(), store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{l.acmeTeam, l.globTeam}, From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour),
			Terms: []store.TraceTerm{{Field: "name", Op: store.TermEq, Value: "POST /v1/chat/completions"}}})
		return stats.Rows >= int64(n)
	})
	time.Sleep(1200 * time.Millisecond)
}

func runTopicsFeatures(t *testing.T, analyticsStore bool) {
	l := newTopicsLab(t, analyticsStore)
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{topicsFlag, topicsFindingsFlag, topicsCustomFacetsFlag, "agent_sessions"} {
			c.Features[f] = true
		}
		c.Topics.Refit.MinSummaries = 10
		c.Topics.Findings = config.TopicsFindings{MinUnits: 4, ToolErrorMin: 2}
	})
	post := func(cookie, path, body string) *httptest.ResponseRecorder {
		csrf := strings.Split(cookie, ".")[2]
		switch cookie {
		case l.admin:
			csrf = l.csrf
		case l.acmeUser:
			csrf = l.acmeUserCSRF
		case l.globexUser:
			csrf = l.globexUserCSRF
		case l.orgAdmin:
			csrf = l.orgAdminCSRF
		}
		return l.do(cookie, csrf, "POST", path, body)
	}

	// --- 1. Settings: read, replace, bounds, revert. ---
	var settings struct {
		Version int64               `json:"version"`
		Source  string              `json:"source"`
		Topics  map[string]any      `json:"topics"`
		Lock    map[string]any      `json:"embedding_lock"`
		YAML    config.TopicsConfig `json:"yaml"`
		Flags   map[string]bool     `json:"flags"`
	}
	if code := l.get(l.acmeUser, "/api/v1/admin/topics/settings", &settings); code != 200 || settings.Source != "yaml" || settings.Version != 0 || settings.Topics["summary_model"] != "summariser" || settings.Topics["naming_model"] != "summariser" ||
		settings.Topics["min_topic_members"] != float64(15) || settings.Topics["budget_usd_per_day"] != float64(1) || settings.Lock["locked"] != false {
		t.Fatalf("settings %d %+v", code, settings)
	}
	block := `{"summary_model":"summariser","embedding_model":"embedder","readiness_idle":"1m","min_topic_members":4,"max_maps_per_team":3,"refit":{"min_summaries":10},"worker":{"interval":"1s","batch_size":200},"findings":{"min_units":4,"tool_error_min":2}}`
	// Only a gateway-wide administrator configures.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/topics/settings", `{"version":0,"topics":`+block+`}`); got.Code != 403 {
		t.Fatal("a team administrator changed the settings", got.Code)
	}
	for name, bad := range map[string]string{
		"no version":    `{"topics":` + block + `}`,
		"unknown field": `{"version":0,"topics":{"summary_model":"summariser","mood":1}}`,
		"out of bounds": `{"version":0,"topics":{"min_topic_members":1}}`,
		"unknown model": `{"version":0,"topics":{"summary_model":"nobody"}}`,
		"bad cron":      `{"version":0,"topics":{"refit":{"schedule":"every day"}}}`,
	} {
		if got := l.asAdmin("PUT", "/api/v1/admin/topics/settings", bad); got.Code != 400 {
			t.Fatal("accepted", name, got.Code, got.Body.String())
		}
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/topics/settings", `{"version":7,"topics":`+block+`}`); got.Code != 409 {
		t.Fatal("a stale version", got.Code)
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/topics/settings", `{"version":0,"topics":`+block+`}`); got.Code != 200 {
		t.Fatal("put", got.Code, got.Body.String())
	}
	l.get(l.admin, "/api/v1/admin/topics/settings", &settings)
	if settings.Source != "api" || settings.Version != 1 || settings.Topics["min_topic_members"] != float64(4) || settings.Topics["max_maps_per_team"] != float64(3) || settings.YAML.SummaryModel != "summariser" {
		t.Fatalf("after put %+v", settings)
	}
	// The test's short readiness is not a storable value: back to the YAML.
	if got := l.asAdmin("DELETE", "/api/v1/admin/topics/settings", `{"version":1}`); got.Code != 200 {
		t.Fatal("revert", got.Code, got.Body.String())
	}
	if got := l.asAdmin("DELETE", "/api/v1/admin/topics/settings", `{"version":2}`); got.Code != 404 {
		t.Fatal("a second revert", got.Code)
	}
	// Versions only grow: an editor who read version 1 before the revert
	// cannot overwrite what is written after it.
	l.get(l.admin, "/api/v1/admin/topics/settings", &settings)
	if settings.Source != "yaml" || settings.Version != 2 {
		t.Fatalf("after the revert %+v", settings)
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/topics/settings", `{"version":1,"topics":`+block+`}`); got.Code != 409 {
		t.Fatal("a version read before the revert", got.Code)
	}

	// The summary model of this lab refuses max_tokens and temperature, as
	// newer models do: the call is asked again in the shape the model
	// takes, once per model, and the pipeline goes on.
	l.up.strict.Store(true)
	// --- 2. Traffic: three intents in sessions, two tenants. ---
	for i := 0; i < 36; i++ {
		in := topicsIntents[i%3]
		text := in.asks[(i/3)%len(in.asks)] + fmt.Sprintf(" (ref %d)", 100+i)
		if i%3 == 1 {
			text += " this is wrong"
		}
		l.askIn(testToken, fmt.Sprintf("sess-%02d", i/2), text)
	}
	for i := 0; i < 12; i++ {
		l.askIn(globexToken, "", topicsIntents[3].asks[i%3]+fmt.Sprintf(" (ref %d)", 900+i))
	}
	l.traces(48)

	// --- 3. A team's own facet, versioned. ---
	facet := `{"team_id":"` + l.acmeTeam + `","name":"Product area","prompt":"Name the product area the run is about.","labels":["Billing","Shipping"]}`
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/topics/facets/intent", facet); got.Code != 409 {
		t.Fatal("a custom facet took a built-in key", got.Code)
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "PUT", "/api/v1/admin/topics/facets/area", facet); got.Code != 403 {
		t.Fatal("a facet for another organization's team", got.Code)
	}
	free := `{"team_id":"` + l.acmeTeam + `","name":"Product area","prompt":"Name the product area the run is about."}`
	var saved topicFacetView
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/topics/facets/area", free); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &saved) != nil || saved.Version != 1 || saved.Key != "area" {
		t.Fatal("facet", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/topics/facets/area", strings.Replace(free, "is about.", "is about, in two words.", 1)); got.Code != 200 || !strings.Contains(got.Body.String(), `"version":2`) {
		t.Fatal("a changed prompt keeps its version", got.Code, got.Body.String())
	}
	var facets struct {
		Facets []topicFacetView `json:"facets"`
	}
	l.get(l.globexUser, "/api/v1/admin/topics/facets", &facets)
	if len(facets.Facets) != 5 {
		t.Fatal("another organization sees a team's own facet", len(facets.Facets))
	}
	l.get(l.acmeUser, "/api/v1/admin/topics/facets", &facets)
	if len(facets.Facets) != 6 || facets.Facets[0].Prompt == "" {
		t.Fatal("facets of the team", len(facets.Facets))
	}

	// --- 4. Maps: traces with a custom facet, sessions, an organization's. ---
	var traceMap, sessionMap, orgMap, snapshot topicMapView
	create := func(cookie, body string, into *topicMapView) int {
		got := post(cookie, "/api/v1/admin/topics/maps", body)
		_ = json.Unmarshal(got.Body.Bytes(), into)
		return got.Code
	}
	if code := create(l.acmeUser, `{"team_id":"`+l.acmeTeam+`","name":"Traces","facets":["intent","issues","area","signals"],"small_sample":true}`, &traceMap); code != 201 {
		t.Fatal("trace map", code)
	}
	if code := create(l.acmeUser, `{"team_id":"`+l.acmeTeam+`","name":"Sessions","unit":"session","facets":["intent"],"small_sample":true,"filter":"session:sess-*"}`, &sessionMap); code != 201 {
		t.Fatal("session map", code)
	}
	// An organization's map: its organization admin, never a team's.
	orgBody := `{"scope":"organization","organization_id":"` + l.acme + `","name":"Whole org","facets":["signals"]}`
	if code := create(l.acmeUser, orgBody, &orgMap); code != 403 {
		t.Fatal("a team administrator created an organization's map", code)
	}
	if code := create(l.globexUser, orgBody, &orgMap); code != 403 {
		t.Fatal("another organization created Acme's map", code)
	}
	if code := create(l.orgAdmin, orgBody, &orgMap); code != 201 || orgMap.Scope != "organization" || orgMap.TeamID != "" {
		t.Fatal("organization map", code)
	}
	from, to := time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)
	if code := create(l.acmeUser, `{"team_id":"`+l.acmeTeam+`","name":"Slice","kind":"snapshot","facets":["intent"],"small_sample":true,"window_from":"`+from+`","window_to":"`+to+`","filter":"-session:sess-00"}`, &snapshot); code != 201 || snapshot.Kind != "snapshot" {
		t.Fatal("snapshot", code)
	}
	l.work("the fits", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_maps WHERE last_fit_at IS NOT NULL`) == 4
	})
	// Learned once per model, not per unit: only the calls already in
	// flight when the first refusal came back are refused too.
	if n := l.up.refused.Load(); n < 2 || n > 48 {
		t.Fatal("the parameter shape of the model was not remembered:", n)
	}
	// The snapshot is frozen, reused the stored summaries and never serves
	// a later unit.
	if n := l.count(`SELECT count(*) FROM gateway_topic_maps WHERE id=$1 AND status='complete'`, snapshot.ID); n != 1 {
		t.Fatal("the snapshot is not complete")
	}
	// 36 traces and 18 sessions; the snapshot reuses what the trace map
	// wrote (when it read a unit first, the trace map paid for the facets
	// the snapshot did not ask for).
	if l.up.summaries < 54 || l.up.summaries > 54+34 {
		t.Fatal("summary calls", l.up.summaries)
	}
	if n := l.count(`SELECT count(*) FROM gateway_topic_units WHERE map_id=$1`, snapshot.ID); n != 34 {
		t.Fatal("snapshot units (its filter leaves one session out)", n)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PATCH", "/api/v1/admin/topics/maps/"+snapshot.ID, `{"filter":"status:ok"}`); got.Code != 409 {
		t.Fatal("a snapshot's filter changed", got.Code)
	}
	if got := post(l.acmeUser, "/api/v1/admin/topics/maps/"+snapshot.ID+"/refresh", `{}`); got.Code != 409 {
		t.Fatal("a snapshot was refreshed", got.Code)
	}
	// Sessions: 18 sessions, one unit each, summarised once per session.
	if n := l.count(`SELECT count(*) FROM gateway_topic_units WHERE map_id=$1 AND state='done'`, sessionMap.ID); n != 18 {
		t.Fatal("session units", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_topic_summaries WHERE unit_type='session' AND facet='intent'`); n != 18 {
		t.Fatal("session summaries", n)
	}
	// The organization's map holds units of its teams only.
	if n := l.count(`SELECT count(*) FROM gateway_topic_units WHERE map_id=$1 AND team_id<>$2`, orgMap.ID, l.acmeTeam); n != 0 || l.count(`SELECT count(*) FROM gateway_topic_units WHERE map_id=$1`, orgMap.ID) != 36 {
		t.Fatal("the organization's map read another organization", n)
	}
	var seen struct {
		Maps []topicMapView `json:"maps"`
	}
	l.get(l.acmeUser, "/api/v1/admin/topics/maps", &seen)
	if len(seen.Maps) != 3 {
		t.Fatal("a team administrator sees the organization's map", len(seen.Maps))
	}
	l.get(l.orgAdmin, "/api/v1/admin/topics/maps", &seen)
	if len(seen.Maps) != 4 {
		t.Fatal("the organization admin sees", len(seen.Maps))
	}
	// The custom facet was summarised by the same call as the built-ins.
	var custom topicsList
	l.get(l.acmeUser, "/api/v1/admin/topics/maps/"+traceMap.ID+"/topics?facet=area", &custom)
	if len(custom.Topics) < 3 {
		t.Fatalf("topics of the team's own facet: %+v", custom.Topics)
	}
	// The limit of maps per owner.
	editLiveConfig(l.s, func(c *config.Config) { c.Topics.MaxMapsPerTeam = 3 })
	// A worker pass reads the settings anew.
	l.runNow()
	if code := create(l.acmeUser, `{"team_id":"`+l.acmeTeam+`","name":"One too many","facets":["signals"]}`, &topicMapView{}); code != 409 {
		t.Fatal("the fourth map of a team", code)
	}

	// --- 5. The admin MCP server: the caller's own scope. ---
	mcp := func(cookie, body string) (int, map[string]any) {
		got := post(cookie, "/api/v1/admin/topics/mcp", body)
		var out map[string]any
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	if code, out := mcp(l.acmeUser, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`); code != 200 || out["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatal("initialize", code, out)
	}
	code, out := mcp(l.acmeUser, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if tools := out["result"].(map[string]any)["tools"].([]any); code != 200 || len(tools) != 6 {
		t.Fatal("tools/list", code, out)
	}
	text := func(out map[string]any) (string, bool) {
		res, _ := out["result"].(map[string]any)
		content, _ := res["content"].([]any)
		if len(content) == 0 {
			return "", true
		}
		isErr, _ := res["isError"].(bool)
		return content[0].(map[string]any)["text"].(string), isErr
	}
	_, out = mcp(l.acmeUser, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_topic_maps","arguments":{}}}`)
	if body, isErr := text(out); isErr || strings.Count(body, `"id":"tm_`) != 3 || strings.Contains(body, orgMap.ID) {
		t.Fatal("list_topic_maps", body)
	}
	_, out = mcp(l.globexUser, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_topics","arguments":{"map_id":"`+traceMap.ID+`","facet":"intent"}}}`)
	if body, isErr := text(out); !isErr || !strings.Contains(body, "not_found") {
		t.Fatal("another organization read a map over MCP", body)
	}
	_, out = mcp(l.acmeUser, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"list_topics","arguments":{"map_id":"`+traceMap.ID+`","facet":"intent"}}}`)
	listed, isErr := text(out)
	var intent topicsList
	if isErr || json.Unmarshal([]byte(listed), &intent) != nil || len(intent.Topics) != 3 {
		t.Fatal("list_topics", listed)
	}
	_, member := namedConsoleUser(t, l.s, l.admin, l.csrf, "user", l.acmeTeam)
	_, out = mcp(member, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_topic_summaries","arguments":{"map_id":"`+traceMap.ID+`","facet":"intent","limit":3}}}`)
	if body, isErr := text(out); isErr || strings.Contains(body, `"summary":"`) || strings.Count(body, `"content_hidden":true`) != 3 {
		t.Fatal("a reader without content_sent:read got summary text over MCP", body)
	}
	for _, bad := range []string{`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"delete_everything","arguments":{}}}`, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"list_topics","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"list_topics","arguments":{"map_id":"x","drop":"y"}}}`, `{"jsonrpc":"2.0","id":10,"method":"resources/list"}`} {
		if _, out := mcp(l.acmeUser, bad); out["error"] == nil {
			t.Fatal("accepted", bad, out)
		}
	}
	// The admin API's Bearer token works too (the CLI's path).
	editLiveConfig(l.s, func(c *config.Config) { c.Admin.TokenBearer = tokenBearerOn() })
	ping := httptest.NewRequest("POST", "/api/v1/admin/topics/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":11,"method":"ping"}`))
	ping.Header.Set("Authorization", "Bearer gw_admin_test_token_with_enough_entropy")
	ping.Header.Set("Content-Type", "application/json")
	pong := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(pong, ping)
	if pong.Code != 200 || !strings.Contains(pong.Body.String(), `"result":{}`) {
		t.Fatal("bearer ping", pong.Code, pong.Body.String())
	}

	// --- 6. Two late units, assigned online. (An evaluator that waits for
	// a topic is TestEvaluatorsBounds*.) ---
	refund := ""
	for _, tp := range intent.Topics {
		if name := strings.ToLower(tp.Name); strings.Contains(name, "refund") || strings.Contains(name, "faulty") || strings.Contains(name, "purchase") {
			refund = tp.Name
		}
	}
	if refund == "" {
		t.Fatalf("no refund topic among %+v", intent.Topics)
	}
	l.askIn(testToken, "", "I want a refund for the damaged item I received (ref 777)")
	l.askIn(testToken, "", "Please export my orders from last quarter to CSV (ref 778)")
	l.traces(50)
	l.work("the late units", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_assignments WHERE map_id=$1 AND facet='intent' AND origin='online'`, traceMap.ID) == 2
	})

	// --- 7. A dataset and an evaluator from a topic. ---
	var refundID string
	for _, tp := range intent.Topics {
		if tp.Name == refund {
			refundID = tp.ID
		}
	}
	var ds store.EvalDataset
	if got := post(l.acmeUser, "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"refund cases"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	if got := post(l.acmeUser, "/api/v1/admin/topics/"+refundID+"/dataset", `{"dataset_id":"`+ds.ID+`","limit":5}`); got.Code != 201 && got.Code != 200 {
		t.Fatal("topic to dataset", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_dataset_items WHERE dataset_id=$1 AND position('refund' in lower(input::text))+position('money back' in lower(input::text))+position('broken' in lower(input::text))>0`, ds.ID); n != 5 {
		t.Fatal("dataset items from the topic", n)
	}
	// A reader without content_sent:read imports nothing; another
	// organization does not even see the topic.
	if got := post(member, "/api/v1/admin/topics/"+refundID+"/dataset", `{"dataset_id":"`+ds.ID+`"}`); got.Code != 403 {
		t.Fatal("a member imported a topic", got.Code)
	}
	if got := post(l.globexUser, "/api/v1/admin/topics/"+refundID+"/dataset", `{"dataset_id":"`+ds.ID+`"}`); got.Code != 404 {
		t.Fatal("another organization imported a topic", got.Code)
	}
	var draft struct {
		Evaluator  map[string]any `json:"evaluator"`
		RuleFilter struct {
			Query string `json:"query"`
		} `json:"rule_filter"`
	}
	if got := post(l.acmeUser, "/api/v1/admin/topics/"+refundID+"/evaluator", `{}`); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &draft) != nil || draft.RuleFilter.Query != `topic.intent:"`+refund+`"` ||
		!strings.Contains(draft.Evaluator["prompt"].(string), refund) || !strings.Contains(draft.Evaluator["prompt"].(string), "Examples of runs in this topic") {
		t.Fatal("evaluator draft", got.Code, got.Body.String())
	}

	// --- 8. Findings: a planted case fires once and reopens; its control does not. ---
	alerts := func(source, rule string) int {
		return l.count(`SELECT count(*) FROM gateway_alerts WHERE source=$1 AND rule_id LIKE $2||'%' AND state<>'resolved'`, source, source+":"+rule)
	}
	l.findingsNow()
	// Every topic is new (first seen inside the window) and holds units.
	if n := alerts("topics", "new_topic:"+traceMap.ID); n < 3 {
		t.Fatal("new_topic findings", n)
	}
	// A third of the units complain: negative sentiment has no map with
	// the Sentiment facet here, so none; and nothing failed, so no
	// reliability or cost finding (the control).
	for _, kind := range []string{"tool_errors", "retry_loop", "wasted_spend", "uncached_prompts", "verbose_output", "large_tool_results"} {
		if n := alerts("insights", kind); n != 0 {
			t.Fatal("a finding with nothing planted:", kind, n)
		}
	}
	// An organization map's findings are the organization's alerts, never
	// one of its teams'.
	if n := l.count(`SELECT count(*) FROM gateway_alerts WHERE source='topics' AND rule_id LIKE '%:'||$1 AND (scope<>'organization' OR organization_id<>$2 OR team_id<>'')`, orgMap.ID, l.acme); n != 0 {
		t.Fatal("an organization map's finding raised for a team", n)
	}
	// (One rule per kind serves every team, and a quiet pass of one team
	// resolves only its own: TestFindingsPassPerTeamPostgres in
	// ee/topicsapi.)
	// A second pass adds no alert: one per root cause.
	before := l.count(`SELECT count(*) FROM gateway_alerts`)
	l.findingsNow()
	if n := l.count(`SELECT count(*) FROM gateway_alerts`); n != before {
		t.Fatal("a second pass duplicated alerts", n, before)
	}
	// Muting a topic's findings resolves its alert at the next pass.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PATCH", "/api/v1/admin/topics/"+refundID, `{"findings_muted":true}`); got.Code != 200 {
		t.Fatal("mute", got.Code, got.Body.String())
	}
	l.findingsNow()
	if n := l.count(`SELECT count(*) FROM gateway_alerts WHERE source='topics' AND group_key LIKE '%/'||$1 AND state<>'resolved'`, refundID); n != 0 {
		t.Fatal("a muted topic keeps an open finding", n)
	}
	var kinds struct {
		Enabled bool                `json:"enabled"`
		Kinds   []map[string]string `json:"kinds"`
	}
	if code := l.get(l.acmeUser, "/api/v1/admin/topics/findings", &kinds); code != 200 || !kinds.Enabled || len(kinds.Kinds) != 14 {
		t.Fatal("finding kinds", code, kinds.Enabled)
	}

	// --- 9. Merge, then the embedding lock and the reset. ---
	var other string
	for _, tp := range intent.Topics {
		if tp.ID != refundID {
			other = tp.ID
		}
	}
	if got := post(l.acmeUser, "/api/v1/admin/topics/"+other+"/merge", `{"into":"`+refundID+`"}`); got.Code != 200 {
		t.Fatal("merge", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_topics WHERE id=$1 AND retired_at IS NOT NULL AND merged_into=$2`, other, refundID); n != 1 || l.count(`SELECT count(*) FROM gateway_topic_assignments WHERE topic_id=$1`, other) != 0 {
		t.Fatal("the merged topic is not retired, or keeps units")
	}
	if got := post(l.globexUser, "/api/v1/admin/topics/"+refundID+"/merge", `{"into":"`+refundID+`"}`); got.Code != 404 {
		t.Fatal("another organization merged a topic", got.Code)
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/topics/settings", `{"version":2,"topics":{"summary_model":"summariser","embedding_model":"summariser"}}`); got.Code != 409 || !strings.Contains(got.Body.String(), "embedding_locked") {
		t.Fatal("the embedding model changed over stored summaries", got.Code, got.Body.String())
	}
	if got := l.asAdmin("POST", "/api/v1/admin/topics/reset", `{}`); got.Code != 400 {
		t.Fatal("a reset without its confirmation", got.Code)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/topics/reset", `{"confirm":"delete summaries"}`); got.Code != 403 {
		t.Fatal("a team administrator reset Topics", got.Code)
	}
	mirrored := func() int64 {
		conf := l.s.base.AnalyticsStore
		conn, err := clickhouse.Open(&clickhouse.Options{Addr: conf.Addresses, Auth: clickhouse.Auth{Username: os.Getenv(conf.UsernameEnv), Password: os.Getenv(conf.PasswordEnv)}})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var n uint64
		if err := conn.QueryRow(ctx, "SELECT count() FROM `"+conf.Database+"`.`"+clickhousestore.TopicAssignmentTable+"`").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return int64(n) // #nosec G115 -- a row count
	}
	if analyticsStore {
		l.runNow()
		if mirrored() == 0 {
			t.Fatal("no assignment reached the analytics store")
		}
	}
	// The maps are paused while the reset is checked: the worker pass after
	// it then works no map (a reset map starts over at once) and only
	// brings the analytics store's copy up to date.
	l.exec(`UPDATE gateway_topic_maps SET status='paused',status_reason='reset check' WHERE status='active'`)
	if got := l.asAdmin("POST", "/api/v1/admin/topics/reset", `{"confirm":"delete summaries"}`); got.Code != 200 {
		t.Fatal("reset", got.Code, got.Body.String())
	}
	if !analyticsStore {
		// No copy to clean: the next tick keeps no erasure.
		l.runNow()
		if n := l.count(`SELECT count(*) FROM gateway_topic_mirror_erasures`); n != 0 {
			t.Fatal("erasures kept with no analytics store", n)
		}
	}
	if analyticsStore {
		// The analytics store's copy follows the reset at the next tick.
		l.runNow()
		if n := mirrored(); n != 0 {
			t.Fatal("assignments outlived the reset in the analytics store", n)
		}
		if n := l.count(`SELECT count(*) FROM gateway_topic_mirror_erasures`); n != 0 {
			t.Fatal("an erasure left unapplied", n)
		}
	}
	if n := l.count(`SELECT (SELECT count(*) FROM gateway_topic_summaries)+(SELECT count(*) FROM gateway_topics)+(SELECT count(*) FROM gateway_topic_assignments)`); n != 0 || l.count(`SELECT count(*) FROM gateway_topic_maps`) != 4 {
		t.Fatal("after the reset", n)
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/topics/settings", `{"version":2,"topics":{"summary_model":"summariser","embedding_model":"embedder","embedding_dimensions":96}}`); got.Code != 200 {
		t.Fatal("settings after the reset", got.Code, got.Body.String())
	}
	l.exec(`UPDATE gateway_topic_maps SET status='active',status_reason='' WHERE status='paused' AND status_reason='reset check'`)

	// --- 10. A team map left behind by a team that moves: the former
	// organization's administrator still reads it (the reader scope
	// org:X/T) and cannot change it; the team's new organization does
	// not see it. ---
	movable := l.team("Movable", l.acme)
	var left topicMapView
	if got := l.asAdmin("POST", "/api/v1/admin/topics/maps", `{"team_id":"`+movable+`","name":"Left behind","facets":["signals"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &left) != nil {
		t.Fatal("a map of the movable team", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", "/api/admin/teams/"+movable+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(movable)+`}`); got.Code != 200 {
		t.Fatal("move the team", got.Code, got.Body.String())
	}
	_, secret := l.user(`{"name":"Globex reader of the moved team","role":"team_admin","organization_id":"` + l.globex + `","team_ids":["` + movable + `"]}`)
	newReader, newReaderCSRF := l.login(secret)
	leftListed := func(cookie string) bool {
		var out struct {
			Maps []topicMapView `json:"maps"`
		}
		l.get(cookie, "/api/v1/admin/topics/maps", &out)
		for _, m := range out.Maps {
			if m.ID == left.ID {
				return true
			}
		}
		return false
	}
	if !leftListed(l.orgAdmin) || leftListed(newReader) || leftListed(l.acmeUser) {
		t.Fatal("after the move: former organization", leftListed(l.orgAdmin), "new organization", leftListed(newReader), "another team", leftListed(l.acmeUser))
	}
	for _, path := range []string{"/api/v1/admin/topics/maps/" + left.ID, "/api/v1/admin/topics/maps/" + left.ID + "/topics?facet=signals"} {
		if got := adminGet(l.s, path, l.orgAdmin); got.Code != 200 {
			t.Fatal("the former organization reads", path, got.Code, got.Body.String())
		}
		if got := adminGet(l.s, path, newReader); got.Code != 404 {
			t.Fatal("the new organization reads", path, got.Code)
		}
	}
	if got := l.do(l.orgAdmin, l.orgAdminCSRF, "PATCH", "/api/v1/admin/topics/maps/"+left.ID, `{"name":"Renamed"}`); got.Code != 404 {
		t.Fatal("the former organization changed a map of a team that left", got.Code, got.Body.String())
	}
	if got := l.do(newReader, newReaderCSRF, "DELETE", "/api/v1/admin/topics/maps/"+left.ID, ``); got.Code != 404 {
		t.Fatal("the new organization deleted the map left behind", got.Code)
	}
}
