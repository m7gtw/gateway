package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// End to end: an exhausted per-model allowance answers a Chat
// request through its cheaper fallback alias, charged to the same customer;
// without a fallback it is refused before any provider call; a member TPM
// refuses; writes refuse unknown aliases and limits whose flag is off.
func TestCustomerModelAllowanceFallbackPostgres(t *testing.T) {
	f := newCustomerFixture(t)
	if w := f.admin("PUT", "/trusted-keys/"+f.s.base.Keys[0].ID, `{}`); w.Code != 200 {
		t.Fatal("trust", w.Code, w.Body.String())
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme", `{"name":"Acme"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	put := func(body string, version int) *string {
		path := "/organizations/" + f.team + "/acme/members/alice"
		if version > 0 {
			var m map[string]any
			_ = json.Unmarshal([]byte(body), &m)
			m["version"] = version
			raw, _ := json.Marshal(m)
			body = string(raw)
		}
		w := f.admin("PUT", path, body)
		if w.Code != 200 {
			t.Fatal("member", w.Code, w.Body.String())
		}
		out := w.Body.String()
		return &out
	}
	put(`{"model_allowances":[{"model":"public","budget_usd":"1","budget_period":"day","fallback_model":"cheap"}]}`, 0)
	headers := map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "alice"}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	if w := customerCall(f.s, testToken, request, headers); w.Code != 200 || w.Header().Get("X-Gateway-Fallback") != "" {
		t.Fatal("within allowance", w.Code, w.Body.String())
	}
	var spent int64
	if err := f.conn.QueryRow(context.Background(), `SELECT used FROM gateway_quota_counters WHERE subject='customer_model' AND subject_id=$1 AND dimension='day'`, f.team+"/acme/alice#member#public").Scan(&spent); err != nil || spent != 3_000_000 {
		t.Fatal("allowance counter", spent, err)
	}
	// Exhaust it: the allowance is exactly what was spent.
	put(`{"model_allowances":[{"model":"public","budget_usd":"0.000003","budget_period":"day","fallback_model":"cheap"}]}`, 1)
	before := f.calls.Load()
	w := customerCall(f.s, testToken, request, headers)
	if w.Code != 200 || w.Header().Get("X-Gateway-Fallback") != "allowance:cheap" || f.calls.Load() != before+1 || !strings.Contains(w.Body.String(), "cheap-model") {
		t.Fatal("fallback", w.Code, w.Header(), w.Body.String())
	}
	var model, member string
	if err := f.conn.QueryRow(context.Background(), `SELECT model,coalesce(customer_member,'') FROM gateway_usage_events WHERE request_id LIKE '%.fallback' ORDER BY id DESC LIMIT 1`).Scan(&model, &member); err != nil || model != "cheap" || member != "alice" {
		t.Fatal("fallback usage must name the customer", model, member, err)
	}
	var outer int
	if err := f.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events WHERE customer_member='alice' AND request_id NOT LIKE '%.fallback' AND provider=''`).Scan(&outer); err != nil || outer != 0 {
		t.Fatal("the relayed request must not count twice for the customer", outer, err)
	}
	// Without a fallback the allowance refuses before any provider call.
	put(`{"model_allowances":[{"model":"public","budget_usd":"0.000003","budget_period":"day"}]}`, 2)
	before = f.calls.Load()
	w = customerCall(f.s, testToken, request, headers)
	if w.Code != 429 || w.Header().Get("X-Gateway-Quota-Policy") != "customer:model:member" || f.calls.Load() != before {
		t.Fatal("no fallback", w.Code, w.Header(), w.Body.String())
	}
	// A fallback alias the key may not use is refused, with the original 429.
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Keys[0].AllowedModels = []string{"public"} })
	put(`{"model_allowances":[{"model":"public","budget_usd":"0.000003","budget_period":"day","fallback_model":"cheap"}]}`, 3)
	w = customerCall(f.s, testToken, request, headers)
	if w.Code != 429 || w.Header().Get("X-Gateway-Fallback-Refused") != "allowance:model_forbidden" {
		t.Fatal("forbidden fallback", w.Code, w.Header())
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Keys[0].AllowedModels = []string{"public", "cheap"} })
	// Member TPM: a request estimated above it is refused.
	// Another client name of the same model is charged to the allowance
	// too: the allowance follows the model.
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["model_aliases"] = true })
	editLiveConfig(f.s, func(cfg *config.Config) {
		cfg.Models = append(f.s.config.Load().Models, config.Model{ID: "public-alt", AliasOf: "public"})
	})
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Keys[0].AllowedModels = []string{"public", "cheap", "public-alt"} })
	w = customerCall(f.s, testToken, strings.Replace(request, `"public"`, `"public-alt"`, 1), headers)
	if w.Code != 200 || w.Header().Get("X-Gateway-Fallback") != "allowance:cheap" {
		t.Fatal("the alias escaped the allowance", w.Code, w.Header(), w.Body.String())
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme/members/alias-allowance", `{"model_allowances":[{"model":"public-alt","budget_usd":"1"}]}`); w.Code != 422 {
		t.Fatal("an allowance on an alias_of name", w.Code, w.Body.String())
	}
	put(`{"tpm":1}`, 4)
	before = f.calls.Load()
	w = customerCall(f.s, testToken, request, headers)
	if w.Code != 429 || w.Header().Get("X-Gateway-Quota-Policy") != "customer:member" || w.Header().Get("X-Gateway-Quota-Dimension") != "tokens" || f.calls.Load() != before {
		t.Fatal("member TPM", w.Code, w.Header())
	}
	for name, body := range map[string]string{
		"unknown alias":    `{"model_allowances":[{"model":"ghost","budget_usd":"1"}]}`,
		"unknown fallback": `{"model_allowances":[{"model":"public","budget_usd":"1","fallback_model":"ghost"}]}`,
		"bad amount":       `{"model_allowances":[{"model":"public","budget_usd":"-1"}]}`,
	} {
		if w := f.admin("PUT", "/organizations/"+f.team+"/acme/members/x-"+strings.ReplaceAll(name, " ", "-"), body); w.Code != 422 {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	editLiveConfig(f.s, func(cfg *liveConfig) { cfg.Features["tpd_limits"] = false })
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme/members/tpd", `{"tpd":10}`); w.Code != 422 || !strings.Contains(w.Body.String(), "feature_disabled") {
		t.Fatal("tpd without its flag", w.Code, w.Body.String())
	}
}

// The allowance fallback serves every ingress of the chat pipeline: a
// Messages request translated to an OpenAI target falls back to the
// cheaper alias and gets the answer in its own dialect.
func TestCustomerAllowanceFallbackTranslatedMessagesPostgres(t *testing.T) {
	f := newCustomerFixture(t, "anthropic_messages")
	c := f.s.config.Load()
	c.Models = append(c.Models, config.Model{ID: "msgs", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "provider", Model: "upstream-model"}}})
	c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "msgs")
	if w := f.admin("PUT", "/trusted-keys/"+f.s.base.Keys[0].ID, `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme/members/alice", `{"model_allowances":[{"model":"msgs","budget_usd":"0.000001","budget_period":"day","fallback_model":"cheap"}]}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"msgs","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("anthropic-version", "2023-06-01")
	r.Header.Set(config.CustomerOrgHeader, "acme")
	r.Header.Set(config.CustomerMemberHeader, "alice")
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("X-Gateway-Fallback") != "allowance:cheap" || !strings.Contains(w.Body.String(), `"type":"message"`) {
		t.Fatal("translated Messages fallback", w.Code, w.Header(), w.Body.String())
	}
	var member string
	if err := f.conn.QueryRow(context.Background(), `SELECT coalesce(customer_member,'') FROM gateway_usage_events WHERE request_id LIKE '%.fallback' AND model='cheap' ORDER BY id DESC LIMIT 1`).Scan(&member); err != nil || member != "alice" {
		t.Fatal("fallback usage", member, err)
	}
}
