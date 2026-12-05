package gateway

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// subscriptionRegressionLab is the lab of these regressions: two
// organizations, every sink on, content capture with a key, budgets.
func subscriptionRegressionLab(t *testing.T) (*tenantLab, *planUpstream, *lockedBuffer) {
	t.Setenv("TEST_SUBSCRIPTION_CONTENT_KEY", strings.Repeat("5c", 32))
	upstream := newPlanUpstream(t)
	l := newTenantLab(t, upstream.server.URL+"/v1")
	pinToFake(l.s, upstream)
	logs := &lockedBuffer{}
	l.s.log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Providers[0].ID = "up-main"
		c.Models[0].Targets[0].Provider = "up-main"
		c.Models[0].Targets[0].Model = "claude-plan"
		planConfig(c)
		for _, flag := range []string{"usage_valuation", "manual_price_catalog", "pricing_coverage", "inference_request_metrics", "budget_limits", "tpm_limits", "durable_usage", "quota_management", "quota_native_protocols", "stream_usage"} {
			c.Features[flag] = true
		}
		for _, flag := range []string{"span_store", "session_tracking", "agent_sessions", "agent_recognition", "request_journey", "trace_explorer", "content_capture"} {
			c.Features[flag] = true
		}
		c.Features["openai_responses"] = true
		c.Providers = append(c.Providers, config.Provider{ID: "chatgpt-plan", Protocol: "openai", BaseURL: "https://chatgpt.com/backend-api/codex", Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}})
		c.Models = append(c.Models, config.Model{ID: "gpt-plan", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "chatgpt-plan", Model: "gpt-plan"}}})
		for i := range c.Keys {
			c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "gpt-plan")
		}
		c.Storage.ContentEncryptionKeyEnv = "TEST_SUBSCRIPTION_CONTENT_KEY"
		c.ContentCapture.Policies = []config.ContentCapturePolicy{{Team: l.acmeTeam, Capture: "both", RetentionDays: 30}, {Team: l.globTeam, Capture: "both", RetentionDays: 30}}
	})
	base := l.s.config.Load()
	provider, target := base.Providers[0], base.Models[0].Targets[0]
	editLiveConfig(l.s, func(c *config.Config) {
		c.PriceBook = []config.ManualPrice{
			{ProviderID: provider.ID, ModelID: target.Model, InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "plan", ModelID: "claude-plan", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
		}
		c.Quotas.Rates = []config.QuotaRate{{ProviderID: provider.ID, Model: target.Model, Connection: config.QuotaConnection(provider), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "subscription_v1"}}
	})
	if err := l.s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	adoptQuotaServerBase(t, l.db, l.s)
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	pinToFake(l.s, upstream)
	return l, upstream, logs
}

