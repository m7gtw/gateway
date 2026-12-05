package gateway

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Second part: the explorer's figures and chart, the comment
// count and queues of a request, the configuration a span ran with and
// request replay, on both span engines with two organizations that share
// a request ID.

func TestTraceReconstructionPostgres(t *testing.T)           { runTraceReconstruction(t, false) }
func TestTraceReconstructionPostgresClickHouse(t *testing.T) { runTraceReconstruction(t, true) }

func runTraceReconstruction(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	l.flags(true)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[traceExplorerFlag], c.Features[evaltypes.EvaluationTracingFlag] = true, true
	})
	for _, team := range []string{l.acmeTeam, l.globTeam} {
		if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":4096,"media":{"max_items":2}}`); got.Code != 200 {
			t.Fatal("policy", got.Code, got.Body.String())
		}
	}
	send := func(token, id, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(id, w.Code, w.Body.String())
		}
	}
	// The same request ID in both organizations.
	send(testToken, "rec-1", l.chatBody("first acme question", nil, "", false))
	send(globexToken, "rec-1", l.chatBody("the globex question", nil, "", false))
	send(testToken, "rec-img", l.chatBody("an acme picture", ladderImage, "image/png", false))
	traceOf := func(team, id string) (string, string) {
		t.Helper()
		var trace, span string
		l.waitFor("the spans of "+id, func() bool {
			var err error
			trace, span, _, err = l.s.traceOfRequest(t.Context(), id, []string{team})
			return err == nil
		})
		return trace, span
	}
	acmeTrace, acmeSpan := traceOf(l.acmeTeam, "rec-1")
	globexTrace, _ := traceOf(l.globTeam, "rec-1")
	traceOf(l.acmeTeam, "rec-img")
	l.captureID(l.acmeTeam, "rec-1")
	l.captureID(l.globTeam, "rec-1")
	l.captureID(l.acmeTeam, "rec-img")
	const chat = `name:"POST /v1/chat/completions"`
	chatQ := "&q=" + url.QueryEscape(chat)

	// --- Figures: percentiles, tokens and cost of the query's rows. ---
	stats := func(cookie, scope string) (int, store.TraceStats, string) {
		got := adminGet(l.s, "/api/v1/admin/traces/facets?scope="+scope+"&stats=true"+chatQ, cookie)
		var body struct {
			Stats store.TraceStats `json:"stats"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &body)
		return got.Code, body.Stats, got.Body.String()
	}
	l.waitFor("three traces", func() bool { _, st, _ := stats(l.admin, "traces"); return st.Rows == 3 })
	for cookie, want := range map[string]int64{l.admin: 3, l.acmeUser: 2, l.globexUser: 1} {
		code, st, raw := stats(cookie, "traces")
		if code != 200 || st.Rows != want || st.DurationP50US <= 0 || st.DurationP95US < st.DurationP50US || st.OutputTokens <= 0 {
			t.Fatal("trace figures", want, code, raw)
		}
	}
	// The same discrete percentiles on both engines: the row ceil(p*n) of
	// the sorted durations, and the rounded mean.
	for _, scope := range []string{"traces", "spans"} {
		got := adminGet(l.s, "/api/v1/admin/traces?limit=200&scope="+scope+chatQ, l.admin)
		var list struct {
			Data []struct {
				DurationUS int64 `json:"duration_us"`
			} `json:"data"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &list)
		durations := []int64{}
		var sum int64
		for _, row := range list.Data {
			durations = append(durations, row.DurationUS)
			sum += row.DurationUS
		}
		slices.Sort(durations)
		n := len(durations)
		_, st, raw := stats(l.admin, scope)
		if n < 3 || int64(n) != st.Rows || st.DurationP50US != durations[(n+1)/2-1] || st.DurationP95US != durations[int(math.Ceil(0.95*float64(n)))-1] || st.DurationAvgUS != int64(math.Round(float64(sum)/float64(n))) {
			t.Fatal(scope+" percentiles", durations, raw)
		}
	}
	if code, st, raw := stats(l.globexUser, "spans"); code != 200 || st.Rows < 1 || st.Rows >= func() int64 { _, all, _ := stats(l.admin, "spans"); return all.Rows }() {
		t.Fatal("span figures stay in the organization", code, raw)
	}
	if got := adminGet(l.s, "/api/v1/admin/traces/facets?scope=traces"+chatQ, l.admin); strings.Contains(got.Body.String(), `"stats"`) {
		t.Fatal("figures without stats=true")
	}

	// --- Chart: one metric by one breakdown. ---
	type chartBody struct {
		Metric  string              `json:"metric"`
		By      string              `json:"by"`
		Unit    string              `json:"unit"`
		Series  []store.ChartSeries `json:"series"`
		Metrics []string            `json:"metrics"`
	}
	chart := func(cookie, extra string) (int, chartBody, string) {
		got := adminGet(l.s, "/api/v1/admin/traces/chart?scope=traces"+chatQ+extra, cookie)
		var body chartBody
		_ = json.Unmarshal(got.Body.Bytes(), &body)
		return got.Code, body, got.Body.String()
	}
	totals := func(b chartBody) map[string]float64 {
		out := map[string]float64{}
		for _, s := range b.Series {
			out[s.Key] = s.Total
			sum := 0.0
			for _, p := range s.Points {
				sum += p.Value
			}
			if b.Metric != "duration" && sum != s.Total {
				t.Fatal("a series' points do not add up to its total", s.Key, sum, s.Total)
			}
		}
		return out
	}
	code, byTeam, raw := chart(l.admin, "&metric=count&by=team")
	if got := totals(byTeam); code != 200 || len(got) != 2 || got[l.acmeTeam] != 2 || got[l.globTeam] != 1 || byTeam.Unit != "rows" {
		t.Fatal("count by team", code, raw)
	}
	code, byTeam, raw = chart(l.acmeUser, "&metric=count&by=team")
	if got := totals(byTeam); code != 200 || len(got) != 1 || got[l.acmeTeam] != 2 || strings.Contains(raw, l.globTeam) {
		t.Fatal("another organization's team in the chart", code, raw)
	}
	code, plain, raw := chart(l.globexUser, "")
	if got := totals(plain); code != 200 || plain.Metric != "count" || plain.By != "none" || len(got) != 1 || plain.Series[0].Total != 1 {
		t.Fatal("default chart", code, raw)
	}
	// Cost is a metric, and a figure, only for a reader who sees cost.
	if code, b, raw := chart(l.admin, "&metric=cost"); code != 400 || strings.Contains(strings.Join(b.Metrics, ","), "cost") {
		t.Fatal("cost charted without usage_valuation", code, raw)
	}
	if _, _, raw := stats(l.admin, "traces"); strings.Contains(raw, `"cost_usd"`) {
		t.Fatal("cost figure without usage_valuation", raw)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["usage_valuation"] = true })
	if code, b, raw := chart(l.admin, ""); code != 200 || !strings.Contains(strings.Join(b.Metrics, ","), "cost") {
		t.Fatal("cost not offered with usage_valuation", code, raw)
	}
	for _, m := range []string{"errors", "duration", "tokens", "cost"} {
		for _, by := range []string{"status", "origin", "model"} {
			if code, b, raw := chart(l.admin, "&metric="+m+"&by="+by); code != 200 || len(b.Series) == 0 && m != "errors" {
				t.Fatal("chart", m, by, code, raw)
			}
		}
	}
	if code, b, raw := chart(l.admin, "&metric=tokens&by=model"); code != 200 || totals(b)["public"] <= 0 {
		t.Fatal("tokens by model", code, raw)
	}
	for _, bad := range []string{"&metric=secrets", "&by=key", "&metric=count&by=team%27%3B--"} {
		if code, _, raw := chart(l.admin, bad); code != 400 {
			t.Fatal("chart accepted", bad, code, raw)
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/traces/chart?scope=spans&metric=count&by=model"+"&q="+url.QueryEscape("span.kind:request"), l.acmeUser); got.Code != 200 || strings.Contains(got.Body.String(), l.globTeam) {
		t.Fatal("span chart", got.Code, got.Body.String())
	}

	// --- Comment count on rows, by team and request. ---
	l.waitFor("the usage event of rec-img", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='rec-img'`) == 1
	})
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/comments", `{"team_id":"`+l.acmeTeam+`","target_type":"request","target_id":"rec-img","content":"check the tone"}`); got.Code != 201 {
		t.Fatal("comment", got.Code, got.Body.String())
	}
	// On the request ID both organizations have, the comment is Acme's:
	// the target is looked up for the team that names it.
	l.waitFor("the usage events of rec-1", func() bool {
		return l.count(`SELECT count(DISTINCT team) FROM gateway_usage_events WHERE request_id='rec-1'`) == 2
	})
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/comments", `{"team_id":"`+l.acmeTeam+`","target_type":"request","target_id":"rec-1","content":"acme note"}`); got.Code != 201 {
		t.Fatal("comment on the shared request ID", got.Code, got.Body.String())
	}
	comments := func(cookie string) map[string]int {
		got := adminGet(l.s, "/api/v1/admin/traces?scope=traces"+chatQ, cookie)
		var p struct {
			Data []struct {
				TeamID        string `json:"team_id"`
				RootRequestID string `json:"root_request_id"`
				Comments      int    `json:"comments"`
			} `json:"data"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &p)
		out := map[string]int{}
		for _, row := range p.Data {
			out[row.TeamID+"/"+row.RootRequestID] = row.Comments
		}
		return out
	}
	if got := comments(l.admin); len(got) != 3 || got[l.acmeTeam+"/rec-1"] != 1 || got[l.globTeam+"/rec-1"] != 0 || got[l.acmeTeam+"/rec-img"] != 1 {
		t.Fatal("comment counts", got)
	}
	if got := comments(l.globexUser); len(got) != 1 || got[l.globTeam+"/rec-1"] != 0 {
		t.Fatal("globex read acme's comment count on the shared request ID", got)
	}

	// --- Queues of a trace's requests. ---
	if got := l.asAdmin("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+l.acmeTeam+`","name":"tone","data_type":"numeric"}`); got.Code != 201 {
		t.Fatal("score config", got.Code, got.Body.String())
	}
	var queue store.AnnotationQueue
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"tone review","score_names":["tone"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &queue) != nil {
		t.Fatal("queue", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/queues/"+queue.ID+"/items", `{"targets":[{"type":"request","id":"rec-1"}]}`); got.Code != 200 {
		t.Fatal("queue item", got.Code, got.Body.String())
	}
	type traceBody struct {
		Queues  []store.RequestQueue  `json:"queues"`
		Replays []store.RequestReplay `json:"replays"`
	}
	trace := func(cookie, id string) (int, traceBody, string) {
		got := adminGet(l.s, "/api/v1/admin/traces/"+id, cookie)
		var b traceBody
		_ = json.Unmarshal(got.Body.Bytes(), &b)
		return got.Code, b, got.Body.String()
	}
	if code, b, raw := trace(l.acmeUser, acmeTrace); code != 200 || len(b.Queues) != 1 || b.Queues[0].QueueID != queue.ID || b.Queues[0].Name != "tone review" || b.Queues[0].RequestID != "rec-1" {
		t.Fatal("the trace's queue", code, raw)
	}
	for _, cookie := range []string{l.globexUser, l.admin} {
		if code, b, raw := trace(cookie, globexTrace); code != 200 || len(b.Queues) != 0 || strings.Contains(raw, "tone review") {
			t.Fatal("acme's queue on globex's request of the same ID", code, raw)
		}
	}
	if code, _, _ := trace(l.globexUser, acmeTrace); code == 200 {
		t.Fatal("globex read acme's trace")
	}

	// --- Configuration at the time of a span. ---
	type configBody struct {
		Recorded     bool     `json:"recorded"`
		Fingerprint  string   `json:"fingerprint"`
		Same         bool     `json:"same"`
		ChangesShown bool     `json:"changes_shown"`
		Changed      []string `json:"changed"`
		Added        []string `json:"added"`
		Removed      []string `json:"removed"`
		Current      struct {
			Fingerprint string `json:"fingerprint"`
		} `json:"current"`
		raw string
	}
	configuration := func(cookie, traceID, spanID string) (int, configBody, string) {
		got := adminGet(l.s, "/api/v1/admin/traces/"+traceID+"/configuration?span_id="+spanID, cookie)
		var b configBody
		_ = json.Unmarshal(got.Body.Bytes(), &b)
		b.raw = got.Body.String()
		return got.Code, b, got.Body.String()
	}
	// The flag turned on after the span is already a change: a test edit
	// publishes a new configuration, as a reload does, so the live
	// fingerprint moves with it.
	code, before, raw := configuration(l.admin, acmeTrace, acmeSpan)
	if code != 200 || !before.Recorded || len(before.Fingerprint) != 16 || before.Same || before.Current.Fingerprint == before.Fingerprint || strings.Join(before.Added, ",") != "features.usage_valuation" {
		t.Fatal("configuration of the span", code, raw)
	}
	l.waitFor("the fingerprint's sections", func() bool {
		return l.count(`SELECT count(*) FROM gateway_config_fingerprints WHERE fingerprint=$1 AND sections ? 'models[public]'`, before.Fingerprint) == 1
	})
	// The stored sections are hashes: no configuration value.
	var sections string
	_ = l.sql.QueryRow(t.Context(), `SELECT sections::text FROM gateway_config_fingerprints WHERE fingerprint=$1`, before.Fingerprint).Scan(&sections)
	if sections == "" || strings.Contains(sections, "judge-model") || strings.Contains(sections, "TEST_VIEWS") {
		t.Fatal("a configuration value in the fingerprint's sections")
	}
	// A new configuration: one model changed and one added (and the flag
	// turned on above, after the span).
	next, err := cloneConfig(l.s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	for i := range next.Models {
		if next.Models[i].ID == "judge" {
			next.Models[i].Targets[0].Model = "judge-model-2"
		}
	}
	next.TeamPolicies = append(next.TeamPolicies, config.TeamPolicy{Team: l.acmeTeam, AllowedModels: []string{"*"}, Scopes: []string{"route:*"}})
	for i := range next.Providers {
		if next.Providers[i].ID == "a" {
			next.Providers[i].APIVersion = "2026-01-01"
		}
	}
	next.Models = append(next.Models, config.Model{ID: "added-later", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "m"}}})
	l.s.config.Store(next)
	code, after, raw := configuration(l.admin, acmeTrace, acmeSpan)
	if code != 200 || after.Same || !after.ChangesShown || after.Fingerprint != before.Fingerprint || after.Current.Fingerprint == before.Fingerprint ||
		strings.Join(after.Changed, ",") != "models[judge],providers[a]" || strings.Join(after.Added, ",") != "features.usage_valuation,models[added-later],team_policies["+l.acmeTeam+"]" || len(after.Removed) != 0 || strings.Contains(raw, "judge-model") {
		t.Fatal("configuration diff", code, raw)
	}
	// The policies the request read, then against now.
	wantPolicies := `"policies":[{"section":"team_policies[` + l.acmeTeam + `]","state":"added"},{"section":"models[public]","state":"unchanged"},{"section":"providers[a]","state":"changed"}]`
	if !strings.Contains(raw, wantPolicies) || !strings.Contains(before.raw, `{"section":"providers[a]","state":"unchanged"}`) {
		t.Fatal("the policies the request read", raw, before.raw)
	}
	// A team administrator learns that it changed and which of its own
	// request's policies did, not the other sections.
	if code, b, raw := configuration(l.acmeUser, acmeTrace, acmeSpan); code != 200 || b.Same || b.ChangesShown || strings.Contains(raw, "models[judge]") || strings.Contains(raw, "added-later") || !strings.Contains(raw, wantPolicies) {
		t.Fatal("configuration sections shown to a team role", code, raw)
	}
	if code, _, raw := configuration(l.globexUser, acmeTrace, acmeSpan); code != 404 || strings.Contains(raw, before.Fingerprint) {
		t.Fatal("globex read the configuration of acme's span", code, raw)
	}
	if code, _, _ := configuration(l.admin, acmeTrace, "zz"); code != 400 {
		t.Fatal("invalid span id", code)
	}

	// A span with the origin replay is accepted by the live table and by
	// the copy kept past retention.
	if n := l.count(`SELECT count(*) FROM pg_constraint WHERE conrelid IN ('gateway_spans'::regclass,'gateway_spans_retained'::regclass) AND conname LIKE '%origin_check' AND pg_get_constraintdef(oid) LIKE '%replay%'`); n != 2 {
		t.Fatal("the origin check of both span tables accepts replay", n)
	}

	// --- Replay. ---
	type replayBody struct {
		RequestID string `json:"request_id"`
		TraceID   string `json:"trace_id"`
		Status    int    `json:"status"`
		Origin    string `json:"origin"`
		Output    string `json:"output"`
		ReplayOf  struct {
			RequestID string `json:"request_id"`
			TeamID    string `json:"team_id"`
		} `json:"replay_of"`
	}
	replay := func(cookie, csrf, id, body string) (int, replayBody, string) {
		got := l.do(cookie, csrf, "POST", "/api/v1/admin/requests/"+id+"/replay", body)
		var b replayBody
		_ = json.Unmarshal(got.Body.Bytes(), &b)
		return got.Code, b, got.Body.String()
	}
	usageBefore := l.count(`SELECT count(*) FROM gateway_usage_events`)
	if code, _, raw := replay(l.acmeUser, l.acmeUserCSRF, "rec-1", ""); code != 404 || !strings.Contains(raw, "feature_disabled") {
		t.Fatal("replay with the flag off", code, raw)
	}
	if code, b, _ := trace(l.acmeUser, acmeTrace); code != 200 || len(b.Replays) != 0 {
		t.Fatal("replays with the flag off")
	}
	live := l.s.config.Load()
	live.Features[requestReplayFlag] = true
	l.s.base.Features[requestReplayFlag] = true
	_, viewer := namedConsoleUser(t, l.s, l.admin, l.csrf, "viewer")
	_, operator := namedConsoleUser(t, l.s, l.admin, l.csrf, "operator")
	for name, cookie := range map[string]string{"viewer": viewer, "operator": operator} {
		if code, _, raw := replay(cookie, strings.Split(cookie, ".")[2], "rec-1", ""); code != 403 {
			t.Fatal(name+" replayed", code, raw)
		}
	}
	// No CSRF token, and the admin API token.
	if got := l.do(l.acmeUser, "", "POST", "/api/v1/admin/requests/rec-1/replay", ""); got.Code != 403 {
		t.Fatal("replay without the CSRF token", got.Code)
	}
	// Another organization's request, by an ID only Acme has.
	if code, _, raw := replay(l.globexUser, l.globexUserCSRF, "rec-img", ""); code != 409 || !strings.Contains(raw, "content_not_captured") {
		t.Fatal("globex replayed acme's request", code, raw)
	}
	if code, _, raw := replay(l.globexUser, l.globexUserCSRF, "rec-1", `{"team_id":"`+l.acmeTeam+`"}`); code != 409 && code != 403 {
		t.Fatal("globex replayed acme's request by naming its team", code, raw)
	}
	// Images are kept apart from the body: refused with the reason.
	if code, _, raw := replay(l.acmeUser, l.acmeUserCSRF, "rec-img", ""); code != 409 || !strings.Contains(raw, "content_not_replayable") {
		t.Fatal("replay of a request with media", code, raw)
	}
	if code, _, raw := replay(l.acmeUser, l.acmeUserCSRF, "never-sent", ""); code != 409 || !strings.Contains(raw, "content_not_captured") {
		t.Fatal("replay of an unknown request", code, raw)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events`); n != usageBefore {
		t.Fatal("a refused replay made a request", n-usageBefore)
	}
	// The organization admin of Acme holds the permission inside its
	// organization (the refusal is the content's, not the role's) and
	// reaches nothing of Globex.
	if code, _, raw := replay(l.orgAdmin, l.orgAdminCSRF, "rec-img", ""); code != 409 || !strings.Contains(raw, "content_not_replayable") {
		t.Fatal("organization admin on its own request", code, raw)
	}
	if code, _, raw := replay(l.orgAdmin, l.orgAdminCSRF, "rec-1", `{"team_id":"`+l.globTeam+`"}`); code != 409 || !strings.Contains(raw, "content_not_captured") {
		t.Fatal("organization admin replayed another organization's request", code, raw)
	}
	// The global administrator has both teams' rec-1: the team is named.
	if code, _, raw := replay(l.admin, l.csrf, "rec-1", ""); code != 409 || !strings.Contains(raw, "replay_team_required") {
		t.Fatal("ambiguous replay", code, raw)
	}
	// However many records of the ID one team has: three more Acme
	// requests reuse it, and the other team's is still seen.
	firstCapture := l.captureID(l.acmeTeam, "rec-1")
	for i := 0; i < 3; i++ {
		send(testToken, "rec-1", l.chatBody("acme reuses the request ID", nil, "", false))
	}
	l.waitFor("four Acme records of rec-1", func() bool {
		return l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id='rec-1' AND team_id=$1`, l.acmeTeam) == 4
	})
	if code, _, raw := replay(l.admin, l.csrf, "rec-1", ""); code != 409 || !strings.Contains(raw, "replay_team_required") {
		t.Fatal("ambiguous replay with one team's records first", code, raw)
	}
	// A record that is not this team's, or not this request's, is not
	// replayed by naming it.
	if code, _, raw := replay(l.acmeUser, l.acmeUserCSRF, "rec-1", `{"capture_id":"`+l.captureID(l.globTeam, "rec-1")+`"}`); code != 409 || !strings.Contains(raw, "content_not_captured") {
		t.Fatal("replay of another team's record by its ID", code, raw)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE origin='replay'`); n != 0 {
		t.Fatal("a refused replay made a request", n)
	}
	// The record the trace names is the one replayed: the first question,
	// not the newest request that reused the ID.
	code, done, raw := replay(l.acmeUser, l.acmeUserCSRF, "rec-1", `{"capture_id":"`+firstCapture+`"}`)
	if code != 200 || done.Status != 200 || done.Origin != "replay" || done.RequestID == "" || done.RequestID == "rec-1" || len(done.TraceID) != 32 || done.TraceID == acmeTrace ||
		done.ReplayOf.RequestID != "rec-1" || done.ReplayOf.TeamID != l.acmeTeam || !strings.Contains(done.Output, ladderAnswer) {
		t.Fatal("replay", code, raw)
	}
	if _, _, shown := l.reveal(l.acmeUser, l.captureID(l.acmeTeam, done.RequestID)); !strings.Contains(shown, "first acme question") || strings.Contains(shown, "acme reuses the request ID") {
		t.Fatal("the replay sent another record's request")
	}
	// A new request of the operator: its own key ID and principal, never
	// the original caller's, with origin replay and its parent.
	l.waitFor("the replay's usage event", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND team=$2 AND origin='replay' AND parent_request_id='rec-1' AND key_id LIKE 'replay:%' AND key_id<>'test' AND principal<>'app'`, done.RequestID, l.acmeTeam) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_request_replays WHERE replay_request_id=$1 AND team_id=$2 AND original_request_id='rec-1' AND organization_id=$3 AND status=200`, done.RequestID, l.acmeTeam, l.acme); n != 1 {
		t.Fatal("the replay's link", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_identity_audit WHERE action='request.replay'`); n != 1 {
		t.Fatal("the replay's audit entry", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id LIKE '%view:replay'`); n < 1 {
		t.Fatal("the read of the captured content by the replay is audited", n)
	}
	// The requests that reused the ID are not what was replayed: their
	// traces carry no link.
	if reused, _, _, err := l.s.traceOfRequest(t.Context(), "rec-1", []string{l.acmeTeam}); err != nil || reused == acmeTrace {
		t.Fatal("the newest rec-1 of Acme is a later request", err)
	} else if code, b, raw := trace(l.acmeUser, reused); code != 200 || len(b.Replays) != 0 {
		t.Fatal("a replay link on a request that only shares the ID", code, raw)
	}
	// Links both ways, and never across the shared request ID.
	if code, b, raw := trace(l.acmeUser, acmeTrace); code != 200 || len(b.Replays) != 1 || b.Replays[0].ReplayRequestID != done.RequestID || b.Replays[0].ReplayTraceID != done.TraceID {
		t.Fatal("the original's replays", code, raw)
	}
	replayTrace, replaySpan := traceOf(l.acmeTeam, done.RequestID)
	if replayTrace != done.TraceID {
		t.Fatal("the replay's trace", replayTrace, done.TraceID)
	}
	if code, b, raw := trace(l.acmeUser, replayTrace); code != 200 || len(b.Replays) != 1 || b.Replays[0].OriginalRequestID != "rec-1" || b.Replays[0].OriginalTraceID != acmeTrace || !strings.Contains(raw, `"replay_of":"rec-1"`) {
		t.Fatal("the replay's link to its original", code, raw)
	}
	_ = replaySpan
	for _, cookie := range []string{l.globexUser, l.admin} {
		if code, b, raw := trace(cookie, globexTrace); code != 200 || len(b.Replays) != 0 || strings.Contains(raw, done.RequestID) {
			t.Fatal("acme's replay on globex's request of the same ID", code, raw)
		}
	}
	_, p, _ := l.explore(l.globexUser, q("traces", "origin:replay"))
	if len(p.Data) != 0 {
		t.Fatal("globex lists acme's replay")
	}
	if _, p, raw := l.explore(l.acmeUser, q("traces", "origin:replay")); len(p.Data) != 1 || p.Data[0].RootRequestID != done.RequestID {
		t.Fatal("the replay by origin", raw)
	}
	// The global administrator, naming the team.
	if code, b, raw := replay(l.admin, l.csrf, "rec-1", `{"team_id":"`+l.globTeam+`"}`); code != 200 || b.ReplayOf.TeamID != l.globTeam || b.Status != 200 {
		t.Fatal("replay with the team named", code, raw)
	}
	if n := l.count(`SELECT count(*) FROM gateway_request_replays WHERE organization_id=$1`, l.globex); n != 1 {
		t.Fatal("globex's replay link", n)
	}
}
