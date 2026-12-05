package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestActiveResilienceHeldRefreshDoesNotBlockRequestOrShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := fixture(t, "http://origin.invalid")
		defer s.CloseIdleConnections()
		c := s.config.Load()
		c.Features["circuit_breaker"] = true
		c.Features["shared_circuit_breaker"] = true
		c.Features["active_health_checks"] = true
		s.controlMu.Lock()
		defer s.controlMu.Unlock()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			done <- call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
		}()
		synctest.Wait()
		select {
		case w := <-done:
			if w.Code != 503 {
				t.Fatal("missing storage was not refused", w.Code)
			}
		default:
			t.Fatal("new shared admission waited behind held refresh")
		}
		ctx, cancel := context.WithCancel(context.Background())
		worker := s.StartActiveHealthChecks(ctx)
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case <-worker:
		default:
			t.Fatal("worker shutdown waited behind held refresh")
		}
		deadline, stop := context.WithTimeout(context.Background(), time.Millisecond)
		defer stop()
		time.Sleep(time.Millisecond)
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(deadline)
		r.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code < 400 {
			t.Fatal("expired request admitted")
		}
	})
}
func TestActiveResilienceSignedContinuationKeepsOwnershipBeforeHealth(t *testing.T) {
	s := responsesServer(t, "http://a.invalid", "http://b.invalid")
	defer s.CloseIdleConnections()
	raw := s.config.Load().Models[0]
	filtered := raw
	filtered.Targets = []config.Target{raw.Targets[1]}
	u := &usageState{}
	r := httptest.NewRequest("POST", "/v1/responses", nil)
	r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, u))
	r = r.WithContext(context.WithValue(r.Context(), healthIdentityKey{}, healthIdentitySnapshot{u, &raw}))
	previous := s.wrapResponseID(responseRef{Provider: "a", Upstream: "resp_fixture", Key: "test"})
	body := map[string]json.RawMessage{}
	body["previous_response_id"], _ = json.Marshal(previous)
	provider, found, ok := s.continuationTarget(body, "test", healthReferenceModel(r, &filtered), true)
	if !found || !ok || provider != "a" {
		t.Fatal("valid continuation masqueraded as invalid ID")
	}
	w := httptest.NewRecorder()
	if healthPinnedAvailable(w, &filtered, provider) || w.Code != 503 {
		t.Fatal("unhealthy pinned provider rerouted")
	}
	if _, _, ok = s.continuationTarget(map[string]json.RawMessage{"previous_response_id": resilienceJSON(previous)}, "other", healthReferenceModel(r, &filtered), true); ok {
		t.Fatal("foreign signature acquired authority")
	}
	child := r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{}))
	if healthReferenceModel(child, &filtered) != &filtered {
		t.Fatal("internal child inherited parent identity authority")
	}
	_, found, ok = s.continuationTarget(map[string]json.RawMessage{"previous_response_id": resilienceJSON(previous)}, "test", healthReferenceModel(child, &filtered), true)
	if !found || ok {
		t.Fatal("filtered pin was widened without owner proof")
	}
	conditionDenied := filtered
	r = r.WithContext(context.WithValue(r.Context(), healthIdentityKey{}, healthIdentitySnapshot{u, &conditionDenied}))
	if _, _, ok = s.continuationTarget(map[string]json.RawMessage{"previous_response_id": resilienceJSON(previous)}, "test", healthReferenceModel(r, &filtered), true); ok {
		t.Fatal("health snapshot revived condition-denied target")
	}
}
func TestActiveResilienceNoProfileAndFlagOffPreserveTargets(t *testing.T) {
	s := fixture(t, "http://origin.invalid")
	defer s.CloseIdleConnections()
	c := s.config.Load()
	m := &c.Models[0]
	c.Features["health_based_routing"] = true
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if got, e := s.healthyTargetSet(r.Context(), c, m); e != nil || got != m {
		t.Fatal("unmonitored target incorrectly required storage", e)
	}
	m.Targets[0].HealthCheck = &config.TargetHealthCheck{Path: "/metadata"}
	c.Features["health_based_routing"] = false
	if got, e := s.healthyTargetSet(r.Context(), c, m); e != nil || got != m {
		t.Fatal("flagoff changed eligibility", e)
	}
}

func resilienceJSON(value any) json.RawMessage { raw, _ := json.Marshal(value); return raw }