// A request a person's plan paid for, served while budgets were off, is not
// charged to a dollar budget by the catch-up pass when budgets come back.
// The configuration refuses a dollar rate for a plan connection; one is set
// past validation here, so the pass itself is what is proven.
func TestSubscriptionBackfillNeverChargesACoveredRequest(t *testing.T) {
	l, _, _ := subscriptionRegressionLab(t)
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) {
		for _, p := range c.Providers {
			if p.ID == "plan" {
				c.Quotas.Rates = append(c.Quotas.Rates, config.QuotaRate{ProviderID: "plan", Model: "claude-plan", Connection: config.QuotaConnection(p), InputUSDPerMillion: "10000", OutputUSDPerMillion: "10000", Revision: "subscription_plan"})
			}
		}
	})
	if err := l.s.config.Load().Validate(); err == nil {
		t.Fatal("a dollar rate for a plan connection passed validation")
	}
	adoptQuotaServerBase(t, l.db, l.s)
	if got := l.putQuota(l.admin, l.csrf, "acme-usd", `{"id":"acme-usd","subject":"team","subject_id":"`+l.acmeTeam+`","budget_usd":"1000","budget_period":"month"}`); got.Code != 200 {
		t.Fatal("team budget", got.Code, got.Body.String())
	}
	// Budgets in use: a keyed request reserves.
	r := planRequest("/v1/messages", strings.Replace(planBody, "claude-plan", "public", 1), "", "")
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", "rv-keyed")
	if w := serve(l.s, r); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_quota_reservations`); n == 0 {
		t.Fatal("no reservation")
	}
	// Every quota flag off: an off period opens.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["budget_limits"], c.Features["tpm_limits"], c.Features["tpd_limits"] = false, false, false
	})
	<-l.s.ReconcileQuotaOffPeriods(ctx)
	if n := l.count(`SELECT count(*) FROM gateway_quota_off_periods WHERE ended_at IS NULL`); n != 1 {
		t.Fatalf("open periods %d", n)
	}
	time.Sleep(30 * time.Millisecond)
	pr := planRequest("/v1/messages?plain-usage=1", planBody, testToken, planTokenAlex)
	pr.Header.Set("X-Request-Id", "rv-plan-off")
	if w := serve(l.s, pr); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	l.waitFor("covered row", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='rv-plan-off' AND v.state='covered'`) == 1
	})
	time.Sleep(30 * time.Millisecond)
	editLiveConfig(l.s, func(c *config.Config) { c.Features["budget_limits"] = true })
	<-l.s.ReconcileQuotaOffPeriods(ctx)
	var n int
	var detail string
	_ = l.sql.QueryRow(ctx, `SELECT count(*), coalesce(string_agg(row_to_json(q)::text, ' | '),'') FROM gateway_quota_reservations q WHERE request_id='rv-plan-off'`).Scan(&n, &detail)
	if n != 0 {
		t.Errorf("the covered request was charged by the budget catch-up: %d reservation(s): %s", n, detail)
	}
}

