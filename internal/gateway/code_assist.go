package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Google Code Assist (google_code_assist), the API the official Antigravity
// client calls with a person's own plan sign-in. It exists only as
// subscription passthrough (internal/config/subscription_passthrough.go,
// the antigravity profile): the client is pointed at the gateway through
// the local forwarder, which adds the gateway key in X-Gateway-Key, and
// Google's own access token stays in Authorization.
//
// The API is RPC-style, {base}/v1internal:{method}, and the client sends
// every call of its own to the same base. The profile says which methods
// the gateway serves:
//
//   - metered (generateContent, streamGenerateContent): the body names a
//     model, resolved as an alias the caller's key must be allowed to call;
//     the call is measured in tokens from response.usageMetadata, counted by
//     token ceilings, and valued as covered by the subscription. Under the
//     body's "request" member is a Gemini GenerateContentRequest, and under
//     the answer's "response" member a GenerateContentResponse, so the
//     Gemini meters read them once the envelope is opened; the client
//     receives the provider's bytes as sent.
//   - relayed (the client's setup and account calls, countTokens): sent
//     unmetered to the Code Assist connection the caller's key may use, with
//     the same credential rules.
//   - anything else: refused with the method's name, nothing sent.

// codeAssistEnvelopeKey marks a request whose answer wraps each Gemini
// answer in a Code Assist envelope ({"response": ..., "traceId": ...}):
// the stream and durable observers open it before they read.
type codeAssistEnvelopeKey struct{}

func codeAssistEnvelope(ctx context.Context) bool {
	return ctx.Value(codeAssistEnvelopeKey{}) != nil
}

// codeAssistInner is the "response" member of a Code Assist answer or
// event, for the meters; anything else (an error object, a body that is
// not JSON) is returned as it is, so the meters judge it as before.
func codeAssistInner(data []byte) []byte {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return data
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(trimmed, &envelope) != nil {
		return data
	}
	inner := bytes.TrimSpace(envelope["response"])
	if len(inner) == 0 || inner[0] != '{' {
		return data
	}
	return inner
}

// codeAssistSessionFields are the members Code Assist adds to the Gemini
// request it carries: they name the client's session, generate nothing and
// are no Gemini parameter, so the meters read the request without them.
// agy writes protobuf JSON (sessionId); session_id is the field's own name.
var codeAssistSessionFields = []string{"session_id", "sessionId"}

// codeAssistMeterRequest is the GenerateContentRequest the meters read:
// the request member as sent, or without the session fields when it has
// any. What Google receives is the client's body, unchanged.
func codeAssistMeterRequest(inner map[string]json.RawMessage, raw json.RawMessage) []byte {
	found := false
	for _, field := range codeAssistSessionFields {
		_, ok := inner[field]
		found = found || ok
	}
	if !found {
		return []byte(raw)
	}
	clone := maps.Clone(inner)
	for _, field := range codeAssistSessionFields {
		delete(clone, field)
	}
	out, err := json.Marshal(clone)
	if err != nil {
		return []byte(raw)
	}
	return out
}

// codeAssistModelForbidden refuses a model the key may not call, naming
// it: agy calls more than one model (its answers and, interactively,
// background calls to a smaller one), and the person setting it up learns
// each name from this answer. The name is the one the usage record keeps
// (refusedModelName: no control characters, at most 128 runes).
func codeAssistModelForbidden(w http.ResponseWriter, r *http.Request, k *config.Key, model string) {
	name := refusedModelName(model)
	if u := usageFor(r); u != nil && u.requestedModel == "" {
		u.requestedModel = name
	}
	if corekit.ContainsString(k.TeamExcluded, model) {
		problem(w, 403, "model_forbidden", "Model "+strconv.Quote(name)+" is outside the team policy of this key")
		return
	}
	problem(w, 403, "model_forbidden", "Model "+strconv.Quote(name)+" is not allowed for this key: an administrator adds an alias of that name with the code_assist capability on the Antigravity plan connection, and a key may call only the aliases that existed when it was made, so then create a new key")
}

// codeAssistProfile is the profile of the Code Assist protocol.
func codeAssistProfile() *config.SubscriptionProfile {
	profile, _ := config.SubscriptionProfileFor("code_assist")
	return profile
}

