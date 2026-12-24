package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// Subscription passthrough (subscription_passthrough). The rules and
// how to add a client are in internal/config/subscription_passthrough.go;
// this file is the request path, the same for every profile:
//
//  1. withSubscriptionCredential, at the top of a route the client calls:
//     the gateway key moves from X-Gateway-Key to where every route reads
//     it, and the client's own credential leaves the request's headers for
//     a private context value. From there on nothing that reads, hashes,
//     logs or captures the request can see it.
//  2. admitSubscription, once the alias is known. Whether a request is
//     forwarded with the client's credential is decided by the alias's
//     connection alone (auth type client_subscription), never by what the
//     request looks like: not its User-Agent, not a token prefix. A
//     request that is not a plan sign-in is refused, never rerouted.
//  3. authorizeUpstream (upstream_auth.go) builds the one provider request:
//     the client's own headers, query and credential, to the host
//     validation fixed. The gateway adds only its tracing headers.
//  4. relaySubscriptionResponse hands the provider's answer back with its
//     own status, headers and body.
//
// The credential is never written anywhere: not to the store, a cache, a
// log, a span, a captured body or a replayable record. A subscription
// request is sent once: no retry, no fallback, no answer cache, and its
// outcome never changes the health another person's request is routed by.

// subscriptionCredential is the plan credential a client sent with one
// request, with the rest of what that client sent. It has no exported
// field and prints as a fixed word, so a log line, a %v or a JSON encoding
// of a structure that holds it cannot leak it.
type subscriptionCredential struct {
	profile *config.SubscriptionProfile
	// value is the whole credential header value, scheme included; valid
	// says it has the profile's shape.
	value string
	valid bool
	// marked says the request is authenticated by a plan sign-in, not by
	// an API key of the person's own (the profile's marker or shape).
	marked bool
	// headers are the client's request headers that reach the provider as
	// sent (the profile's deny-list removed), and query its query string.
	headers http.Header
	query   string
}

// redactedCredential is the one mask a credential is ever shown as.
const redactedCredential = "[redacted]"

func (subscriptionCredential) String() string       { return redactedCredential }
func (subscriptionCredential) GoString() string     { return redactedCredential }
func (subscriptionCredential) LogValue() slog.Value { return slog.StringValue(redactedCredential) }
func (subscriptionCredential) MarshalJSON() ([]byte, error) {
	return []byte(`"` + redactedCredential + `"`), nil
}
func (subscriptionCredential) MarshalText() ([]byte, error) { return []byte(redactedCredential), nil }

// subscriptionOfferKey holds what the client sent; subscriptionGrantKey holds
// it once admitSubscription accepted it for this request's alias. Only a
// grant is ever sent.
type (
	subscriptionOfferKey struct{}
	subscriptionGrantKey struct{}
)

// subscriptionRouteProtocol is the protocol whose profile a route's clients
// use: the Messages routes are the Anthropic client's, the Responses route
// the OpenAI client's, the Code Assist route the Antigravity client's. A route with no profile ("models") only takes the
// gateway key from X-Gateway-Key and drops the credential beside it.
var subscriptionRouteProtocol = map[string]string{"messages": "anthropic", "responses": "openai", "code_assist": "code_assist"}

// maxSubscriptionQuery bounds the query string relayed to the provider.
const maxSubscriptionQuery = 1024

