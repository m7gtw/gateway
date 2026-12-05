package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Under a budget and a TPM ceiling, a Chat Completions stream whose client
// does not ask for the usage was refused before the call: its cost could
// never be proven. With stream_usage: inject it is admitted, and its
// reservation settles from the usage the client never sees.
func TestStreamUsageInjectSettlesBudgetAndTPMWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	honoring := newUsageHonoringUpstream(t)
	// The quota matrix prices the provider by its connection, so the fake
	// takes the dialect fake's place behind the same URL.
	honoring.model = "model-1"
	u := &dialectUpstream{srv: honoring.srv}
	base := quotaMatrixBase(t, u, true)
	body := `{"model":"m","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"Hi"}]}`
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	if got := sendIngress(s, "POST", "/v1/chat/completions", body); got.Code == 200 || len(honoring.options) != 0 {
		t.Fatalf("a stream without usage was admitted under a budget: %d", got.Code)
	}
	for _, ignore := range []bool{false, true} {
		honoring.mu.Lock()
		honoring.ignore = ignore
		honoring.mu.Unlock()
		s = quotaServer(t, u, "chat", "openai", db, url, base)
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].StreamUsage = config.StreamUsageInject })
		got := sendIngress(s, "POST", "/v1/chat/completions", body)
		id := got.Header().Get("X-Gateway-Quota-Reservation")
		if got.Code != 200 || id == "" || got.Body.String() != strings.ReplaceAll(openAIChatStream(false, "\n"), "upstream-model", "model-1") {
			t.Fatalf("ignore=%v: %d %q", ignore, got.Code, got.Body.String())
		}
		if honoring.lastOptions() != `{"include_usage":true}` {
			t.Fatalf("ignore=%v: provider options %q", ignore, honoring.lastOptions())
		}
		state, units := quotaState(t, conn, id)
		if !ignore {
			// 9 input tokens at 1 USD and 4 output tokens at 2 USD per million.
			if state != "settled" || units == nil || *units != 9*1_000_000+4*2_000_000 {
				t.Fatalf("settlement: %s %v", state, units)
			}
			continue
		}
		// A provider that ignores the option proves nothing: the
		// reservation stays held, never settled at zero.
		if state != "unknown" {
			t.Fatalf("ignored option: %s", state)
		}
	}
}

// The request log keeps the tokens of an injected stream, and the model API
// round-trips the field through PostgreSQL to another replica.
func TestStreamUsageInjectPersistsWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	u := newUsageHonoringUpstream(t)
	s, cookie := adminFixture(t)
	s.base.Features["admin_model_editor"], s.base.Features["stream_usage"] = true, true
	s.base.Providers[0].BaseURL = u.srv.URL
	t.Setenv("FIELDS_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "FIELDS_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	model := s.base.Models[0]
	model.StreamUsage, model.UnsupportedParameters = "inject", "drop"
	raw, _ := json.Marshal(model)
	put := func(raw []byte) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "PUT", "/api/v1/admin/models/"+model.ID, cookie, csrf, `{"version":`+jsonInt(s.version.Load())+`,"model":`+string(raw)+`}`)
	}
	bad := strings.Replace(string(raw), `"stream_usage":"inject"`, `"stream_usage":"always"`, 1)
	if got := put([]byte(bad)); got.Code != 422 || !strings.Contains(got.Body.String(), "stream_usage must be client or inject") {
		t.Fatalf("invalid value: %d %s", got.Code, got.Body.String())
	}
	if got := put(raw); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	replica := New(s.base, s.log)
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if m, _ := replica.config.Load().ResolveModel(model.ID); m == nil || m.StreamUsage != "inject" {
		t.Fatalf("stream_usage lost: %+v", m)
	}
	// The console edits the whole model from this view: a field missing
	// here would be erased by the next save of any other field.
	view := adminProviderRequest(s, "GET", "/api/v1/admin/config", cookie, csrf, "")
	var config struct {
		Models []map[string]any `json:"models"`
	}
	if json.Unmarshal(view.Body.Bytes(), &config) != nil {
		t.Fatalf("config view: %d", view.Code)
	}
	found := false
	for _, m := range config.Models {
		if m["id"] == model.ID {
			found = m["stream_usage"] == "inject" && m["unsupported_parameters"] == "drop"
		}
	}
	if !found {
		t.Fatalf("view lost the fields: %s", view.Body.String())
	}
	request := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"`+model.ID+`","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("X-Request-Id", "inject-inject")
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, request)
	if recorder.Code != 200 || recorder.Body.String() != openAIChatStream(false, "\n") {
		t.Fatalf("stream: %d %q", recorder.Code, recorder.Body.String())
	}
	event, err := db.Request(ctx, "inject-inject")
	if err != nil {
		t.Fatal(err)
	}
	if event.InputTokens == nil || event.OutputTokens == nil || *event.InputTokens != 9 || *event.OutputTokens != 4 {
		t.Fatalf("request log: %+v", event)
	}
}
