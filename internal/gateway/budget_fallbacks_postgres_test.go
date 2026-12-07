package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/testwait"
)

// budgetFallbackUpstream answers every protocol with the model it was sent,
// and records that model. Requests for the model named in hold wait for
// release.
type budgetFallbackUpstream struct {
	t       testing.TB
	mu      sync.Mutex
	models  []string
	hold    string
	arrived chan struct{}
	release chan struct{}
}

var geminiPathModel = regexp.MustCompile(`/models/([^:/]+):`)

func (u *budgetFallbackUpstream) sent() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.models...)
}

func (u *budgetFallbackUpstream) last() string {
	sent := u.sent()
	if len(sent) == 0 {
		return ""
	}
	return sent[len(sent)-1]
}

func (u *budgetFallbackUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(raw, &body)
	model := body.Model
	if m := geminiPathModel.FindStringSubmatch(r.URL.Path); m != nil {
		model = m[1]
	}
	u.mu.Lock()
	u.models = append(u.models, model)
	hold := u.hold != "" && model == u.hold
	u.mu.Unlock()
	if hold {
		u.arrived <- struct{}{}
		testwait.Hold(u.t, r, u.release, "u.release")
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/chat/completions") && body.Stream:
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sseEvent("", `{"id":"c1","object":"chat.completion.chunk","model":"`+model+`","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`)+sseEvent("", `{"id":"c1","object":"chat.completion.chunk","model":"`+model+`","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)+sseEvent("", "[DONE]"))
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","created":1,"model":"`+model+`","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
	case strings.HasSuffix(r.URL.Path, "/responses"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_1","object":"response","model":"`+model+`","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
	case strings.HasSuffix(r.URL.Path, "/messages"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","model":"`+model+`","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1}}`)
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"modelVersion":"`+model+`","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}`)
	}
}