// withSubscriptionCredential prepares a request of a route a subscription
// client calls. Without the flag the request is returned as it came. With
// X-Gateway-Key, the gateway key becomes the request's bearer and what the
// client sent as its own credential is kept apart for admitSubscription;
// the credential headers are removed, so a later step cannot mistake one
// for the gateway key or read it. It answers by itself, and returns false,
// only for a profile whose client must not see a 401 for the gateway key.
func (s *Server) withSubscriptionCredential(w http.ResponseWriter, r *http.Request, capability string) (*http.Request, bool) {
	if !s.current(r).Features[config.SubscriptionPassthroughFlag] {
		return r, true
	}
	profile, _ := config.SubscriptionProfileFor(subscriptionRouteProtocol[capability])
	// refusal is the profile whose client must not see a 401 for the
	// gateway key: the route's own, or on a route every client calls (the
	// model list) the one the request's client belongs to.
	refusal := profile
	if refusal == nil {
		for _, p := range config.SubscriptionProfiles() {
			if p.KeyRefusalStatus != 0 && p.OfficialClient(r.Header.Get("User-Agent")) {
				refusal, _ = config.SubscriptionProfileFor(p.Protocol)
			}
		}
	}
	if refusal != nil && refusal.KeyRefusalStatus == 0 {
		refusal = nil
	}
	key := strings.TrimSpace(r.Header.Get(config.GatewayKeyHeader))
	if key == "" {
		// The client's plan sign-in with no gateway key at all: the same
		// refusal as an unknown key, in the status this client can show.
		// Only when the bearer is not a credential of this gateway: a
		// gateway key or a gateway JWT in Authorization keeps working as
		// before, whatever it looks like.
		if refusal != nil && refusal.PlanSignIn(strings.Join(r.Header.Values(refusal.MarkerHeader), ","), strings.TrimSpace(r.Header.Get(refusal.CredentialHeader))) {
			if k, err := s.authenticate(r); err == nil && k == nil {
				gatewayKeyRefused(w, refusal)
				return r, false
			}
		}
		if profile != nil && s.foreignCredential(r) {
			return r.WithContext(context.WithValue(r.Context(), subscriptionForeignKey{}, true)), true
		}
		return r, true
	}
	if rest, ok := strings.CutPrefix(key, "Bearer "); ok {
		key = strings.TrimSpace(rest)
	}
	out := r.Clone(r.Context())
	out.Header.Del("X-Api-Key")
	out.Header.Del(config.GatewayKeyHeader)
	out.Header.Set("Authorization", "Bearer "+key)
	if refusal != nil {
		// Checked here so that an unknown key is not answered 401 further
		// on. A lookup that fails is left to the route, which answers 503.
		if k, err := s.authenticate(out); err == nil && k == nil {
			gatewayKeyRefused(w, refusal)
			return r, false
		}
	}
	if profile == nil {
		// The model list: a client whose profile fetches it from the
		// provider (CatalogPath) keeps its plan sign-in for that one
		// request. Any other credential goes no further: the gateway key
		// is all the route needs.
		if profile = catalogProfile(r); profile == nil {
			return out, true
		}
	}
	offered := strings.TrimSpace(r.Header.Get(profile.CredentialHeader))
	out.Header.Del(profile.CredentialHeader)
	out.Header.Set("Authorization", "Bearer "+key)
	if offered == "" && r.Header.Get("X-Api-Key") == "" {
		return out, true
	}
	credential := subscriptionCredential{
		profile: profile,
		value:   offered,
		valid:   validSubscriptionCredential(profile, offered),
		marked:  profile.PlanSignIn(strings.Join(r.Header.Values(profile.MarkerHeader), ","), offered),
		headers: http.Header{},
	}
	for name, values := range r.Header {
		if profile.SubscriptionForwardedRequestHeader(name) && !strings.EqualFold(name, profile.CredentialHeader) {
			credential.headers[name] = slices.Clone(values)
		}
	}
	if profile.RelayQuery && len(r.URL.RawQuery) <= maxSubscriptionQuery {
		credential.query = r.URL.RawQuery
	}
	return out.WithContext(context.WithValue(out.Context(), subscriptionOfferKey{}, credential)), true
}

// subscriptionForeignKey marks a request whose gateway key travels in
// Authorization and that also carries, in x-api-key, a credential that is
// not a key of this gateway: a person's own provider key, which a keyed
// alias would drop and serve with the connection's key.
type subscriptionForeignKey struct{}

// foreignCredential reports whether x-api-key carries something other than
// the gateway key the request is authenticated by: not the same value as
// the Authorization bearer, and not a key of this gateway. An Anthropic
// client that sends its gateway key in x-api-key alone, or in both
// headers, is not affected.
func (s *Server) foreignCredential(r *http.Request) bool {
	extra := strings.TrimSpace(r.Header.Get("X-Api-Key"))
	bearer := strings.TrimSpace(r.Header.Get("Authorization"))
	if extra == "" || bearer == "" {
		return false
	}
	if token, ok := strings.CutPrefix(bearer, "Bearer "); ok && strings.TrimSpace(token) == extra {
		return false
	}
	probe := r.Clone(r.Context())
	probe.Header.Set("Authorization", "Bearer "+extra)
	k, err := s.authenticate(probe)
	return err == nil && k == nil
}

