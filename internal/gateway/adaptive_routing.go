package gateway

import (
	"context"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

// Adaptive routing (adaptive_routing): an alias with adaptive_routing
// orders its targets by passive provider and key health. The ranking and
// its state are the Enterprise module's (ee/adaptiverouting); the routing
// path calls it here, and without the module the order is left as it is.

type adaptiveAliasStatus = eehooks.AdaptiveAliasStatus

func newAdaptiveRouter() eehooks.AdaptiveRouter {
	if eehooks.NewAdaptiveRouter == nil {
		return nil
	}
	return eehooks.NewAdaptiveRouter()
}

// adaptiveTargetOrder reorders original (indexes into model.Targets). Only
// the candidates in original compete: a pinned continuation or tag routing
// narrows them, and the state of the others is neither read nor reset.
// Callers pass allowed=false for stateful calls, which keep their order.
func (s *Server) adaptiveTargetOrder(c *config.Config, model *config.Model, capability string, allowed bool, original []int) []int {
	if s.adaptive == nil || !allowed || !c.Features["adaptive_routing"] {
		return original
	}
	return s.adaptive.Order(serverHost{s}, c, model, capability, original)
}

// startAdaptiveAttempt must run immediately before a real forward, after
// admission, breaker and credential checks: a refusal before send is not an
// outcome of the target. The returned function records the attempt once.
func (s *Server) startAdaptiveAttempt(ctx context.Context, c *config.Config, model *config.Model, capability string, target int) func(*http.Response, error) {
	if s.adaptive == nil || !c.Features["adaptive_routing"] {
		return func(*http.Response, error) {}
	}
	return s.adaptive.Start(serverHost{s}, ctx, c, model, capability, target)
}

// adaptiveStatuses is the process-local view; callers enforce global
// providers:read. Recent decisions are newest first.
func (s *Server) adaptiveStatuses(c *config.Config) []adaptiveAliasStatus {
	if s.adaptive == nil || !c.Features["adaptive_routing"] {
		return []adaptiveAliasStatus{}
	}
	return s.adaptive.Statuses(serverHost{s}, c)
}

// adaptiveEnabled is the gate of adaptive routing for an alias and a
// capability.
func adaptiveEnabled(c *config.Config, m *config.Model, capability string) bool {
	if !c.Features["adaptive_routing"] || m.AdaptiveRouting == nil {
		return false
	}
	// The native Messages, Responses and generateContent routes follow
	// the same health only with adaptive_routing_native.
	return config.LatencyRoutingCapability(capability) || c.Features["adaptive_routing_native"] && config.AdaptiveNativeCapability(capability)
}

// adaptiveFailure classifies an attempt for health: a transport failure,
// 401, 403, 408, 429 or 5xx counts against the target (its provider or its
// key); other 4xx answers are the client's and are not counted. With a
// credential pool, 401, 403 and 429 belong to one key, which the pool
// cools by itself: they do not count against the whole target. Canary
// rollouts classify their attempts the same way.
func adaptiveFailure(response *http.Response, err error, pooled bool) (counted, failure bool) {
	if err != nil {
		return true, true
	}
	if response == nil || response.StatusCode < 200 || response.StatusCode > 599 {
		return false, false
	}
	switch code := response.StatusCode; {
	case pooled && (code == 401 || code == 403 || code == 429):
		return false, false
	case code == 401 || code == 403 || code == 408 || code == 429 || code >= 500:
		return true, true
	case code >= 400:
		return false, false
	}
	return true, false
}
