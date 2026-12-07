package gateway

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type internalCallerKey struct{}

// internalCall runs one request through this gateway's own handler, as the
// given in-process caller: auth, team policy, quotas, budgets, ledger and
// logs apply as for a client, except the exemptions each admission step
// documents for in-process calls (concurrency, attribution, and budget,
// token and RPM admission for the moderation guardrail). requestID
// correlates the inner call.
func (s *Server) internalCall(ctx context.Context, method, path string, body []byte, caller *config.Key, requestID string, headers ...string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler, _ := s.self.Load().(http.Handler)
	if handler == nil {
		s.log.ErrorContext(ctx, "internal_call_unavailable", "request_id", requestID, "route", method+" "+path, "status", http.StatusServiceUnavailable, "code", "internal_handler_unavailable", "error", "internal gateway handler is not installed")
		// gateway:problem-logged internal_call_unavailable records the missing handler before the unchanged empty response
		rec.WriteHeader(http.StatusServiceUnavailable)
		return rec
	}
	inner := context.WithValue(context.WithoutCancel(ctx), internalCallerKey{}, caller)
	// The gateway's own nested call is not the client's stream: it
	// never arms the calling request's lingering context.
	inner = context.WithValue(inner, clientLingerKey{}, (*clientLinger)(nil))
	// The origin link belongs to one call, as the shadow
	// marker does; the console Playground's session caller never reaches
	// a nested call, which is the gateway's own.
	inner = context.WithValue(innerCallLink(ctx, inner), playgroundCallerKey{}, (*config.Key)(nil))
	// A deferred count belongs to the route that deferred it
	// (deferSlot): the gateway's own call is admitted as usual.
	inner = context.WithValue(inner, deferredSlotKey{}, false)
	// An experiment item's mark belongs to one call too.
	inner = innerExperimentItem(ctx, inner)
	// A provider batch pass belongs to one call too.
	inner = innerProviderBatchCall(ctx, inner)
	// The shadow marker belongs to one call: a copy's own nested
	// calls (guardrails, summaries) are ordinary internal calls.
	if route, ok := ctx.Value(shadowNextKey{}).(shadowRoute); ok {
		inner = context.WithValue(context.WithValue(inner, shadowNextKey{}, nil), shadowRouteKey{}, route)
	} else {
		inner = context.WithValue(inner, shadowRouteKey{}, nil)
	}
	if parent, _ := ctx.Value(usageContextKey{}).(*usageState); parent != nil && parent.attributionCaptured && caller != nil && caller.Team == parent.team {
		// The gateway's own call on the client's behalf (a moderation
		// guardrail, embeddings for a vector search) inherits the client
		// request's governed attribution instead of resolving
		// rules for a model the client did not ask for.
		inner = context.WithValue(inner, attributionParentKey{}, attributionParent{team: parent.team, attribution: parent.attribution, customer: parent.customer})
	}
	inner, cancel := context.WithCancel(inner)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	req := httptest.NewRequest(method, path, bytes.NewReader(body)).WithContext(inner)
	req.Header.Set("Content-Type", "application/json")
	if requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}

	// The root HTTP handler creates the fresh server child from this header.
	// Context alone is insufficient: that handler deliberately establishes a new
	// span at every HTTP boundary. Optional helper headers cannot replace its
	// trusted in-process parent.
	parent := telemetry.FromContext(ctx)
	if _, _, _, ok := telemetry.ParseTraceparent(parent.Traceparent()); ok {
		req.Header.Set("traceparent", parent.Traceparent())
	}

	req.RemoteAddr = "127.0.0.1:0"
	handler.ServeHTTP(rec, req)
	return rec
}