// codeAssistMethod reads "v1internal:{method}" from the path value.
var codeAssistMethodName = lazyregexp.New(`^[A-Za-z][A-Za-z0-9]{0,63}$`)

// codeAssistOperation bounds the name of a long-running operation the
// client polls (onboarding).
var codeAssistOperation = lazyregexp.New(`^[A-Za-z0-9_-]{1,128}$`)

// codeAssistEnabled answers 404 unless both flags are on.
func (s *Server) codeAssistEnabled(w http.ResponseWriter, r *http.Request) bool {
	c := s.current(r)
	if !c.Features[config.SubscriptionPassthroughFlag] || !config.InferenceEnabled(c.Features, "code_assist") {
		problem(w, 404, "feature_disabled", "The Code Assist route requires the google_code_assist and subscription_passthrough features")
		return false
	}
	return true
}

// codeAssistRoutes registers the route under /code-assist/, outside /v1/:
// what it relays is the client's own API, so no keepalive comment, cost
// header or CORS answer of the inference routes is added to it.
func (s *Server) codeAssistRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /code-assist/{call}", s.codeAssistCall)
	mux.HandleFunc("GET /code-assist/v1internal/operations/{operation}", s.codeAssistPoll)
}

// codeAssistCall serves POST /code-assist/v1internal:{method}.
func (s *Server) codeAssistCall(w http.ResponseWriter, r *http.Request) {
	method, ok := strings.CutPrefix(r.PathValue("call"), "v1internal:")
	ok = ok && codeAssistMethodName.MatchString(method)
	// The request line names the method whatever the answer, so a call
	// refused below (a method the gateway does not serve, a missing key)
	// says what the client asked for. A name outside the bounded pattern is
	// not logged.
	if u := usageFor(r); u != nil && ok {
		u.codeAssistMethod = method
	}
	if !s.codeAssistEnabled(w, r) {
		return
	}
	profile := codeAssistProfile()
	if !ok {
		problem(w, 404, "route_not_found", "Unknown Code Assist call; the route is /code-assist/v1internal:{method}")
		return
	}
	switch profile.MethodClass(method) {
	case "metered":
		s.codeAssistGenerate(w, r, method)
	case "relayed":
		s.codeAssistRelay(w, r, http.MethodPost, "/v1internal:"+method)
	default:
		problem(w, 404, "subscription_path_not_forwarded", "The gateway does not forward the Code Assist method "+method+": it serves the Antigravity client's generation calls and its setup calls only")
	}
}

// codeAssistPoll serves GET /code-assist/v1internal/operations/{operation},
// the long-running operation an onboarding call returns.
func (s *Server) codeAssistPoll(w http.ResponseWriter, r *http.Request) {
	if !s.codeAssistEnabled(w, r) {
		return
	}
	operation := r.PathValue("operation")
	if !codeAssistOperation.MatchString(operation) {
		problem(w, 404, "route_not_found", "Unknown Code Assist operation")
		return
	}
	s.codeAssistRelay(w, r, http.MethodGet, "/v1internal/operations/"+operation)
}

// codeAssistKeyInURL refuses a query that carries a key: the gateway key
// and Google's credential travel in headers only.
func codeAssistKeyInURL(w http.ResponseWriter, r *http.Request) bool {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || query.Has("key") || len(r.URL.RawQuery) > maxSubscriptionQuery {
		problem(w, 400, "invalid_request", "Send the gateway key in the "+config.GatewayKeyHeader+" header and leave Google's credential in Authorization; no key travels in the URL")
		return true
	}
	return false
}

// codeAssistHost is the host the forwarder says the client was pointed at:
// one of the profile's hosts, the first when the header is absent.
func codeAssistHost(w http.ResponseWriter, r *http.Request, profile *config.SubscriptionProfile) (string, bool) {
	values := r.Header.Values(profile.HostHeader)
	switch {
	case len(values) == 0:
		return profile.Hosts[0], true
	case len(values) == 1 && profile.OfficialHost(strings.TrimSpace(values[0])):
		return strings.ToLower(strings.TrimSpace(values[0])), true
	}
	problem(w, 400, "invalid_request", profile.HostHeader+" names one of "+strings.Join(profile.Hosts, ", "))
	return "", false
}