// catalogProfile is the profile whose client fetches its model list from
// the provider and whose plan sign-in, in its own credential header, the
// request carries; nil for any other request.
func catalogProfile(r *http.Request) *config.SubscriptionProfile {
	for _, p := range config.SubscriptionProfiles() {
		if p.CatalogPath == "" {
			continue
		}
		credential := strings.TrimSpace(r.Header.Get(p.CredentialHeader))
		if profile, _ := config.SubscriptionProfileFor(p.Protocol); validSubscriptionCredential(profile, credential) && profile.PlanSignIn(strings.Join(r.Header.Values(profile.MarkerHeader), ","), credential) {
			return profile
		}
	}
	return nil
}

// gatewayKeyRefused answers a missing or unknown gateway key in the status
// the profile's client shows to the person instead of acting on.
func gatewayKeyRefused(w http.ResponseWriter, profile *config.SubscriptionProfile) {
	// gateway:problem-policy a 4xx from the profile's data: the caller's gateway key was missing or unknown
	problem(w, profile.KeyRefusalStatus, "gateway_key_required", "The gateway did not accept the request: send your gateway key in the "+config.GatewayKeyHeader+" header. Your "+profile.ID+" sign-in is not the problem and needs no refresh")
}

// validSubscriptionCredential checks the shape of a credential header:
// the profile's scheme, a bounded printable token and nothing else.
func validSubscriptionCredential(p *config.SubscriptionProfile, value string) bool {
	token, ok := strings.CutPrefix(value, p.CredentialScheme+" ")
	if !ok || token == "" || len(value) > p.MaxCredentialBytes {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= ' ' || token[i] >= 0x7f {
			return false
		}
	}
	return true
}

// admitSubscription applies the rules of an alias served by a
// client_subscription connection, once every step that can change the
// alias has run. requested is the alias the client named, before auto
// routing or a budget tier moved it. It answers the refusal itself and
// returns the request to continue with.
//
// A request stays on the side it started. One that named a subscription
// alias is never served by a connection with a key: it would be billed per
// token unannounced. One that carries a client's own provider credential
// and names any other alias is refused, never served with the connection's
// key and the credential dropped: the person meant their plan to pay.
func (s *Server) admitSubscription(w http.ResponseWriter, r *http.Request, requested, model *config.Model) (*http.Request, bool) {
	c := s.current(r)
	wanted, served := c.SubscriptionModel(requested), c.SubscriptionModel(model)
	credential, offered := r.Context().Value(subscriptionOfferKey{}).(subscriptionCredential)
	if !wanted && !served {
		if offered || r.Context().Value(subscriptionForeignKey{}) != nil {
			problem(w, 422, "subscription_credential_unexpected", "The request carries the client's own provider credential next to the gateway key, and this alias is paid by the gateway's connection, not by your plan. Name an alias served by your own plan, or send the gateway key alone")
			return r, false
		}
		return r, true
	}
	if wanted != served {
		problem(w, 422, "subscription_route_changed", "A request for an alias served by the person's own provider plan is never moved to another alias, nor another alias's request onto a plan; a routing or budget rule tried to")
		return r, false
	}
	if !c.Features[config.SubscriptionPassthroughFlag] {
		problem(w, 404, "feature_disabled", "This alias requires the subscription_passthrough feature")
		return r, false
	}
	profile := subscriptionProfileOf(c, model)
	if r.Context().Value(internalCallerKey{}) != nil || r.Context().Value(playgroundCallerKey{}) != nil || shadowCall(r) || providerBatchPass(r) || providerBatchStaging(r) {
		problem(w, 422, "subscription_client_required", "This alias is served only to the client of the person whose plan pays for it; the gateway never calls it by itself")
		return r, false
	}
	switch {
	case profile == nil:
		problem(w, 422, "subscription_client_required", "This alias has no supported client")
		return r, false
	case !offered || credential.profile != profile || !credential.valid:
		problem(w, 401, "subscription_credential_required", "This alias is paid by your own provider plan: sign in to the provider's official client, send the gateway key in the "+config.GatewayKeyHeader+" header and leave the client's own credential in "+profile.CredentialHeader+" ("+profile.CredentialScheme+")")
		return r, false
	case !credential.marked:
		// An API key of the person's own arrives the same way and is not
		// a plan: it bills per token, so it is not served as "covered".
		problem(w, 403, "subscription_sign_in_required", "The client is not signed in with a provider plan. Sign in to the client with your plan; an API key of your own is not accepted on this alias")
		return r, false
	}
	if u := usageFor(r); u != nil {
		u.subscription = profile.ID
	}
	return r.WithContext(context.WithValue(r.Context(), subscriptionGrantKey{}, credential)), true
}

