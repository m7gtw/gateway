package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Scope admission: what a client credential's request counts in.
//
// Every request a key makes counts in the key's limits: one request in the
// requests-per-minute counters of the key, its team, its organization and
// its end user, and one slot of each max_concurrent cap of the key, its team
// and its organization. That is the default for every scope a route can ask
// of a key; a scope that does not count is listed in exemptScopes with the
// reason, and nothing else decides it. A scope in neither table is refused
// (scope_unclassified), so a new scope cannot reach a route before someone
// has decided whether it counts.
//
// Exemptions that are not about the scope stay where they are decided:
//   - the moderation guardrail's own call, a shadow copy and a provider
//     batch line's staging and replay passes are not counted in RPM
//     (countCaller);
//   - the gateway's in-process calls take no concurrency slot
//     (admitConcurrency);
//   - a call the gateway makes with the client's own key while that client's
//     counted request waits (vector store embeddings and OCR, tool search
//     and semantic cache embeddings, the routing classifier, a context
//     summary) is part of that request and is not counted again
//     (withCountedParent). A fallback attempt is not: it is a second
//     request to a provider, admitted at its destination as a request of
//     its own, the RPM counters included (semantic_fallback.go);
//   - a message that stops the key's own work (an MCP cancellation or
//     session end, an A2A task cancellation, a background response or
//     interaction cancelled) is never refused by the concurrency slot that
//     work holds: its route defers the count (deferSlot), reads the message,
//     then counts it with countCaller, or with countRequest alone (RPM, no
//     slot) for that one;
//   - token counting counts as a request and reserves no tokens or budget
//     (token_count.go);
//   - the anonymous catalogs, the console and the admin API authenticate no
//     client key.

// exemptScopes are the key scopes whose requests count in no rate or
// concurrency limit, each with its reason.
var exemptScopes = map[string]string{
	"route:models":   "SDKs and coding agents list models when they start; counting the list would spend the key's minute before its first request. It is answered from the gateway's catalog and calls no configured provider; only a subscription client's list is read from its own plan, with the person's own credential.",
	"mcp:read":       "The MCP server list is discovery of what the key may use, read by clients when they start, like the model list. It reaches no MCP server.",
	metricsReadScope: "A metrics scraper's key is the operator's own traffic on a fixed interval, not a tenant's; refusing a scrape would hide the limits it reports.",
}

// countedScopes are the key scopes that count. init adds one route scope
// per inference capability, as routeScopes does for the grantable scopes.
var countedScopes = map[string]bool{
	"mcp:execute":        true,
	"vector_store:read":  true,
	"vector_store:write": true,
	"scores:write":       true,
	"traces:write":       true,
	"traces:read":        true,
	"evaluations:read":   true,
	"evaluators:read":    true,
	"evaluators:write":   true,
	"reviews:read":       true,
	"reviews:write":      true,
	"evals:read":         true,
	"evals:write":        true,
	"prompts:read":       true,
	"prompts:render":     true,
	"batches:write":      true,
	"agents:invoke":      true,
	"skills:install":     true,
}

func init() {
	for capability := range config.Capabilities {
		if scope := "route:" + capability; exemptScopes[scope] == "" {
			countedScopes[scope] = true
		}
	}
}

// controlOperations name the request log row of a counted request whose
// handler names no operation of its own: every request a key counts leaves
// one usage row (admitScope), so the control requests (files, batches,
// prompts, evals, scores, traces, skills, agents, MCP ingress) appear in the
// usage reads beside the inference calls. A handler that sets its own
// operation (an MCP tool call, a container, a vector store) wins: it
// writes after admission and replaces the name.
var controlOperations = map[string]string{}

// controlScopes are the counted scopes whose requests a control row names:
// the row's operation is the scope's family (the part before the colon),
// a vector store's excepted.
var controlScopes = []string{
	"mcp:execute",
	"vector_store:read",
	"vector_store:write",
	"scores:write",
	"traces:write",
	"traces:read",
	"evaluations:read",
	"evaluators:read",
	"evaluators:write",
	"reviews:read",
	"reviews:write",
	"evals:read",
	"evals:write",
	"prompts:read",
	"prompts:render",
	"batches:write",
	"agents:invoke",
	"skills:install",
}

func init() {
	for _, scope := range controlScopes {
		family, _, _ := strings.Cut(scope, ":")
		if family == "vector_store" {
			family = vectorStoresOperation
		}
		controlOperations[scope] = family
	}
}

// vectorStoresOperation is the operation of a vector store request; its
// handlers set it themselves and value the row as an inference one (their
// embeddings are provider calls), so it is not a control operation.
const vectorStoresOperation = "vector_stores"

// controlOperationNames are the operations of rows that carry no provider
// charge: measured zero tokens and no valuation, as an MCP execution.
var controlOperationNames = map[string]bool{"files": true}

func init() {
	for _, name := range controlOperations {
		if name != vectorStoresOperation {
			controlOperationNames[name] = true
		}
	}
}

// unvaluedOperation reports whether a usage row of op is a request that
// calls no model provider (an MCP execution or a control request): it is
// "not valued", never a known or an unknown cost of zero.
func unvaluedOperation(op string) bool {
	return mcpOperationName(op) || controlOperationNames[op]
}

