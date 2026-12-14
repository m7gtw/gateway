package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Under a budget the answer is held until the request is recorded, so the
// known cost goes out as an ordinary header with the Content-Length, and no
// trailer is announced.
func TestResponseCostIsAHeaderOnAHeldAnswerWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Ratelimit-Remaining-Requests", "41")
		io.WriteString(w, `{"id":"c","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`)
	}))
	defer upstream.Close()
	u := &dialectUpstream{srv: upstream}
	s := quotaServer(t, u, "chat", "openai", db, url, quotaMatrixBase(t, u, true))
	c := s.config.Load()
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: "up-openai", ModelID: "model-1", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	c.Server.ResponseHeaders = config.ResponseHeaders{ProviderRateLimits: true, Attempts: true, ServedTarget: true, Cost: true}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	method, path, body := quotaIngressRequest("chat", false, false)
	req, _ := http.NewRequest(method, gateway.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	h := resp.Header
	if resp.StatusCode != 200 || h.Get("X-Gateway-Quota-Reservation") == "" || !strings.Contains(string(raw), `"content":"ok"`) {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	// 9 input tokens at 1 USD and 4 output tokens at 2 USD per million.
	if h.Get(costHeader) != "0.000017" || resp.ContentLength != int64(len(raw)) || len(resp.Trailer) != 0 {
		t.Fatalf("cost %q length %d trailer %v", h.Get(costHeader), resp.ContentLength, resp.Trailer)
	}
	if h.Get(attemptsHeader) != "1" || h.Get(servedModelHeader) != "model-1" || h.Get("X-Ratelimit-Remaining-Requests") != "41" {
		t.Fatalf("details: %v", h)
	}
}

// Under a budget the answer is already held: with body_cost the same cost is
// in the body, the length is the rewritten body's, and the reservation
// settles on the provider's usage as before.
func TestBodyCostOnAHeldAnswerWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	const answer = `{"id":"c","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}))
	defer upstream.Close()
	u := &dialectUpstream{srv: upstream}
	s := quotaServer(t, u, "chat", "openai", db, url, quotaMatrixBase(t, u, true))
	c := s.config.Load()
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: "up-openai", ModelID: "model-1", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true, BodyCost: true}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	post := func() (*http.Response, string) {
		t.Helper()
		method, path, body := quotaIngressRequest("chat", false, false)
		req, _ := http.NewRequest(method, gateway.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}
	resp, body := post()
	h := resp.Header
	want := answer[:len(answer)-1] + `,"gateway_cost_usd":"0.000017"}`
	if resp.StatusCode != 200 || h.Get("X-Gateway-Quota-Reservation") == "" || body != want {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if h.Get(costHeader) != "0.000017" || h.Get(bodyCostHeader) != streamCostMember || resp.ContentLength != int64(len(body)) || len(resp.Trailer) != 0 {
		t.Fatalf("cost %q member header %q length %d of %d trailer %v", h.Get(costHeader), h.Get(bodyCostHeader), resp.ContentLength, len(body), resp.Trailer)
	}
	// Off: the held answer is the provider's, byte for byte.
	c.Server.ResponseHeaders.BodyCost = false
	if resp, body = post(); body != answer || resp.Header.Get(bodyCostHeader) != "" || resp.Header.Get(costHeader) != "0.000017" || resp.ContentLength != int64(len(answer)) {
		t.Fatalf("off: %s %v", body, resp.Header)
	}
}

// With server.response_headers.quota_remaining, an answer the quota admitted
// says, per dimension, the least that the caller's own policies (its key,
// its team) have left after this request's reservation. A global or provider
// budget, the operator's inventory, never shows, and with the setting off
// nothing does.
func TestQuotaRemainingHeadersWithPostgres(t *testing.T) {
	for _, on := range []bool{false, true} {
		g := newModerationGuard(t, []string{"tpm_limits", "tpd_limits", "budget_limits", "global_budget_limits", "provider_budget_limits"}, func(c *config.Config) {
			c.Guardrails[0].Disabled = true
			c.Server.ResponseHeaders.QuotaRemaining = on
			c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{
				{ID: "key-tpm", Subject: "key", SubjectID: "test", TPM: 100_000},
				{ID: "team-tpm", Subject: "team", SubjectID: "platform", TPM: 50_000, TPD: 1_000_000},
				{ID: "key-day", Subject: "key", SubjectID: "test", BudgetUSD: "1", BudgetPeriod: "day"},
				{ID: "everyone", Subject: "global", SubjectID: "gateway", BudgetUSD: "1000", BudgetPeriod: "month"},
				{ID: "provider", Subject: "provider", SubjectID: "upstream", BudgetUSD: "500", BudgetPeriod: "month"},
			}}
			c.Quotas.Rates = []config.QuotaRate{{ProviderID: "upstream", Model: "upstream-model", Connection: config.QuotaConnection(c.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "remaining-v1"}}
		})
		w := g.chat("remaining-" + map[bool]string{false: "off", true: "on"}[on])
		if w.Code != 200 || w.Header().Get("X-Gateway-Quota-Reservation") == "" {
			t.Fatal(w.Code, w.Body.String())
		}
		h := w.Header()
		if !on {
			for _, name := range quotaRemainingHeaders {
				if h.Get(name) != "" {
					t.Fatalf("%s sent while off", name)
				}
			}
			continue
		}
		// The oracle is the stored reservation: the counters were empty.
		var tokens, units int64
		if err := g.conn.QueryRow(context.Background(), `SELECT reserved_tokens,reserved_units FROM gateway_quota_reservations WHERE request_id='remaining-on'`).Scan(&tokens, &units); err != nil {
			t.Fatal(err)
		}
		dollar, _ := config.QuotaDecimalUnits("1")
		want := map[string]string{
			"X-Gateway-Quota-Remaining-Tokens-Minute": strconv.FormatInt(50_000-tokens, 10),
			"X-Gateway-Quota-Remaining-Tokens-Day":    strconv.FormatInt(1_000_000-tokens, 10),
			"X-Gateway-Quota-Remaining-USD-Day":       config.QuotaUSD(dollar - units),
		}
		for _, name := range quotaRemainingHeaders {
			if h.Get(name) != want[name] {
				t.Errorf("%s = %q, want %q", name, h.Get(name), want[name])
			}
		}
	}
}

// server.response_headers is edited at run time: the admin API stores the
// whole block, the next answer follows it with no restart, GET names each
// part's source and the version, a repeated save records once, a stale one
// conflicts, an invalid one is refused, and a revert gives the YAML back.
func TestResponseHeadersAtRunTimeWithPostgres(t *testing.T) {
	const token = "gw_admin_response_headers_token_entropy"
	t.Setenv("TEST_RUNTIME_HEADERS_ADMIN", sha256Hex(token))
	t.Setenv("TEST_RUNTIME_HEADERS_SESSION", strings.Repeat("s", 40))
	g := newModerationGuard(t, []string{"tpm_limits", "ui"}, func(c *config.Config) {
		c.Guardrails[0].Disabled = true
		c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "key-tpm", Subject: "key", SubjectID: "test", TPM: 100_000}}}
		c.Admin = config.Admin{TokenSHA256Env: "TEST_RUNTIME_HEADERS_ADMIN", SessionKeyEnv: "TEST_RUNTIME_HEADERS_SESSION", AllowInsecureHTTP: true}
	})
	login := adminProviderRequest(g.s, "POST", "/api/admin/login", "", "", `{"token":"`+token+`"}`)
	if login.Code != 200 {
		t.Fatal("login", login.Code, login.Body.String())
	}
	cookie := login.Result().Cookies()[0].String()
	csrf := strings.Split(cookie, ".")[1]
	type view struct {
		Version         int64                         `json:"version"`
		ResponseHeaders config.ResponseHeadersPolicy  `json:"response_headers"`
		Override        *config.ResponseHeadersPolicy `json:"override"`
		YAML            config.ResponseHeadersPolicy  `json:"yaml"`
		Sources         map[string]string             `json:"sources"`
		Restart         bool                          `json:"restart_required"`
	}
	read := func() view {
		t.Helper()
		got := adminProviderRequest(g.s, "GET", "/api/v1/admin/response-headers/settings", cookie, csrf, "")
		var v view
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil {
			t.Fatal("GET", got.Code, got.Body.String())
		}
		return v
	}
	write := func(method string, version int64, block string) *httptest.ResponseRecorder {
		body := `{"version":` + strconv.FormatInt(version, 10)
		if block != "" {
			body += `,"response_headers":` + block
		}
		return adminProviderRequest(g.s, method, "/api/v1/admin/response-headers/settings", cookie, csrf, body+"}")
	}
	audits := func(action string) int {
		var n int
		if err := g.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action=$1`, action).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	remaining := func(requestID string) string {
		t.Helper()
		w := g.chat(requestID)
		if w.Code != 200 {
			t.Fatal(requestID, w.Code, w.Body.String())
		}
		return w.Header().Get("X-Gateway-Quota-Remaining-Tokens-Minute")
	}
	quotaOn := `{"provider_rate_limits":false,"attempts":false,"served_target":false,"cost":false,"stream_cost":false,"body_cost":false,"quota_remaining":true}`

	before := read()
	if before.Override != nil || before.ResponseHeaders.QuotaRemaining || before.Sources["quota_remaining"] != "default" || before.Restart {
		t.Fatalf("YAML in force: %+v", before)
	}
	if got := remaining("runtime-off"); got != "" {
		t.Fatal("quota remaining sent while off:", got)
	}
	if got := write("PUT", before.Version, quotaOn); got.Code != 204 {
		t.Fatal("PUT", got.Code, got.Body.String())
	}
	if left, err := strconv.Atoi(remaining("runtime-on")); err != nil || left <= 0 || left >= 100_000 {
		t.Fatal("quota remaining after the change:", left, err)
	}
	after := read()
	if after.Version != before.Version+1 || after.Override == nil || !after.ResponseHeaders.QuotaRemaining || after.YAML.QuotaRemaining || after.Sources["quota_remaining"] != "console" || audits("response_headers.set") != 1 {
		t.Fatalf("override in force: %+v", after)
	}
	// The same block again, even at the version read before it, records
	// nothing; another block at that version conflicts.
	if got := write("PUT", before.Version, quotaOn); got.Code != 204 || read().Version != after.Version || audits("response_headers.set") != 1 {
		t.Fatal("a repeated save wrote again", got.Code, got.Body.String())
	}
	if got := write("PUT", before.Version, strings.Replace(quotaOn, `"cost":false`, `"cost":true`, 1)); got.Code != 409 {
		t.Fatal("a stale save:", got.Code, got.Body.String())
	}
	for name, block := range map[string]string{
		"stream cost without cost": strings.Replace(quotaOn, `"stream_cost":false`, `"stream_cost":true`, 1),
		"a part missing":           `{"quota_remaining":true}`,
		"a null part":              strings.Replace(quotaOn, `"attempts":false`, `"attempts":null`, 1),
	} {
		if got := write("PUT", after.Version, block); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_response_headers_settings") {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if got := adminProviderRequest(g.s, "PUT", "/api/v1/admin/response-headers/settings", cookie, csrf, `{"version":`+strconv.FormatInt(after.Version, 10)+`,"response_headers":`+quotaOn+`,"extra":1}`); got.Code != 400 {
		t.Fatal("an extra member:", got.Code, got.Body.String())
	}
	if got := write("PUT", after.Version, quotaOn); read().Version != after.Version || got.Code != 204 {
		t.Fatal("refusals changed the version")
	}
	// Revert: the YAML again, once.
	if got := write("DELETE", after.Version, ""); got.Code != 204 {
		t.Fatal("DELETE", got.Code, got.Body.String())
	}
	if got := remaining("runtime-reverted"); got != "" {
		t.Fatal("quota remaining sent after the revert:", got)
	}
	reverted := read()
	if reverted.Override != nil || reverted.Sources["quota_remaining"] != "default" || audits("response_headers.revert") != 1 {
		t.Fatalf("reverted: %+v", reverted)
	}
	if got := write("DELETE", reverted.Version, ""); got.Code != 204 || read().Version != reverted.Version || audits("response_headers.revert") != 1 {
		t.Fatal("a second revert wrote")
	}
}