// subscriptionProfileOf is the profile of a subscription alias's connection.
func subscriptionProfileOf(c *config.Config, m *config.Model) *config.SubscriptionProfile {
	if m == nil || len(m.Targets) == 0 {
		return nil
	}
	for i := range c.Providers {
		if c.Providers[i].ID == m.Targets[0].Provider {
			profile, _ := c.Providers[i].SubscriptionProfile()
			return profile
		}
	}
	return nil
}

// subscriptionGranted reports whether ctx carries a credential granted for
// this connection: the request is the official client's, relayed whole.
func subscriptionGranted(ctx context.Context, p *config.Provider) bool {
	profile, ok := p.SubscriptionProfile()
	if !ok {
		return false
	}
	credential, granted := ctx.Value(subscriptionGrantKey{}).(subscriptionCredential)
	return granted && credential.profile == profile
}

// setSubscriptionCredential makes the provider request of a
// client_subscription connection the client's own: its headers, its query
// string and its credential. It refuses, and sends nothing, without a
// grant for this connection's profile, on a call the gateway makes by
// itself, and for any host but the profile's: the configuration already
// fixed the host, and this is the last check before the credential leaves.
func setSubscriptionCredential(ctx context.Context, req *http.Request, p *config.Provider) error {
	profile, ok := p.SubscriptionProfile()
	if !ok {
		return errProviderAuth
	}
	credential, granted := ctx.Value(subscriptionGrantKey{}).(subscriptionCredential)
	if !granted || credential.profile != profile || !credential.valid || ctx.Value(internalCallerKey{}) != nil {
		return errSubscriptionCredential
	}
	if req.URL.Scheme != "https" || req.URL.Port() != "" || !profile.OfficialHost(req.URL.Hostname()) {
		return errSubscriptionCredential
	}
	contentType := req.Header.Get("Content-Type")
	for name := range req.Header {
		delete(req.Header, name)
	}
	// Never sent (a nil value): it only lets net/http use another
	// connection when the pooled one was already closed before anything
	// was written. That is not a second send.
	req.Header["X-Idempotency-Key"] = nil
	for name, values := range credential.headers {
		req.Header[name] = slices.Clone(values)
	}
	if req.Header.Get("Content-Type") == "" && contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if req.URL.RawQuery == "" {
		req.URL.RawQuery = credential.query
	}
	req.Header.Set(profile.CredentialHeader, credential.value)
	return nil
}

// errSubscriptionCredential: a client_subscription connection was about to
// be called without a credential granted to this request. Nothing is sent.
var errSubscriptionCredential = fmt.Errorf("%w: no plan credential was granted to this request", errProviderAuth)

// subscriptionCovered is the valuation reason of a request a person's plan
// paid for whose list price can be worked out; subscriptionCoveredUnpriced
// of one without a price. A receipt can also confirm plan coverage while
// the provider outcome remains indeterminate.
const (
	subscriptionCovered              = usagerepo.ReasonCoveredBySubscription
	subscriptionCoveredUnpriced      = usagerepo.ReasonCoveredBySubscription + ":unpriced"
	subscriptionCoveredIndeterminate = usagerepo.ReasonCoveredBySubscription + ":indeterminate"
)

// subscriptionBody returns the bytes to send for a subscription request:
// the client's own, byte for byte, unless a rule of the gateway (a request
// ceiling, a parameter policy, an alias named differently from the
// provider's model) changed the request, in which case rewritten is sent.
func subscriptionBody(ctx context.Context, p *config.Provider, original, rewritten []byte) []byte {
	if !subscriptionGranted(ctx, p) || bytes.Equal(original, rewritten) {
		return rewritten
	}
	if bytes.Equal(canonicalCacheJSON(original), canonicalCacheJSON(rewritten)) {
		return original
	}
	return rewritten
}

