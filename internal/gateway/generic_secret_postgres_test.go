package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// generic_secret is opt-in twice: without its flag the console does not
// list it and a guardrail naming it is refused; with it, a monitor leaves
// the request as sent and a mask replaces the value and keeps its name. The
// request log keeps the same usage and valuation with the flag on and off
// (the flag's integrity class).
func TestGenericSecretDetectorPostgres(t *testing.T) {
	ctx := context.Background()
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	var mu sync.Mutex
	var sent []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":30,"total_tokens":70}}`)
	}))
	defer upstream.Close()
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		return sent[len(sent)-1]
	}
	s, cookie := adminFixture(t)
	csrf := strings.Split(cookie, ".")[1]
	c := s.base
	c.Providers[0].BaseURL = upstream.URL + "/v1"
	c.Models[0].Capabilities = []string{"chat"}
	for _, flag := range []string{"guardrails", "guardrail_management", "usage_valuation", "manual_price_catalog"} {
		c.Features[flag] = true
	}
	c.PriceBook = []config.ManualPrice{{ProviderID: c.Providers[0].ID, ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	c.Storage.DatabaseURLEnv = "TEST_GENERIC_SECRET_DATABASE_URL"
	t.Setenv("TEST_GENERIC_SECRET_DATABASE_URL", url)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	listed := func(path, field string) bool {
		return strings.Contains(adminProviderRequest(s, "GET", path, cookie, csrf, "").Body.String(), field)
	}
	put := func(mode string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "PUT", "/api/admin/guardrails/generic", cookie, csrf, `{"version":`+jsonNumber(s.version.Load())+`,"guardrail":{"id":"generic","name":"Generic secrets","mode":"`+mode+`","detectors":["generic_secret"]}}`)
	}
	if listed("/api/admin/guardrails", `"generic_secret"`) || listed("/api/v1/admin/guardrails/catalog", `"id":"generic_secret"`) {
		t.Fatal("the detector is offered without its flag")
	}
	if got := put("monitor"); got.Code != 422 || !strings.Contains(got.Body.String(), config.GenericSecretFlag) {
		t.Fatalf("saved without the flag: %d %s", got.Code, got.Body.String())
	}
	// The simulator runs a draft that is never saved: the flag still holds.
	simulate := func() *httptest.ResponseRecorder {
		return adminProviderRequest(s, "POST", "/api/v1/admin/guardrails/simulate", cookie, csrf, `{"guardrail":{"id":"draft","name":"Draft","mode":"mask","detectors":["generic_secret"]},"text":"DB_PASSWORD=x"}`)
	}
	if got := simulate(); got.Code != 422 || !strings.Contains(got.Body.String(), config.GenericSecretFlag) {
		t.Fatalf("simulated without the flag: %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) { c.Features[config.GenericSecretFlag] = true })
	if !listed("/api/admin/guardrails", `"generic_secret"`) || !listed("/api/v1/admin/guardrails/catalog", `"id":"generic_secret"`) {
		t.Fatal("the detector is not offered with its flag")
	}
	if got := simulate(); got.Code != 200 {
		t.Fatalf("simulate with the flag: %d %s", got.Code, got.Body.String())
	}
	// Built at run time, so this file holds no credential-shaped text.
	value := "t7Kq" + "#mB2" + "vX9p" + "L4w"
	prompt, _ := json.Marshal("Deploy with DB_PASSWORD=" + value + " tonight")
	request := func(id string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":`+string(prompt)+`}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if save := put("monitor"); save.Code != 200 {
		t.Fatalf("save: %d %s", save.Code, save.Body.String())
	}
	if got := request("generic-monitor"); got.Code != 200 || !strings.Contains(last(), value) {
		t.Fatalf("a monitor changed the request: %d %s", got.Code, last())
	}
	if save := put("mask"); save.Code != 200 {
		t.Fatalf("save: %d %s", save.Code, save.Body.String())
	}
	if got := request("generic-mask"); got.Code != 200 || strings.Contains(last(), value) || !strings.Contains(last(), "DB_PASSWORD=[REDACTED:generic_secret] tonight") {
		t.Fatalf("mask: %d %s", got.Code, last())
	}
	// The same request with the flag off (the guardrail removed first, as
	// the flag requires).
	del := adminProviderRequest(s, "DELETE", "/api/admin/guardrails/generic", cookie, csrf, `{"version":`+jsonNumber(s.version.Load())+`}`)
	if del.Code != 200 && del.Code != 204 {
		t.Fatalf("delete: %d %s", del.Code, del.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) { c.Features[config.GenericSecretFlag] = false })
	if got := request("generic-off"); got.Code != 200 || !strings.Contains(last(), value) {
		t.Fatalf("flag off: %d %s", got.Code, last())
	}
	record := func(id string) string {
		var out string
		waitFor(t, "the request log row of "+id, func() bool {
			var input, output int64
			var state, amount string
			err := conn.QueryRow(ctx, `SELECT e.input_tokens,e.output_tokens,v.state,coalesce(v.amount_usd::text,'') FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id=$1`, id).Scan(&input, &output, &state, &amount)
			out = jsonNumber(input) + "/" + jsonNumber(output) + "/" + state + "/" + amount
			return err == nil
		})
		return out
	}
	monitor, mask, off := record("generic-monitor"), record("generic-mask"), record("generic-off")
	if monitor != off || mask != off || !strings.HasPrefix(off, "40/30/known/") {
		t.Fatalf("usage with a monitor %q, a mask %q, the flag off %q", monitor, mask, off)
	}
}
