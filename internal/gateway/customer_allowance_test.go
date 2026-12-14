package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
	// The request's reservation alone is larger than the whole allowance,
	// but a customer's allowance is not the caller's own ceiling: the
	// refusal is the 429 of a full window, so its size is not disclosed.
	put(`{"model_allowances":[{"model":"public","budget_usd":"0.000003","budget_period":"day"}]}`, 2)
	before = f.calls.Load()
	w = customerCall(f.s, testToken, request, headers)
	if w.Code != 429 || !strings.Contains(w.Body.String(), `"quota_exceeded"`) || w.Header().Get("Retry-After") == "" || w.Header().Get("X-Gateway-Quota-Policy") != "customer:model:member" || f.calls.Load() != before {
		t.Fatal("no fallback", w.Code, w.Header(), w.Body.String())
	}
	// A fallback alias the key may not use is refused, with the original
	// refusal.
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
	// A one-token ceiling is below the request's reservation alone; a
	// customer's ceiling is not the caller's own, so the answer is the 429
	// of a full window.
	put(`{"tpm":1}`, 4)
	before = f.calls.Load()
	w = customerCall(f.s, testToken, request, headers)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" || w.Header().Get("X-Gateway-Quota-Policy") != "customer:member" || w.Header().Get("X-Gateway-Quota-Dimension") != "tokens" || f.calls.Load() != before {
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

// The customer steps under a held lock on the customer records. The
// customer resolution of an inference request is a step of its admission:
// it follows storage.database.admission_timeout both ways, refusing before
// the provider when the bound runs out. An administrative write keeps its
// own 5 s budget, or takes storage.database.admin_timeout when that is
// larger. The timings only assert lower bounds, so a slow machine cannot
// fail them.
func TestCustomerStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	f := newCustomerFixture(t)
	generous := f.s.admissionBound()
	if generous < 10*time.Second || f.s.adminBound() < 10*time.Second {
		t.Fatal("the fixture's admission bound", generous)
	}
	for path, body := range map[string]string{"/trusted-keys/" + f.s.base.Keys[0].ID: `{}`, "/organizations/" + f.team + "/acme": `{}`} {
		if w := f.admin("PUT", path, body); w.Code != 200 {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme/members/alice", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	locker, err := pgx.Connect(context.Background(), f.url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { locker.Close(context.Background()) })
	// hold locks the customer records for d and returns once they are
	// locked; the returned channel closes when they are released.
	hold := func(d time.Duration) <-chan struct{} {
		t.Helper()
		tx, err := locker.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(context.Background(), `LOCK TABLE gateway_customer_records IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		released := make(chan struct{})
		time.AfterFunc(d, func() { _ = tx.Rollback(context.Background()); close(released) })
		return released
	}
	type answer struct {
		w    *httptest.ResponseRecorder
		took time.Duration
	}
	chat := func() <-chan answer {
		out := make(chan answer, 1)
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(config.CustomerOrgHeader, "acme")
		r.Header.Set(config.CustomerMemberHeader, "alice")
		go func() {
			w := httptest.NewRecorder()
			start := time.Now()
			f.s.Handler().ServeHTTP(w, r)
			out <- answer{w, time.Since(start)}
		}()
		return out
	}
	write := func(member string) <-chan answer {
		out := make(chan answer, 1)
		go func() {
			start := time.Now()
			w := f.admin("PUT", "/organizations/"+f.team+"/acme/members/"+member, `{}`)
			out <- answer{w, time.Since(start)}
		}()
		return out
	}

	// The fixture's generous bounds admit a resolution held 5.6 s (a fixed
	// 1.5 s refused it) and raise a write's own 5 s (a fixed 5 s refused it).
	released := hold(5600 * time.Millisecond)
	resolved, written := chat(), write("bob")
	if a := <-resolved; a.w.Code != 200 || f.calls.Load() != 1 {
		t.Error("a resolution held 5.6 s under the fixture's admission bound", a.w.Code, a.w.Body.String(), a.took)
	}
	if a := <-written; a.w.Code != 200 {
		t.Error("a write held 5.6 s under the fixture's admission bound", a.w.Code, a.w.Body.String(), a.took)
	}
	<-released
	if t.Failed() {
		t.FailNow()
	}

	// With the shipped 2 s and 5 s, a resolution held 3 s is refused before
	// the provider once 2 s are spent (a fixed 1.5 s refused sooner), while
	// a write held as long keeps its 5 s.
	generousAdmin := f.s.adminBound()
	f.s.databaseBounds.admission.Store(int64(2 * time.Second))
	f.s.databaseBounds.admin.Store(int64(5 * time.Second))
	released = hold(3 * time.Second)
	resolved, written = chat(), write("carol")
	if a := <-resolved; a.w.Code != 503 || !strings.Contains(a.w.Body.String(), "customer_unavailable") || a.took < 2*time.Second || f.calls.Load() != 1 {
		t.Error("a resolution held 3 s under a 2 s admission bound", a.w.Code, a.w.Body.String(), a.took, f.calls.Load())
	}
	if a := <-written; a.w.Code != 200 {
		t.Error("a write held 3 s lost its own 5 s budget to a 2 s admission bound", a.w.Code, a.w.Body.String(), a.took)
	}
	<-released
	f.s.databaseBounds.admission.Store(int64(generous))
	f.s.databaseBounds.admin.Store(int64(generousAdmin))
}