// codeAssistAlias is the first alias, in configuration order, that serves
// the Code Assist capability through a connection on host and that the
// key may call: the connection a relayed call goes to.
func (s *Server) codeAssistAlias(r *http.Request, c *config.Config, k *config.Key, host string) *config.Model {
	for i := range c.Models {
		m := &c.Models[i]
		if m.Disabled || config.IsWildcardAlias(m.ID) || !m.Supports("code_assist") || len(m.Targets) != 1 || !allowed(k, m.ID) || !modelPlanAllows(r, c, m, "code_assist") {
			continue
		}
		for j := range c.Providers {
			p := &c.Providers[j]
			if p.ID != m.Targets[0].Provider {
				continue
			}
			if profile, ok := p.SubscriptionProfile(); ok && profile.Protocol == "code_assist" {
				if u, err := url.Parse(p.BaseURL); err == nil && strings.EqualFold(u.Hostname(), host) {
					return m
				}
			}
		}
	}
	return nil
}

// codeAssistRelay sends one of the client's setup calls to the Code Assist
// connection the key may use, with the client's credential, unmetered.
func (s *Server) codeAssistRelay(w http.ResponseWriter, r *http.Request, method, path string) {
	if codeAssistKeyInURL(w, r) {
		return
	}
	var ok bool
	if r, ok = s.withSubscriptionCredential(w, r, "code_assist"); !ok {
		return
	}
	k := s.callerFor(w, r, "route:code_assist")
	if k == nil {
		return
	}
	profile := codeAssistProfile()
	host, ok := codeAssistHost(w, r, profile)
	if !ok {
		return
	}
	c := s.current(r)
	model := s.codeAssistAlias(r, c, k, host)
	if model == nil {
		problem(w, 403, "model_forbidden", "This key may call no Code Assist alias served on "+host+"; an administrator adds an alias with the code_assist capability on a connection to that host and allows it for the key")
		return
	}
	var payload []byte
	if method == http.MethodPost {
		limit := c.RequestBodyLimit(model, false)
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			bodyProblem(w, err, "Request exceeds "+mibText(limit))
			return
		}
		payload = raw
	}
	if admitted, ok := s.admitSubscription(w, r, model, model); !ok {
		return
	} else {
		r = admitted
	}
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == model.Targets[0].Provider {
			provider = &c.Providers[i]
		}
	}
	if provider == nil {
		s.fail(w, r, 500, "invalid_configuration", "Missing provider", errors.New("code assist alias without its provider"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), c.Network.TotalTimeout())
	defer cancel()
	upstream, err := s.forwardMethod(ctx, method, provider, path, r.Header.Get("Content-Type"), payload)
	if err != nil {
		s.upstreamFailed(w, r, ctx, provider.ID, err)
		return
	}
	defer upstream.Body.Close()
	s.relaySubscriptionResponse(w, r, upstream)
	w.Header().Set("Content-Type", upstream.Header.Get("Content-Type"))
	w.Header().Set("X-Gateway-Provider", provider.ID)
	// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
	w.WriteHeader(upstream.StatusCode)
	s.relayStream(w, r, upstream.Body, provider.ID)
}