// adoptControlOperation names the usage row of a counted request whose
// scope is not a route's, unless a handler already named it.
func adoptControlOperation(r *http.Request, scope string) {
	u := usageFor(r)
	if u == nil || u.operation != "" {
		return
	}
	name := controlOperations[scope]
	if name == "batches" && strings.HasPrefix(r.URL.Path, "/v1/files") {
		// Files and batches share one scope.
		name = "files"
	}
	if name == "" {
		return
	}
	u.operation = name
}

// settleControlTokens records the measured zero tokens of a control row, as
// an MCP execution does (a nil count would read as "not measured"). It runs
// when the row is written, so a handler that named another operation after
// admission keeps its own tokens.
func (u *usageState) settleControlTokens() {
	if controlOperationNames[u.operation] && u.inputTokens == nil && u.outputTokens == nil {
		zero := int64(0)
		u.inputTokens, u.outputTokens = &zero, &zero
	}
}

var errScopeUnclassified = errors.New("the scope is in neither the counted nor the exempt table of scope_admission.go")

// scopeCounts reports whether a request admitted under scope counts in the
// key's limits; known is false for a scope nobody classified.
func scopeCounts(scope string) (counts, known bool) {
	if countedScopes[scope] {
		return true, true
	}
	return false, exemptScopes[scope] != ""
}

// countCaller counts one client request of k: a slot of every concurrency
// cap that applies, then one request in every RPM counter. A request is
// counted once, however many times it is admitted (the MCP ingress admits
// its inner tool call, a code-mode program each of its steps): the usage
// state remembers the key it was counted for.
func (s *Server) countCaller(w http.ResponseWriter, r *http.Request, k *config.Key, moderation bool) bool {
	// In memory and before the RPM counter, so a request refused for
	// concurrency spends no minute slot; the root handler releases what
	// it takes.
	return s.admitConcurrency(w, r, k) && s.countRequest(w, r, k, moderation)
}

// countRequest counts the request once in the RPM counters of k. A request
// it counts is then put to the external authorization service, when one is
// configured: last, about a request the gateway itself admitted, and once,
// because a request is counted once.
func (s *Server) countRequest(w http.ResponseWriter, r *http.Request, k *config.Key, moderation bool) bool {
	u := usageFor(r)
	if u != nil && u.countedKey == k.ID || countedByParent(r, k) {
		return true
	}
	// The moderation guardrail's own check is exempt from RPM, as from
	// budgets and token ceilings: counting it refused the
	// check of every guarded request under rpm: 1 and, with on_error:
	// allow, let the request through unmoderated. The guarded request
	// was already counted when it was admitted.
	// A shadow copy is never counted against the caller's RPM:
	// it must not refuse the caller's own later requests. Neither is a
	// provider batch line: staging sends nothing, and a replay
	// carries an answer the provider already gave.
	if moderation || shadowCall(r) || providerBatchPass(r) {
		// Settled for RPM all the same: the calls made inside it with the
		// same key (a summary, a cache embedding) are part of it and are
		// not counted either (withCountedParent).
		if u != nil {
			u.countedKey = k.ID
		}
		return true
	}
	if !s.enforceRPM(w, r, k) {
		return false
	}
	if u != nil {
		u.countedKey = k.ID
	}
	return s.externallyAuthorized(w, r, k)
}

type countedParentKey struct{}

// withCountedParent marks ctx as the context of a call the gateway makes
// with the client's own key while r, that client's request, waits for it.
// When r was counted, the call and the calls made inside it are part of r:
// they take no second concurrency slot, which r could never get under a cap
// of one, and no second request in the RPM counters. Token, budget and
// per-model request limits still apply to them.
func withCountedParent(ctx context.Context, r *http.Request) context.Context {
	return withCountedContext(ctx, r.Context())
}

// withCountedContext is withCountedParent for code that holds the client
// request's context rather than the request.
func withCountedContext(ctx, parent context.Context) context.Context {
	if u, _ := parent.Value(usageContextKey{}).(*usageState); u != nil && u.countedKey != "" {
		return context.WithValue(ctx, countedParentKey{}, u.countedKey)
	}
	return ctx
}

func countedByParent(r *http.Request, k *config.Key) bool {
	id, _ := r.Context().Value(countedParentKey{}).(string)
	return id != "" && id == k.ID
}

type deferredSlotKey struct{}

// deferSlot marks r so that admitScope admits it without counting it: a
// route that can carry a message which stops the key's own work reads the
// message first (its body is bounded), then counts it itself, with
// countCaller for every other message and with countRequest alone (RPM, no
// concurrency slot) for that one. A cancellation refused by a concurrency
// cap would leave the call it cancels running, and holding the slot that
// refused it. Counting after the read also keeps the order of every other
// route: a request refused for concurrency spends no minute slot.
func deferSlot(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), deferredSlotKey{}, true))
}

func slotDeferred(r *http.Request) bool {
	deferred, _ := r.Context().Value(deferredSlotKey{}).(bool)
	return deferred
}