// subscriptionRoutes registers what the profiles' clients call besides
// their inference routes: the probes the gateway answers by itself and the
// paths it refuses with a reason. Neither reads a credential, and nothing
// is sent anywhere. With the flag off both answer as an unknown path.
func (s *Server) subscriptionRoutes(mux *http.ServeMux) {
	for _, profile := range config.SubscriptionProfiles() {
		for _, probe := range profile.Probes {
			mux.HandleFunc(probe.Method+" "+probe.Path, func(w http.ResponseWriter, r *http.Request) {
				if !s.current(r).Features[config.SubscriptionPassthroughFlag] {
					http.NotFound(w, r)
					return
				}
				// gateway:problem-policy the fixed status of a client's connection probe; nothing fails here
				w.WriteHeader(probe.Status)
			})
		}
		for _, path := range profile.NotForwarded {
			mux.HandleFunc(path.Method+" "+path.Path, func(w http.ResponseWriter, r *http.Request) {
				if !s.current(r).Features[config.SubscriptionPassthroughFlag] {
					http.NotFound(w, r)
					return
				}
				problem(w, 404, "subscription_path_not_forwarded", "The gateway forwards the "+profile.ID+" client's inference requests only; this path is not forwarded. "+path.Effect)
			})
		}
	}
}

// relaySubscriptionResponse hands the provider's response headers to the
// client of a subscription request as the provider sent them, cookies and
// the framing of the body excepted: the client reads its own retry time,
// request ID and plan limits from them. The headers that report the plan's
// usage windows are also logged once for the operator, with who made the
// request, and recorded on the request's span; when the provider sends
// none, nothing is logged, recorded or derived.
func (s *Server) relaySubscriptionResponse(w http.ResponseWriter, r *http.Request, upstream *http.Response) {
	u := usageFor(r)
	if u == nil || u.subscription == "" || upstream == nil {
		return
	}
	var prefix string
	var contains []string
	for _, profile := range config.SubscriptionProfiles() {
		if profile.ID == u.subscription {
			prefix, contains = strings.ToLower(profile.PlanUsageHeaderPrefix), profile.PlanUsageHeaderContains
		}
	}
	var plan []string
	for name, values := range upstream.Header {
		if config.SubscriptionDeniedResponseHeader(name) {
			continue
		}
		w.Header()[name] = slices.Clone(values)
		lower := strings.ToLower(name)
		if prefix == "" || !strings.HasPrefix(lower, prefix) || len(values) != 1 || !rateLimitValue.MatchString(values[0]) {
			continue
		}
		if len(contains) == 0 || slices.ContainsFunc(contains, func(word string) bool { return strings.Contains(lower, word) }) {
			plan = append(plan, name)
		}
	}
	if len(plan) == 0 {
		return
	}
	slices.Sort(plan)
	if len(plan) > maxPlanUsageHeaders {
		plan = plan[:maxPlanUsageHeaders]
	}
	attrs := []any{"request_id", requestIDOf(r), "client", u.subscription, "key_id", u.keyID, "principal", u.principal, "team", u.team, "organization", u.organization}
	pairs := make([]string, 0, len(plan))
	for _, name := range plan {
		field := strings.ReplaceAll(strings.ToLower(name), "-", "_")
		attrs = append(attrs, field, upstream.Header.Get(name))
		pairs = append(pairs, field+"="+upstream.Header.Get(name))
	}
	u.planUsage = strings.Join(pairs, ",")
	if s.log != nil {
		s.log.InfoContext(r.Context(), "subscription_plan_usage", attrs...)
	}
}

// maxPlanUsageHeaders bounds the plan usage values of one log line.
const maxPlanUsageHeaders = 16