// Nothing of the client's device, account or installation identifiers is
// kept: not in any table, not in a log line, not in the captured content
// a content reader can decrypt. The provider still receives the body as
// sent, and the session ID stays in the captured content.
func TestSubscriptionKeepsNoDeviceOrAccountIdentity(t *testing.T) {
	l, upstream, logs := subscriptionRegressionLab(t)
	ctx := context.Background()
	upstream.answer(200, codexAnswer, map[string]string{"Content-Type": "text/event-stream"})
	cr := codexRequest(codexBody, globexToken, codexToken)
	cr.Header.Set("X-Request-Id", "rv-codex")
	cr.Header.Set("Chatgpt-Account-Id", "ACCTID-made-up-77")
	cr.Header.Set("X-Codex-Turn-Metadata", `{"installation_id":"INSTALL-made-up-77","session_id":"SESS-made-up-77"}`)
	cr.Header.Set("Cookie", "session=COOKIEV-made-up-77")
	if w := serve(l.s, cr); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	upstream.answer(200, newPlanUpstream(t).body, nil)
	pr := planRequest("/v1/messages", planBody, testToken, planTokenAlex)
	pr.Header.Set("X-Request-Id", "rv-claude")
	if w := serve(l.s, pr); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	l.waitFor("rows", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id IN ('rv-codex','rv-claude')`) == 2 && l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id IN ('rv-codex','rv-claude')`) == 2
	})
	time.Sleep(300 * time.Millisecond)
	tables, err := l.sql.Query(ctx, `SELECT quote_ident(tablename) FROM pg_tables WHERE schemaname='public' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		_ = tables.Scan(&name)
		names = append(names, name)
	}
	tables.Close()
	for _, name := range names {
		for _, secret := range []string{"ACCTID-made-up", "INSTALL-made-up", "COOKIEV-made-up", "DEVICE-made-up", "ACCOUNT-made-up", "CODEX-made-up", "ALEX-made-up"} {
			if n := l.count(`SELECT count(*) FROM `+name+` x WHERE x::text LIKE '%'||$1||'%'`, secret); n != 0 {
				t.Errorf("table %s holds %q in %d rows", name, secret, n)
			}
		}
	}
	for _, secret := range []string{"ACCTID-made-up", "INSTALL-made-up", "COOKIEV-made-up"} {
		if strings.Contains(logs.text(), secret) {
			t.Errorf("a log line holds %q", secret)
		}
	}
	// The provider received Claude Code's body as sent.
	if body := string(upstream.last(t).body); !strings.Contains(body, "DEVICE-made-up") || !strings.Contains(body, "ACCOUNT-made-up") {
		t.Errorf("the body reaching the provider changed: %s", body)
	}
	// Decrypt the captured content as the reveal route does.
	keys, err := config.ContentEncryptionKeys(l.s.config.Load().Storage)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"rv-claude", "rv-codex"} {
		var capID string
		if err := l.sql.QueryRow(ctx, `SELECT id FROM gateway_content_captures WHERE request_id=$1`, id).Scan(&capID); err != nil {
			t.Fatal(err)
		}
		rec, err := l.db.RevealContentCapture(ctx, store.ContentCaptureFilter{ID: capID, All: true}, "review", func(string) string { return "received" })
		if err != nil {
			t.Fatal(err)
		}
		plain, err := openContent(keys, rec)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"DEVICE-made-up", "ACCOUNT-made-up", "ACCTID-made-up", "INSTALL-made-up", "CODEX-made-up", "ALEX-made-up"} {
			if strings.Contains(string(plain), secret) {
				t.Errorf("captured content of %s holds %q (readable by a content reader)", id, secret)
			}
		}
		if id == "rv-claude" && !strings.Contains(string(plain), "sess-made-up-0001") {
			t.Errorf("captured content of %s lost the session ID: %s", id, plain)
		}
	}
}

// Tokens of a streamed Messages answer and of a buffered Responses answer
// are recorded, and both are covered.
func TestSubscriptionTokenCountsPostgres(t *testing.T) {
	l, upstream, _ := subscriptionRegressionLab(t)
	// Messages SSE with cache tokens and a final message_delta.
	sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-plan\",\"content\":[],\"usage\":{\"input_tokens\":21,\"cache_read_input_tokens\":0,\"cache_creation_input_tokens\":0,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":33}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	upstream.answer(200, sse, map[string]string{"Content-Type": "text/event-stream"})
	body := strings.Replace(planBody, `"max_tokens":5,`, `"max_tokens":5,"stream":true,`, 1)
	pr := planRequest("/v1/messages?beta=true", body, testToken, planTokenAlex)
	pr.Header.Set("X-Request-Id", "rv-sse")
	if w := serve(l.s, pr); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// Responses JSON (non-stream).
	js := `{"id":"resp_2","object":"response","created_at":1,"model":"gpt-plan","status":"completed","store":false,"output":[{"id":"msg_2","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":41,"input_tokens_details":{"cached_tokens":0},"output_tokens":9,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":50}}`
	upstream.answer(200, js, map[string]string{"Content-Type": "application/json"})
	cr := codexRequest(strings.Replace(codexBody, `"stream":true`, `"stream":false`, 1), globexToken, codexToken)
	cr.Header.Set("X-Request-Id", "rv-json")
	cr.Header.Set("Accept", "application/json")
	if w := serve(l.s, cr); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	l.waitFor("rows", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id IN ('rv-sse','rv-json')`) == 2
	})
	for id, want := range map[string][2]int64{"rv-sse": {21, 33}, "rv-json": {41, 9}} {
		var in, out *int64
		var state string
		_ = l.sql.QueryRow(context.Background(), `SELECT e.input_tokens,e.output_tokens,coalesce(v.state,'') FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id=$1`, id).Scan(&in, &out, &state)
		if in == nil || out == nil || *in != want[0] || *out != want[1] || state != "covered" {
			t.Errorf("%s: tokens %v/%v state %q, want %v covered", id, shown(in), shown(out), state, want)
		}
	}
}