// TestBudgetFallbacksPostgres end to end on PostgreSQL: a team's
// requests switch to the cheaper alias of the highest tier its spend has
// reached, on Chat Completions (buffered and streamed), Responses, Messages
// and GenerateContent; the reservation prices the alias that runs; open
// reservations count toward the threshold; a tier alias that cannot serve
// the request is refused before any call; the budget still refuses at
// 100%; another organization's team is untouched; the flag off restores
// the requested alias; the request log records both names.
func TestBudgetFallbacksPostgres(t *testing.T) {
	up := &budgetFallbackUpstream{t: t, arrived: make(chan struct{}, 1), release: make(chan struct{})}
	upstream := httptest.NewServer(up)
	t.Cleanup(upstream.Close)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	t.Setenv("TEST_BUDGET_FALLBACK_DB", url)
	oai := config.Provider{ID: "oai", Protocol: "openai", BaseURL: upstream.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}
	anth := config.Provider{ID: "anth", Protocol: "anthropic", BaseURL: upstream.URL + "/v1", APIVersion: "2023-06-01", APIKeyEnv: "TEST_PROVIDER_KEY"}
	gem := config.Provider{ID: "gem", Protocol: "gemini", BaseURL: upstream.URL + "/v1beta", APIKeyEnv: "TEST_PROVIDER_KEY"}
	text := []string{"chat", "responses"}
	acmeToken, globexToken := "gw_acme_budget_fallback_token_with_entropy", "gw_globex_budget_fallback_token_with_entropy"
	c := &config.Config{Version: 1, Features: map[string]bool{}, Providers: []config.Provider{oai, anth, gem},
		Keys: []config.Key{
			{ID: "acme-key", Principal: "acme-app", Kind: "service_account", Team: "acme-team", SHA256: sha256Hex(acmeToken), AllowedModels: []string{"big", "small", "tiny", "cbig", "csmall", "gbig", "gsmall"}, Scopes: []string{"route:*"}},
			{ID: "globex-key", Principal: "globex-app", Kind: "service_account", Team: "globex-team", SHA256: sha256Hex(globexToken), AllowedModels: []string{"big", "small"}, Scopes: []string{"route:*"}},
		},
		Organizations: []config.Organization{{ID: "acme", Name: "Acme", Teams: []string{"acme-team"}}, {ID: "globex", Name: "Globex", Teams: []string{"globex-team"}}},
		Models: []config.Model{
			{ID: "big", Capabilities: text, Targets: []config.Target{{Provider: "oai", Model: "gpt-big"}}},
			{ID: "small", Capabilities: text, Targets: []config.Target{{Provider: "oai", Model: "gpt-small"}}},
			{ID: "tiny", Capabilities: text, Targets: []config.Target{{Provider: "oai", Model: "gpt-tiny"}}},
			{ID: "cbig", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "anth", Model: "claude-big"}}},
			{ID: "csmall", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "anth", Model: "claude-small"}}},
			{ID: "gbig", Capabilities: []string{"generate_content"}, Targets: []config.Target{{Provider: "gem", Model: "gemini-big"}}},
			{ID: "gsmall", Capabilities: []string{"generate_content"}, Targets: []config.Target{{Provider: "gem", Model: "gemini-small"}}},
		},
	}
	for _, flag := range []string{"budget_limits", "budget_fallbacks", "quota_native_protocols", "quota_streaming", "stream_usage", "organizations", "team_management", "ui", "quota_management", "durable_usage", "usage_analytics"} {
		c.Features[flag] = true
	}
	for capability, flag := range config.InferenceCapabilityFlags {
		if capability == "messages" || capability == "responses" || capability == "generate_content" || capability == "chat" {
			c.Features[flag] = true
		}
	}
	rate := func(p config.Provider, model, in, out string) config.QuotaRate {
		return config.QuotaRate{ProviderID: p.ID, Model: model, Connection: config.QuotaConnection(p), InputUSDPerMillion: in, OutputUSDPerMillion: out, Revision: "fallback_v1"}
	}
	tiers := []config.QuotaBudgetFallback{
		{AtPercent: 50, Model: "small", From: []string{"big"}},
		{AtPercent: 60, Model: "csmall", From: []string{"cbig"}},
		{AtPercent: 70, Model: "gsmall", From: []string{"gbig"}},
		{AtPercent: 80, Model: "tiny", From: []string{"big", "small"}},
	}
	c.Quotas = config.QuotaConfig{
		Policies: []config.QuotaPolicy{
			{ID: "acme-budget", Subject: "team", SubjectID: "acme-team", BudgetUSD: "1", BudgetPeriod: "day", BudgetFallbacks: tiers},
			{ID: "globex-budget", Subject: "team", SubjectID: "globex-team", BudgetUSD: "1", BudgetPeriod: "day", BudgetFallbacks: tiers[:1]},
		},
		// The big models cost 10 times the small ones, so the
		// reservation shows which one was priced.
		Rates: []config.QuotaRate{
			rate(oai, "gpt-big", "10", "10"), rate(oai, "gpt-small", "1", "1"), rate(oai, "gpt-tiny", "0.1", "0.1"),
			rate(anth, "claude-big", "10", "10"), rate(anth, "claude-small", "1", "1"),
			rate(gem, "gemini-big", "10", "10"), rate(gem, "gemini-small", "1", "1"),
		},
	}
	c.Storage.DatabaseURLEnv = "TEST_BUDGET_FALLBACK_DB"
	c.Storage.Database.AdmissionTimeout = gatewaytest.AdmissionTimeout
	c.Storage.Database.AdminTimeout, c.Storage.Database.BackgroundTimeout = gatewaytest.AdmissionTimeout, gatewaytest.AdmissionTimeout
	t.Setenv("TEST_ADMIN_HASH", sha256Hex("fallback-admin-token-with-enough-length-0001"))
	t.Setenv("TEST_SESSION_KEY", strings.Repeat("k", 32))
	bearer := true
	c.Admin = config.Admin{TokenSHA256Env: "TEST_ADMIN_HASH", SessionKeyEnv: "TEST_SESSION_KEY", AllowInsecureHTTP: true, TokenBearer: &bearer}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetStore(db, 0)
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDeclaredOrganizations(ctx, c.Organizations); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	drain := attachEvents(t, s)
	send := func(token, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	day := time.Now().UTC().Truncate(24 * time.Hour)
	const dollar = int64(1_000_000_000_000)
	setUsed := func(team string, percent int64) {
		t.Helper()
		if _, err := conn.Exec(ctx, `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) VALUES('team',$1,'day',$2,$3) ON CONFLICT(subject,subject_id,dimension,window_start) DO UPDATE SET used=EXCLUDED.used`, team, day, dollar/100*percent); err != nil {
			t.Fatal(err)
		}
	}
	used := func(team string) int64 {
		var n int64
		_ = conn.QueryRow(ctx, `SELECT coalesce(sum(used),0) FROM gateway_quota_counters WHERE subject='team' AND subject_id=$1 AND dimension='day'`, team).Scan(&n)
		return n
	}
	// putPolicy writes a policy through the admin API, as the console does.
	putPolicy := func(policy string) *httptest.ResponseRecorder {
		t.Helper()
		catalog, err := db.QuotaCatalog(ctx, c.Quotas)
		if err != nil {
			t.Fatal(err)
		}
		var id struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(policy), &id)
		req := httptest.NewRequest(http.MethodPut, "/api/admin/quota-policies/"+id.ID, strings.NewReader(`{"version":`+strconv.FormatInt(catalog.Version, 10)+`,"base_fingerprint":"`+catalog.BaseFingerprint+`","policy":`+policy+`}`))
		req.Header.Set("Authorization", "Bearer fallback-admin-token-with-enough-length-0001")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	chat := `{"model":"big","messages":[{"role":"user","content":"hi"}],"max_tokens":8}`
	expect := func(name string, got *httptest.ResponseRecorder, upstreamModel, fallback string) {
		t.Helper()
		if got.Code != 200 || up.last() != upstreamModel || got.Header().Get("X-Gateway-Fallback") != fallback {
			t.Fatalf("%s: %d sent %q fallback %q %s", name, got.Code, up.last(), got.Header().Get("X-Gateway-Fallback"), got.Body.String())
		}
	}

	// Below the first tier the requested alias serves.
	setUsed("acme-team", 49)
	expect("below 50%", send(acmeToken, "/v1/chat/completions", chat), "gpt-big", "")
	// From 50%: the first tier; the reservation priced the small model.
	setUsed("acme-team", 50)
	before := used("acme-team")
	got := send(acmeToken, "/v1/chat/completions", chat)
	expect("at 50%", got, "gpt-small", "budget:small")
	if h := got.Header().Get(budgetFallbackHeader); h != "policy=acme-budget; at_percent=50" {
		t.Errorf("tier header %q", h)
	}
	// Settled at the small model's price: 2 in + 1 out at US$1 per million.
	if delta := used("acme-team") - before; delta != 3*1_000_000 {
		t.Errorf("charged %d micro-units, want the small model's 3000000", delta)
	}
	// Streaming and the other routes, at 85%: the highest tier that lists
	// each alias.
	setUsed("acme-team", 85)
	expect("chat stream at 85%", send(acmeToken, "/v1/chat/completions", `{"model":"big","messages":[{"role":"user","content":"hi"}],"max_tokens":8,"stream":true,"stream_options":{"include_usage":true}}`), "gpt-tiny", "budget:tiny")
	expect("responses at 85%", send(acmeToken, "/v1/responses", `{"model":"big","input":"hi","max_output_tokens":16}`), "gpt-tiny", "budget:tiny")
	expect("messages at 85%", send(acmeToken, "/v1/messages", `{"model":"cbig","messages":[{"role":"user","content":"hi"}],"max_tokens":8}`), "claude-small", "budget:csmall")
	expect("generateContent at 85%", send(acmeToken, "/v1beta/models/gbig:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":8}}`), "gemini-small", "budget:gsmall")
	// The tier's own alias, asked for directly, is never switched by its tier.
	expect("tiny asked", send(acmeToken, "/v1/chat/completions", strings.Replace(chat, `"big"`, `"tiny"`, 1)), "gpt-tiny", "")

	// Another organization's team is untouched by Acme's spend.
	setUsed("globex-team", 0)
	expect("globex", send(globexToken, "/v1/chat/completions", chat), "gpt-big", "")

	// Open reservations count: a big request held at the provider reserves
	// its worst case at the big price (US$10 per million tokens), which
	// carries the counter from 49.95% past 50%, and the next request
	// switches while nothing has settled.
	if _, err := conn.Exec(ctx, `UPDATE gateway_quota_counters SET used=$1 WHERE subject='team' AND subject_id='acme-team' AND dimension='day' AND window_start=$2`, dollar/10000*4995, day); err != nil {
		t.Fatal(err)
	}
	up.mu.Lock()
	up.hold = "gpt-big"
	up.mu.Unlock()
	held := make(chan *httptest.ResponseRecorder, 1)
	go func() { held <- send(acmeToken, "/v1/chat/completions", chat) }()
	<-up.arrived
	// Its worst case (the input allowance included) may carry the counter
	// past the next tier too: what matters is that it switched.
	if got := send(acmeToken, "/v1/chat/completions", chat); got.Code != 200 || up.last() == "gpt-big" || !strings.HasPrefix(got.Header().Get("X-Gateway-Fallback"), "budget:") {
		t.Fatalf("while a reservation is open: %d sent %q %q", got.Code, up.last(), got.Header().Get("X-Gateway-Fallback"))
	}
	close(up.release)
	if r := <-held; r.Code != 200 || r.Header().Get("X-Gateway-Fallback") != "" {
		t.Fatalf("held request %d %q", r.Code, r.Header().Get("X-Gateway-Fallback"))
	}
	up.mu.Lock()
	up.hold = ""
	up.mu.Unlock()

	// A tier alias that cannot serve the request is refused before any
	// call: small serves no Messages.
	// The admin API refuses malformed tiers and tiers naming no alias.
	for _, bad := range []string{
		`{"id":"acme-budget","subject":"team","subject_id":"acme-team","budget_usd":"1","budget_period":"day","budget_fallbacks":[{"at_percent":100,"model":"small"}]}`,
		`{"id":"acme-budget","subject":"team","subject_id":"acme-team","budget_usd":"1","budget_period":"day","budget_fallbacks":[{"at_percent":50,"model":"nowhere"}]}`,
		`{"id":"acme-budget","subject":"team","subject_id":"acme-team","budget_usd":"1","budget_period":"day","budget_fallbacks":[{"at_percent":50,"model":"small","extra":1}]}`,
		`{"id":"acme-budget","subject":"team","subject_id":"acme-team","budget_fallbacks":[{"at_percent":50,"model":"small"}],"tpm":10}`,
	} {
		if got := putPolicy(bad); got.Code != 400 && got.Code != 422 {
			t.Fatalf("bad tier accepted: %d %s", got.Code, got.Body.String())
		}
	}
	if got := putPolicy(`{"id":"acme-budget","subject":"team","subject_id":"acme-team","budget_usd":"1","budget_period":"day","budget_fallbacks":[{"at_percent":50,"model":"small","from":["cbig"]}]}`); got.Code != 200 {
		t.Fatalf("tier write: %d %s", got.Code, got.Body.String())
	}
	setUsed("acme-team", 60)
	calls := len(up.sent())
	got = send(acmeToken, "/v1/messages", `{"model":"cbig","messages":[{"role":"user","content":"hi"}],"max_tokens":8}`)
	if got.Code != 422 || !strings.Contains(got.Body.String(), "budget_fallback_unavailable") || got.Header().Get("X-Gateway-Fallback-Refused") != "budget:capability_unsupported" || len(up.sent()) != calls {
		t.Fatalf("capability mismatch: %d %q %s", got.Code, got.Header().Get("X-Gateway-Fallback-Refused"), got.Body.String())
	}
	// A tier alias the key may not use is refused too.
	if got := putPolicy(`{"id":"globex-budget","subject":"team","subject_id":"globex-team","budget_usd":"1","budget_period":"day","budget_fallbacks":[{"at_percent":50,"model":"tiny"}]}`); got.Code != 200 {
		t.Fatalf("tier write: %d %s", got.Code, got.Body.String())
	}
	setUsed("globex-team", 60)
	got = send(globexToken, "/v1/chat/completions", chat)
	if got.Code != 422 || got.Header().Get("X-Gateway-Fallback-Refused") != "budget:model_forbidden" || len(up.sent()) != calls {
		t.Fatalf("forbidden tier alias: %d %q %s", got.Code, got.Header().Get("X-Gateway-Fallback-Refused"), got.Body.String())
	}

	// The budget still refuses at 100%, tier or not.
	if got := putPolicy(`{"id":"acme-budget","subject":"team","subject_id":"acme-team","budget_usd":"1","budget_period":"day","budget_fallbacks":[{"at_percent":50,"model":"small","from":["big"]},{"at_percent":80,"model":"tiny","from":["big","small"]}]}`); got.Code != 200 {
		t.Fatalf("tier write: %d %s", got.Code, got.Body.String())
	}
	setUsed("acme-team", 100)
	if got = send(acmeToken, "/v1/chat/completions", chat); got.Code != 429 || len(up.sent()) != calls {
		t.Fatalf("at 100%%: %d %s", got.Code, got.Body.String())
	}
	// The flag off: the requested alias serves at any share below 100%.
	editLiveConfig(s, func(c *config.Config) { c.Features["budget_fallbacks"] = false })
	setUsed("acme-team", 90)
	expect("flag off", send(acmeToken, "/v1/chat/completions", chat), "gpt-big", "")

	// The request log keeps the requested and the served alias, and the
	// request event names the tier.
	var requested, served string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if conn.QueryRow(ctx, `SELECT coalesce(requested_model,''),model FROM gateway_usage_events WHERE key_id='acme-key' AND model='csmall' LIMIT 1`).Scan(&requested, &served) == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if requested != "cbig" || served != "csmall" {
		t.Errorf("request log requested %q served %q", requested, served)
	}
	found := false
	for _, e := range drain() {
		if f, ok := e["budget_fallback"].(map[string]any); ok && e["requested_model"] == "big" && e["model"] == "small" {
			found = f["policy_id"] == "acme-budget" && f["at_percent"] == 50.0 && f["from"] == "big" && f["to"] == "small"
			if found {
				break
			}
		}
	}
	if !found {
		t.Error("no request event names the budget tier")
	}
}