// codeAssistGenerate serves a metered Code Assist method: one send, to the
// alias's one connection, measured like a native generateContent call.
func (s *Server) codeAssistGenerate(w http.ResponseWriter, r *http.Request, method string) {
	if codeAssistKeyInURL(w, r) {
		return
	}
	stream := method == "streamGenerateContent"
	if alt := r.URL.Query().Get("alt"); (stream && alt != "sse") || (!stream && alt != "" && alt != "json") {
		problem(w, 400, "invalid_request", "streamGenerateContent needs ?alt=sse; generateContent answers JSON")
		return
	}
	var ok bool
	if r, ok = s.withSubscriptionCredential(w, r, "code_assist"); !ok {
		return
	}
	k := s.callerForInference(w, r, "route:code_assist")
	if k == nil {
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		problem(w, 415, "unsupported_media_type", "application/json required")
		return
	}
	ceiling := s.current(r).RequestBodyCeiling(false)
	release, ok := s.admitInference(w, r, ceiling)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, ceiling)
	payload, err := io.ReadAll(r.Body)
	if err != nil {
		problem(w, 413, "request_too_large", "Request exceeds "+mibText(ceiling))
		return
	}
	var body map[string]json.RawMessage
	var inner map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil || body == nil || json.Unmarshal(body["request"], &inner) != nil || inner == nil || !validGeminiContents(inner) {
		problem(w, 400, "invalid_request", "A Code Assist call is a JSON object with a model and a request holding non-empty contents")
		return
	}
	if repeatsMember(payload) {
		// The meters read the decoded request; a repeated member could
		// hide part of it from them and not from the provider.
		problem(w, 400, "invalid_request", "The request body repeats a member name; send each member once")
		return
	}
	var alias string
	if json.Unmarshal(body["model"], &alias) != nil || alias == "" {
		problem(w, 400, "invalid_model", "model is required")
		return
	}
	if !allowed(k, alias) {
		codeAssistModelForbidden(w, r, k, alias)
		return
	}
	c := s.current(r)
	model, _ := c.ResolveModel(alias)
	if model == nil || model.Disabled {
		problem(w, 404, "model_not_found", "Unknown model")
		return
	}
	if !s.withinModelBodyLimit(w, r, model, false, len(payload)) {
		return
	}
	alias = servedName(r, alias, model)
	if !model.Supports("code_assist") {
		problem(w, 422, "capability_unsupported", "Model does not serve Code Assist calls")
		return
	}
	if !s.requireModelFeatures(w, r, k, model, "code_assist") {
		return
	}
	// Budget tiers and auto routing never apply: an alias paid by a
	// person's plan is not moved to or from a key.
	if admitted, ok := s.admitSubscription(w, r, model, model); !ok {
		return
	} else {
		r = admitted
	}
	if !s.admitModelRate(w, r, k, alias) {
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), codeAssistEnvelopeKey{}, true))
	if u := usageFor(r); u != nil {
		u.operation, u.model, u.stream = "code_assist", alias, stream
	}
	if tagged, ok := s.tagTargets(w, r, model, nil); !ok {
		return
	} else {
		model = tagged
	}
	// The envelope's request is a Gemini GenerateContentRequest: agent
	// recognition reads it as it reads the Gemini route's body, with the
	// built-in antigravity rule (its session field is a member of it).
	s.noteAgentRun(r, "generate_content", inner)
	requestBytes := codeAssistMeterRequest(inner, body["request"])
	if !s.prepareQuota(w, r, model, "generate_content", requestBytes) {
		return
	}
	if !s.beginDurableUsage(w, r, model, "generate_content", requestBytes) {
		return
	}
	r, ctx, cancel, ok := s.attemptContext(w, r, model, stream)
	if !ok {
		return
	}
	defer cancel()
	target := model.Targets[0]
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == target.Provider {
			provider = &c.Providers[i]
		}
	}
	if provider == nil || provider.Protocol != "code_assist" {
		s.fail(w, r, 500, "invalid_configuration", "Code Assist model requires a Code Assist provider", errors.New("code assist target has no code_assist provider"))
		return
	}
	body["model"], _ = json.Marshal(target.Model)
	rewritten, err := json.Marshal(body)
	if err != nil {
		problem(w, 400, "invalid_request", "Cannot encode request")
		return
	}
	path := "/v1internal:" + method
	if networkErr := s.providerNetworkCheck(ctx, provider); networkErr != nil {
		// gateway:problem-policy provider-local transport admission refuses before the send
		writeUpstreamProblem(w, ctx, networkErr)
		return
	}
	parent := telemetry.FromContext(ctx)
	attempt := parent.Child()
	started := time.Now()
	if !s.admitTargetPrice(r, alias, target, "generate_content") {
		modelPriceRequired(w, alias)
		return
	}
	releaseDestination, admissionErr := s.acquireDestination(ctx, c, target, provider)
	if admissionErr != nil {
		// gateway:problem-policy destination admission capacity intentionally refuses this attempt
		problem(w, 503, "destination_overloaded", "Destination admission unavailable; retry later")
		return
	}
	completeAttempt, circuitErr := s.beforeAttemptAdmission(ctx, c, target, provider, path)
	if circuitErr != nil {
		releaseDestination()
		s.recordSkippedAttempt(ctx, r, target.Provider, alias, "code_assist", circuitSkipReason(circuitErr), "")
		// gateway:problem-policy circuit policy intentionally refuses an upstream attempt
		s.attemptAdmissionFailed(w, r, circuitErr)
		return
	}
	s.captureValuation(ctx, provider.ID, target.Model, "generate_content", requestBytes)
	upstream, err := s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, path, "application/json", subscriptionBody(ctx, provider, payload, rewritten))
	if providerNotSent(err) {
		usageFor(r).retractSend()
		releaseDestination()
		completeAttempt(0, err)
		// gateway:problem-policy provider admission refused without a send
		writeUpstreamProblem(w, ctx, err)
		return
	}
	if err != nil || upstream == nil {
		releaseDestination()
	} else {
		holdDestinationResponse(upstream, releaseDestination)
	}
	status, result := upstreamErrorStatus(ctx, err), upstreamResult(ctx)
	if upstream != nil {
		status, result = upstream.StatusCode, "response"
	}
	completeAttempt(status, attemptOutcome(status, err, upstream != nil))
	s.metrics.Attempt(target.Provider, alias, result, time.Since(started))
	s.metrics.ProviderError(target.Provider, alias, providerErrorClass(result, status))
	s.armProviderCut(r, completeAttempt, status, err == nil && upstream != nil, target.Provider, alias)
	if u := usageFor(r); u != nil {
		u.attempts++
		u.noteAttemptOutcome(status, err, false)
	}
	genai := attemptGenAI(r, provider, target.Provider, target.Model, alias, "code_assist", status, err)
	s.tracer.Record(telemetry.Span{Context: attempt, Name: attemptSpanName("POST provider.code_assist", genai), Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: parent.RequestID, GenAI: genai})
	spanAttempt(ctx, attempt, started, status, err, target.Provider, target.Model, alias, "", "code_assist", http.MethodPost, true, false)
	ida := identityAttrs(logIdentity(r))
	s.log.LogAttrs(r.Context(), slog.LevelInfo, "upstream_attempt", logAttemptAttrs([]slog.Attr{slog.String("request_id", parent.RequestID), slog.String("correlation_id", parent.RequestID), slog.String("trace_id", parent.TraceID), slog.String("span_id", attempt.SpanID), slog.String("parent_span_id", parent.SpanID), slog.String("provider", target.Provider), slog.String("model", alias), slog.String("capability", "code_assist"), slog.Int("status", status), slog.String("result", result), slog.Int64("duration_ms", time.Since(started).Milliseconds()), ida[0], ida[1], ida[2], ida[3]}, policyNotApplied(c, target))...)
	if err != nil {
		s.logAttemptFailure(telemetry.ContextWithSpan(ctx, attempt), target.Provider, alias, err)
		// gateway:problem-logged logAttemptFailure already owns this final upstream attempt cause
		writeUpstreamProblem(w, ctx, err)
		return
	}
	s.observeDurableResponse(r, upstream, "generate_content", stream && upstream.StatusCode < 400)
	defer upstream.Body.Close()
	w.Header().Set("Content-Type", upstream.Header.Get("Content-Type"))
	w.Header().Set("X-Gateway-Provider", target.Provider)
	s.addResponseDetails(w, r, upstream, target)
	if retry := upstream.Header.Get("Retry-After"); retry != "" && (status == 429 || status == 503) {
		w.Header().Set("Retry-After", retry)
	}
	if u := usageFor(r); u != nil {
		u.provider = target.Provider
	}
	// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
	w.WriteHeader(status)
	if stream && status < 400 {
		s.copyInferenceStream(w, r, upstream.Body, "generate_content")
		return
	}
	capture := newUsageCapture(usageFor(r))
	_, _ = relayCopy(w, io.TeeReader(upstream.Body, newGeminiReducingWriter(capture)))
	capture.body = codeAssistInner(capture.body)
	capture.parseGemini(usageFor(r))
}
