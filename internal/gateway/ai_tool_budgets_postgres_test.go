package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// On PostgreSQL, end to end: a team with a Claude Code budget and a
// member with a Copilot budget, requests carrying each tool's User-Agent
// through a fake upstream. The tool's limit refuses at the limit while the
// other tool still passes; a request that names no recognized client is
// outside both tool budgets and still counted by the team's own budget;
// the alert, the status and the usage query read the tool's own counter.
func TestAIToolBudgetsPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":8,"total_tokens":18}}`)
	}))
	t.Cleanup(upstream.Close)
	l := newOrgAdminLabWith(t, upstream.URL)
	ctx := context.Background()
	const (
		claudeUA  = "claude-cli/2.1.0 (external, cli)"
		copilotUA = "GitHubCopilotChat/0.26.7"
		sdkUA     = "openai-python/1.50.0"
	)
	// A quota rate names a provider by a canonical ID of two characters or
	// more; the fixture's is one letter.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Providers[0].ID = "up-main"
		c.Models[0].Targets[0].Provider = "up-main"
	})
	base := l.s.config.Load()
	provider, target := base.Providers[0], base.Models[0].Targets[0]
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"budget_limits", "durable_usage", "quota_management", "usage_valuation", "manual_price_catalog", "session_tracking", "agent_sessions", "span_store", agentRecognitionFlag} {
			c.Features[flag] = true
		}
		// Copilot has no shipped rule: the operator names it by the
		// User-Agent its version sends.
		c.AgentRecognition.Clients = []config.AgentClientRule{{Name: "copilot", UserAgentPrefixes: []string{"GitHubCopilotChat/"}}}
		c.PriceBook = []config.ManualPrice{{ProviderID: provider.ID, ModelID: target.Model, InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
		c.Quotas.Rates = []config.QuotaRate{{ProviderID: provider.ID, Model: target.Model, Connection: config.QuotaConnection(provider), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "ai_tool_v1"}}
	})
	if err := l.s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	adoptQuotaServerBase(t, l.db, l.s)

	team := l.acmeTeam
	alex, _ := l.user(`{"name":"Alex","role":"user","organization_id":"` + l.acme + `","team_ids":["` + team + `"]}`)
	alexKey, alexToken := l.managedKey(team, "public")
	samKey, samToken := l.managedKey(team, "public")
	if _, err := l.db.WriteQuotaAttribution(ctx, store.QuotaAttribution{KeyID: alexKey, UserID: alex}, "ai-tool-attribution"); err != nil {
		t.Fatal(err)
	}
	call := func(token, userAgent, requestID string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"Hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("User-Agent", userAgent)
		r.Header.Set("X-Request-Id", requestID)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		return w
	}
	count := func(query string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := l.sql.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(query, err)
		}
		return n
	}
	counter := func(subject, id string) int64 {
		return count(`SELECT coalesce((SELECT used FROM gateway_quota_counters WHERE subject=$1 AND subject_id=$2 AND dimension='month'),0)`, subject, id)
	}
	teamClaude := `{"id":"eng-claude","subject":"team","subject_id":"` + team + `","budget_usd":"1","budget_period":"month","clients":["claude-code"]}`

	// The flag off: a clients policy is refused before anything is written.
	if got := l.putQuota(l.admin, l.csrf, "eng-claude", teamClaude); got.Code != 422 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatal("clients without the flag", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[config.AIToolBudgetsFlag] = true })
	if err := l.s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	for id, policy := range map[string]string{
		"x-model":    `{"id":"x-model","subject":"model","subject_id":"public","tpm":5,"clients":["claude-code"]}`,
		"x-name":     `{"id":"x-name","subject":"team","subject_id":"` + team + `","tpm":5,"clients":["Claude Code"]}`,
		"x-repeated": `{"id":"x-repeated","subject":"team","subject_id":"` + team + `","tpm":5,"clients":["codex","codex"]}`,
	} {
		if got := l.putQuota(l.admin, l.csrf, id, policy); got.Code != 422 {
			t.Fatal("invalid clients policy", id, got.Code, got.Body.String())
		}
	}

	// The team's own budget, wide; one SDK call under it measures what a
	// call reserves and what it settles at.
	if got := l.putQuota(l.admin, l.csrf, "eng", `{"id":"eng","subject":"team","subject_id":"`+team+`","budget_usd":"1","budget_period":"month"}`); got.Code != 200 {
		t.Fatal("team budget", got.Code, got.Body.String())
	}
	probe := call(samToken, sdkUA, "ai-tool-probe")
	if probe.Code != 200 {
		t.Fatal("probe", probe.Code, probe.Body.String())
	}
	reserved := count(`SELECT reserved_units FROM gateway_quota_reservations WHERE request_id='ai-tool-probe'`)
	settled := counter("team", team)
	// 10 input at US$1 and 8 output at US$2 per million, in 1e-12 USD.
	if settled != 26_000_000 || reserved < settled {
		t.Fatalf("probe settled %d, reserved %d", settled, reserved)
	}
	// A limit of one settled call plus one reservation admits exactly two
	// calls: the second needs its reservation above one settled call, the
	// third above two.
	limit := config.QuotaUSD(settled + reserved)
	if got := l.putQuota(l.admin, l.csrf, "eng-claude", `{"id":"eng-claude","subject":"team","subject_id":"`+team+`","budget_usd":"`+limit+`","budget_period":"month","alert_thresholds":[50],"clients":["claude-code"]}`); got.Code != 200 {
		t.Fatal("team tool budget", got.Code, got.Body.String())
	}
	if got := l.putQuota(l.admin, l.csrf, "alex-copilot", `{"id":"alex-copilot","subject":"user","subject_id":"`+alex+`","budget_usd":"`+limit+`","budget_period":"month","clients":["copilot"]}`); got.Code != 200 {
		t.Fatal("member tool budget", got.Code, got.Body.String())
	}
	_, _, policies := l.orgQuotaVersion(l.admin)
	for _, p := range policies {
		if p.ID == "eng-claude" && (len(p.Clients) != 1 || p.Clients[0] != "claude-code") {
			t.Fatalf("stored policy %+v", p)
		}
	}

	// Claude Code: the team's tool budget refuses its third call.
	for i, id := range []string{"ai-tool-claude-1", "ai-tool-claude-2"} {
		if got := call(samToken, claudeUA, id); got.Code != 200 {
			t.Fatal("claude call", i, got.Code, got.Body.String())
		}
	}
	refused := call(alexToken, claudeUA, "ai-tool-claude-3")
	if refused.Code != 429 || !strings.Contains(refused.Body.String(), "quota_exceeded") || refused.Header().Get("X-Gateway-Quota-Policy") != "eng-claude" || refused.Header().Get("X-Gateway-Quota-Scope") != "client" {
		t.Fatal("claude over the team's tool budget", refused.Code, refused.Header(), refused.Body.String())
	}
	// Copilot still passes for the same member; the member's own Copilot
	// budget then refuses the third call.
	for i, id := range []string{"ai-tool-copilot-1", "ai-tool-copilot-2"} {
		if got := call(alexToken, copilotUA, id); got.Code != 200 {
			t.Fatal("copilot call", i, got.Code, got.Body.String())
		}
	}
	refused = call(alexToken, copilotUA, "ai-tool-copilot-3")
	if refused.Code != 429 || refused.Header().Get("X-Gateway-Quota-Policy") != "alex-copilot" || refused.Header().Get("X-Gateway-Quota-Scope") != "client" {
		t.Fatal("copilot over the member's tool budget", refused.Code, refused.Header(), refused.Body.String())
	}
	// Another member of the team is not under Alex's Copilot budget.
	if got := call(samToken, copilotUA, "ai-tool-copilot-sam"); got.Code != 200 {
		t.Fatal("another member's copilot", got.Code, got.Body.String())
	}
	// A request that names no recognized client leaves both tool budgets,
	// for the member whose two tools are at their limits too. It is the
	// forged User-Agent case: it stays under the team's own budget.
	if got := call(alexToken, sdkUA, "ai-tool-plain"); got.Code != 200 {
		t.Fatal("unrecognized client", got.Code, got.Body.String())
	}

	// The counters: each tool on its own, the team's over every call.
	if got := counter(config.QuotaClientSubject, "team:"+team+"/claude-code"); got != 2*settled {
		t.Fatalf("team claude counter %d, want %d", got, 2*settled)
	}
	if got := counter(config.QuotaClientSubject, "user:"+alex+"/copilot"); got != 2*settled {
		t.Fatalf("member copilot counter %d, want %d", got, 2*settled)
	}
	if got := counter("team", team); got != 7*settled {
		t.Fatalf("team counter %d, want %d (7 answered calls)", got, 7*settled)
	}
	if n := count(`SELECT count(*) FROM gateway_quota_counters WHERE subject=$1`, config.QuotaClientSubject); n == 0 || count(`SELECT count(DISTINCT subject_id) FROM gateway_quota_counters WHERE subject=$1`, config.QuotaClientSubject) != 2 {
		t.Fatal("client counters beyond the two tool budgets", n)
	}
	// Nothing stays reserved: every reservation settled or was never taken.
	if n := count(`SELECT count(*) FROM gateway_quota_reservations WHERE state<>'settled'`); n != 0 {
		t.Fatal("open reservations", n)
	}
	// The 50% threshold of the team's tool budget alerted on its own counter.
	if n := count(`SELECT count(*) FROM gateway_quota_alerts WHERE policy_id='eng-claude' AND subject=$1 AND subject_id=$2 AND threshold=50`, config.QuotaClientSubject, "team:"+team+"/claude-code"); n != 1 {
		t.Fatal("tool budget alerts", n)
	}
	if n := count(`SELECT count(*) FROM gateway_quota_alerts WHERE policy_id='eng-claude' AND subject<>$1`, config.QuotaClientSubject); n != 0 {
		t.Fatal("the tool budget alerted on another counter", n)
	}

	// The status lists each tool budget by client with its own spend.
	status := adminGet(l.s, "/api/admin/quota-policies/status?status_version=5", l.admin)
	var view struct {
		Items []struct {
			ID           string  `json:"id"`
			Client       string  `json:"client"`
			CommittedUSD *string `json:"committed_usd"`
		} `json:"items"`
	}
	if status.Code != 200 || json.Unmarshal(status.Body.Bytes(), &view) != nil {
		t.Fatal("status", status.Code, status.Body.String())
	}
	seen := map[string]string{}
	for _, item := range view.Items {
		if item.CommittedUSD != nil {
			seen[item.ID+"/"+item.Client] = *item.CommittedUSD
		}
	}
	if seen["eng-claude/claude-code"] != config.QuotaUSD(2*settled) || seen["alex-copilot/copilot"] != config.QuotaUSD(2*settled) || seen["eng/"] != config.QuotaUSD(7*settled) {
		t.Fatalf("status %v", seen)
	}
	// An older status version has no client field and leaves the rows out.
	old := adminGet(l.s, "/api/admin/quota-policies/status", l.admin)
	if old.Code != 200 || strings.Contains(old.Body.String(), "eng-claude") || !strings.Contains(old.Body.String(), `"eng"`) {
		t.Fatal("status version 1", old.Code, old.Body.String())
	}

	// The usage query groups requests and cost by client.
	type row struct {
		requests, errors float64
		cost             string
	}
	var byClient map[string]row
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := adminGet(l.s, "/api/v1/admin/analytics/query?group_by=client&metrics=requests,errors,cost_usd&team="+team, l.admin)
		var body struct {
			Rows [][]any `json:"rows"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &body) != nil {
			t.Fatal("usage query", got.Code, got.Body.String())
		}
		byClient = map[string]row{}
		total := 0.0
		for _, r := range body.Rows {
			cost, _ := r[3].(string)
			byClient[r[0].(string)] = row{requests: r[1].(float64), errors: r[2].(float64), cost: cost}
			total += r[1].(float64)
		}
		if total >= 9 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	want := map[string]row{
		"claude-code": {requests: 3, errors: 1, cost: "0.000052"},
		"copilot":     {requests: 4, errors: 1, cost: "0.000078"},
		"":            {requests: 2, errors: 0, cost: "0.000052"},
	}
	for client, w := range want {
		if byClient[client] != w {
			t.Errorf("client %q: %+v, want %+v (all %v)", client, byClient[client], w, byClient)
		}
	}
	if len(byClient) != len(want) {
		t.Errorf("clients %v", byClient)
	}
	// The stored label: the rule's name, and nothing for the SDK calls.
	if n := count(`SELECT count(*) FROM gateway_usage_events WHERE request_id LIKE 'ai-tool-claude-%' AND client='claude-code'`); n != 3 {
		t.Fatal("claude rows", n)
	}
	if n := count(`SELECT count(*) FROM gateway_usage_events WHERE request_id IN ('ai-tool-probe','ai-tool-plain') AND client IS NULL`); n != 2 {
		t.Fatal("rows without a client", n)
	}

	// A User-Agent no rule names, under unknown_client: user_agent_product,
	// is the product token written user-agent:<product>.
	editLiveConfig(l.s, func(c *config.Config) { c.AgentRecognition.UnknownClient = config.AgentUnknownClientUserAgent })
	if got := l.putQuota(l.admin, l.csrf, "eng-sdk", `{"id":"eng-sdk","subject":"team","subject_id":"`+team+`","budget_usd":"`+limit+`","budget_period":"month","clients":["user-agent:openai-python"]}`); got.Code != 200 {
		t.Fatal("product budget", got.Code, got.Body.String())
	}
	if got := call(samToken, sdkUA, "ai-tool-product"); got.Code != 200 {
		t.Fatal("product call", got.Code, got.Body.String())
	}
	if got := counter(config.QuotaClientSubject, "team:"+team+"/user-agent:openai-python"); got != settled {
		t.Fatalf("product counter %d, want %d", got, settled)
	}

	// The flag turned off while a clients policy covers the team: its
	// requests are refused (fail closed), never served without the ceiling,
	// and a team no clients policy names is served as before.
	editLiveConfig(l.s, func(c *config.Config) { c.Features[config.AIToolBudgetsFlag] = false })
	before := counter("team", team)
	if got := call(samToken, sdkUA, "ai-tool-off"); got.Code != 503 || !strings.Contains(got.Body.String(), "quota_unavailable") {
		t.Fatal("served under a clients policy with the flag off", got.Code, got.Body.String())
	}
	if counter("team", team) != before {
		t.Fatal("a refused request was counted")
	}
	_, otherToken := l.managedKey(l.globTeam, "public")
	if got := call(otherToken, claudeUA, "ai-tool-off-other"); got.Code != 200 {
		t.Fatal("another team with the flag off", got.Code, got.Body.String())
	}
	_ = samKey
}
