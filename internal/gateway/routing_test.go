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
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestWeightedRoutingExactDistributionConcurrentAndOrderedOptOut(t *testing.T) {
	s := fixture(t, "https://one.example/v1", "https://two.example/v1")
	c := s.config.Load()
	c.Features["weighted_routing"] = true
	first, second := 3, 1
	c.Models[0].Targets[0].Weight = &first
	c.Models[0].Targets[1].Weight = &second
	counts := make([]int, 2)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 400; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			order := s.targetOrder(c, &c.Models[0], true)
			if len(order) != 2 || order[0] == order[1] {
				t.Error("fallback order lost target")
			}
			mu.Lock()
			counts[order[0]]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if counts[0] != 300 || counts[1] != 100 {
		t.Fatalf("distribution=%v", counts)
	}
	for i := 0; i < 10; i++ {
		if order := s.targetOrder(c, &c.Models[0], false); order[0] != 0 {
			t.Fatal("Responses order changed")
		}
	}
	c.Features["weighted_routing"] = false
	if order := s.targetOrder(c, &c.Models[0], true); order[0] != 0 {
		t.Fatal("disabled flag reordered")
	}
	c.Features["weighted_routing"] = true
	c.Models[0].Targets[0].Weight = nil
	c.Models[0].Targets[1].Weight = nil
	if order := s.targetOrder(c, &c.Models[0], true); order[0] != 0 {
		t.Fatal("missing weights changed existing order")
	}
}

// A stateless Responses request follows the weighted order and falls
// back; a request with a hosted tool keeps the declared order and one send.
func TestWeightedRoutingResponsesStatelessFollowsOrderStatefulDoesNot(t *testing.T) {
	s := fixture(t, "https://one.example/v1", "https://two.example/v1")
	c := s.config.Load()
	c.Features["weighted_routing"] = true
	c.Features["openai_responses"] = true
	c.Features["destination_limits"] = true
	first, second := 1, 9
	c.Models[0].Capabilities = []string{"responses"}
	c.Models[0].Targets[0].Weight = &first
	c.Models[0].Targets[1].Weight = &second
	for i := range c.Models[0].Targets {
		c.Models[0].Targets[i].Admission = &config.TargetAdmission{MaxConcurrency: 1}
	}
	calls := []string{}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Host)
		return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"unavailable"}`))}, nil
	})
	send := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+testToken)
		got := httptest.NewRecorder()
		s.Handler().ServeHTTP(got, r)
		return got
	}
	if got := send(`{"model":"public","input":"test","store":false}`); got.Code != 503 || len(calls) != 2 || calls[0] != "two.example" || calls[1] != "one.example" {
		t.Fatalf("stateless Responses order/fallback: %d %v %s", got.Code, calls, got.Body.String())
	}
	calls = nil
	if got := send(`{"model":"public","input":"test","tools":[{"type":"web_search"}]}`); got.Code != 503 || len(calls) != 1 || calls[0] != "one.example" {
		t.Fatalf("stateful Responses changed order/replayed: %d %v %s", got.Code, calls, got.Body.String())
	}
	_, totals := s.routingDestinations()
	if totals["in_flight"] != 0 {
		t.Fatal("Responses leaked destination slot")
	}
}

func TestWeightedRoutingModelsRoundTripPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Features["admin_model_editor"] = true
	t.Setenv("TEST_ROUTING_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_ROUTING_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	model := s.config.Load().Models[0]
	model.Targets = append([]config.Target(nil), model.Targets...)
	weight := 7
	model.Targets[0].Weight = &weight
	model.Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 2, QueueCapacity: 4, QueueTimeout: "100ms"}
	body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "model": model})
	csrf := strings.Split(cookie, ".")[1]
	got := adminProviderRequest(s, "PUT", "/api/admin/models/"+model.ID, cookie, csrf, string(body))
	if got.Code != 200 {
		t.Fatalf("model update=%d %s", got.Code, got.Body.String())
	}
	replica := New(s.base, s.log)
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	target := replica.config.Load().Models[0].Targets[0]
	if target.Weight == nil || *target.Weight != 7 || target.Admission == nil || target.Admission.MaxConcurrency != 2 || target.Admission.QueueCapacity != 4 || target.Admission.QueueTimeout != "100ms" {
		t.Fatalf("persistence lost fields: %+v", target)
	}
	got = adminGet(s, "/api/admin/config", cookie)
	if !strings.Contains(got.Body.String(), `"weight":7`) || !strings.Contains(got.Body.String(), `"max_concurrency":2`) {
		t.Fatalf("API omits target routing: %s", got.Body.String())
	}
}

func TestWeightedRoutingStatefulResponsesSaturationDoesNotTryFallback(t *testing.T) {
	s := fixture(t, "https://one.example/v1", "https://two.example/v1")
	c := s.config.Load()
	c.Features["weighted_routing"] = true
	c.Features["openai_responses"] = true
	c.Features["destination_limits"] = true
	c.Models[0].Capabilities = []string{"responses"}
	c.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1}
	weight := 9
	c.Models[0].Targets[1].Weight = &weight
	release, err := s.acquireDestination(context.Background(), c, c.Models[0].Targets[0], &c.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	calls := 0
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"public","input":"test","tools":[{"type":"web_search"}]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+testToken)
	got := httptest.NewRecorder()
	s.Handler().ServeHTTP(got, r)
	if got.Code != 503 || calls != 0 {
		t.Fatalf("saturation retried another destination: %d calls%d", got.Code, calls)
	}
}