// relayPlanCatalog answers the model list of a client signed in to its own
// plan whose profile fetches the list from the provider (CatalogPath, the
// Codex profile): one request to the plan's catalog with the client's own
// headers and credential, never cached. The client receives the provider's
// entry for each alias the key may call on that plan, renamed to the alias,
// and the gateway's own entry for an alias the provider's list does not
// name; an alias the key cannot call is never listed. A provider error
// goes back as sent: the client acts on it (a 401 starts its refresh).
// It returns false, and sends nothing, for any other request or when the
// key may call no alias on that plan: the list is then the gateway's own.
func (s *Server) relayPlanCatalog(w http.ResponseWriter, r *http.Request, c *config.Config, k *config.Key, listed []listedModel) bool {
	credential, offered := r.Context().Value(subscriptionOfferKey{}).(subscriptionCredential)
	if !offered || credential.profile.CatalogPath == "" || !credential.valid || !credential.marked {
		return false
	}
	var plan []listedModel
	for _, m := range listed {
		if config.IsWildcardAlias(m.id) || subscriptionProfileOf(c, &m.model) != credential.profile {
			continue
		}
		if slices.ContainsFunc(credential.profile.Capabilities, func(capability string) bool {
			return m.model.Supports(capability) && config.InferenceEnabled(c.Features, capability) && modelPlanAllows(r, c, &m.model, capability) && (hasScope(k, "route:"+capability) || hasScope(k, "route:*"))
		}) {
			plan = append(plan, m)
		}
	}
	var provider *config.Provider
	for i := range c.Providers {
		if len(plan) > 0 && c.Providers[i].ID == plan[0].model.Targets[0].Provider {
			provider = &c.Providers[i]
		}
	}
	if provider == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithValue(r.Context(), subscriptionGrantKey{}, credential), c.Network.TotalTimeout())
	defer cancel()
	upstream, err := s.forwardMethod(ctx, http.MethodGet, provider, credential.profile.CatalogPath, "", nil)
	if err != nil {
		s.upstreamFailed(w, r, ctx, provider.ID, err)
		return true
	}
	defer upstream.Body.Close()
	body, err := io.ReadAll(io.LimitReader(upstream.Body, codexCatalogByteLimit+1))
	if err != nil {
		s.fail(w, r, 502, "provider_response_failed", "The provider's model catalog could not be read", err)
		return true
	}
	for name, values := range upstream.Header {
		if !config.SubscriptionDeniedResponseHeader(name) {
			w.Header()[name] = slices.Clone(values)
		}
	}
	w.Header().Set("X-Gateway-Provider", provider.ID)
	if upstream.StatusCode != http.StatusOK {
		// A provider refusal, or a 304 to the client's If-None-Match: the
		// client acts on it as sent.
		// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
		w.WriteHeader(upstream.StatusCode)
		_, _ = w.Write(body)
		return true
	}
	var catalog struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if len(body) > codexCatalogByteLimit || json.Unmarshal(body, &catalog) != nil {
		s.fail(w, r, 502, "provider_response_failed", "The provider's model catalog is not the list its client reads", fmt.Errorf("plan catalog of %d bytes not readable", len(body)))
		return true
	}
	bySlug := make(map[string]map[string]json.RawMessage, len(catalog.Models))
	for _, entry := range catalog.Models {
		var slug string
		if json.Unmarshal(entry["slug"], &slug) == nil && slug != "" {
			bySlug[slug] = entry
		}
	}
	version := r.URL.Query().Get("client_version")
	models := make([]json.RawMessage, 0, len(plan))
	for _, m := range plan {
		override := ""
		if m.model.Codex != nil {
			override = m.model.Codex.BaseInstructions
		}
		var entry json.RawMessage
		if live, ok := bySlug[m.model.Targets[0].Model]; ok {
			entry, err = codexKnownEntry(live, m, len(models), override)
		} else {
			entry, err = codexEntry(m, len(models), version)
		}
		if err == nil {
			models = append(models, entry)
		}
	}
	w.Header().Del("Content-Type")
	corekit.WriteManagedJSON(w, http.StatusOK, map[string]any{"models": models})
	return true
}

// planIdentityValue matches the value of a device, account or installation
// identifier an official client puts in its body (Claude Code's
// metadata.user_id, Codex's client_metadata), as a JSON field or inside a
// JSON string, in a body that may be cut short.
var planIdentityValue = lazyregexp.New(`(\\*"(?:device_id|account_uuid|installation_id)\\*"\s*:\s*\\*")[^"\\]*`)

// planLegacyUserID matches the user and account parts of the single-string
// metadata.user_id of earlier Claude Code releases
// (user_<hash>_account_<uuid>_session_<uuid>).
var planLegacyUserID = lazyregexp.New(`(user_)[0-9A-Fa-f]{8,}(_account_)[0-9A-Fa-f-]*(_session_)`)

// withoutPlanIdentity is a plan request's body as the gateway keeps it in
// captured content: the device, account and installation identifiers
// masked, the session ID and everything else as sent. The provider still
// receives the body as the client sent it.
func withoutPlanIdentity(body []byte) []byte {
	body = planIdentityValue.ReplaceAll(body, []byte("${1}"+redactedCredential))
	return planLegacyUserID.ReplaceAll(body, []byte("${1}"+redactedCredential+"${2}"+redactedCredential+"${3}"))
}
