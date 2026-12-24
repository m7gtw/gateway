package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Realtime: the OpenAI Realtime API is a WebSocket. The gateway
// authenticates the key, resolves the alias, checks access, the quota
// storage and the key's session limit before the upgrade; after it, it
// relays the session message by message to the first target, with the
// provider credential set by the gateway, and admits and settles each
// response on its own (realtime_accounting.go). A session cannot fall back
// once upgraded, so only the first target is used.

func (s *Server) realtime(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["realtime"] {
		problem(w, 404, "feature_disabled", "Realtime is disabled")
		return
	}
	k := s.callerForInference(w, r, "route:realtime")
	if k == nil {
		return
	}
	// The caller may bind the request to its organization's aliases.
	c = s.current(r)
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || !strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		problem(w, 400, "upgrade_required", "Realtime needs a WebSocket upgrade")
		return
	}
	// A session is an in-flight inference request for its whole life: it
	// holds one admission slot until it closes, like a stream holds its slot
	// until EOF, so sessions count against the instance's inference limit.
	// The upgrade carries no body, so it reserves no buffered bytes.
	release, ok := s.admitInference(w, r, 0)
	if !ok {
		return
	}
	defer release()
	// The caller's request ceiling names the model of a session
	// that names none, and caps the session's events (realtime_ceilings.go).
	ceiling, ok := s.realtimeCeiling(w, r, k)
	if !ok {
		return
	}
	alias := r.URL.Query().Get("model")
	if alias == "" && ceiling != nil && ceiling.defaultModel != "" {
		alias = ceiling.defaultModel
		w.Header().Set("X-Gateway-Default-Model", alias)
	}
	if alias == "" {
		problem(w, 400, "invalid_model", "model is required")
		return
	}
	if !allowed(k, alias) {
		modelForbidden(w, r, k, alias)
		return
	}
	model, _ := c.ResolveModel(alias)
	if model == nil || model.Disabled || len(model.Targets) == 0 {
		problem(w, 404, "model_not_found", "Unknown model")
		return
	}
	if !model.Supports("realtime") {
		problem(w, 422, "capability_unsupported", "Model does not support realtime")
		return
	}
	// A realtime session is not inspected: any enforcing input or output
	// guardrail of the alias, one the key adds included, refuses it
	// before the provider is reached.
	if !s.admitRequestGuardrails(w, r, c, []string{alias}) || !s.refuseUninspectedOutput(w, r, alias, "realtime", nil, true) {
		return
	}
	if u := usageFor(r); u != nil {
		u.operation, u.model = "realtime", servedName(r, alias, model)
	}
	if filtered, ok := s.tagTargets(w, r, model, nil); !ok {
		return
	} else {
		model = filtered
	}
	target := model.Targets[0]
	if !s.admitTargetPrice(r, alias, target, "realtime") {
		modelPriceRequired(w, alias)
		return
	}
	p := s.providerByID(c, target.Provider)
	if p == nil || (p.Protocol != "" && p.Protocol != "openai") {
		problem(w, 422, "capability_unsupported", "Realtime needs an OpenAI-compatible provider")
		return
	}
	u := usageFor(r)
	if u == nil {
		s.fail(w, r, 503, "usage_unavailable", "Usage context is unavailable", errNoUsageContext)
		return
	}
	u.operation, u.model, u.provider = "realtime", servedName(r, alias, model), p.ID
	// The session was refused at admission while charged usage records
	// of earlier requests wait for the database (callerFor); each
	// response.create is checked again (onResponseCreate).
	if !s.captureUsageTags(w, r) || !s.captureAttribution(w, r) {
		return
	}
	rs := &rtSession{s: s, r: r, cfg: c, key: k, usage: u, id: corekit.RandomHex(16), ceiling: c.Realtime.SessionCeiling(), active: map[string]*rtResponse{}, audioBytesPerSecond: realtimeDefaultAudioBytesPerSecond}
	span := telemetry.FromContext(r.Context())
	rs.quotaBase = store.QuotaAdmission{ProjectID: u.projectID, RequestID: span.RequestID, TraceID: span.TraceID, KeyID: u.keyID, TeamID: u.team, Model: u.model, ProviderID: p.ID, UpstreamModel: target.Model, Connection: config.QuotaConnection(*p), Realtime: true, AttributionGroup: u.attribution.Group, Tenant: u.organization, AttributionGroupsEnabled: s.current(r).Features["attribution_groups"], CustomerOrg: u.customer.Org, CustomerTeam: u.customer.Team, CustomerMember: u.customer.Member}
	if u.ownerKind == config.OwnerKindUser {
		rs.quotaBase.OwnerUserID = u.ownerID
	}
	if c.Features["end_user_budgets"] {
		rs.quotaBase.EndUser = u.endUser
	}
	rs.quotaBase.Client = requestClient(c, r, u)
	rs.initCeiling(ceiling, targetOutputMaximum(c, target), r)
	if rs.capped != nil {
		w.Header().Set("X-Gateway-Request-Ceiling", ceilingHeader(rs.capped))
	}
	// Each response is reserved on its own once the session runs; this
	// asks only whether a policy applies, so quota storage trouble or a
	// budget without an approved audio rate refuses the session before the
	// provider is called, and an unreadable stream later fails closed.
	applies, ok := s.realtimeQuotaApplies(w, r, rs.quotaBase)
	if !ok {
		return
	}
	rs.enforced = applies || len(rpmPolicies(c, k, u)) > 0 || len(modelRatePolicies(c, k, u.model)) > 0
	if c.Features["durable_usage"] && s.usageRepository() == nil {
		s.fail(w, r, 503, "durable_usage_unavailable", "Durable receipt unavailable", errNoStorage)
		return
	}
	acquired, ok := s.acquireRealtimeLease(w, r, rs.id, k.ID, c.Realtime.SessionLimit(k.ID))
	if !ok {
		return
	}
	releaseLease := sync.OnceFunc(acquired)
	// The session counts as active from the moment it holds its slot, before
	// the provider dial and the 101, and stops counting only after the slot
	// is free: a drain (WaitRealtimeSessions) never misses a session between
	// its lease and its start, nor one whose lease is still being released.
	s.realtimeState.active.Add(1)
	defer func() {
		releaseLease()
		s.realtimeState.active.Add(-1)
	}()
	upstream, err := url.Parse(strings.TrimRight(p.BaseURL, "/") + "/realtime")
	if err != nil {
		// The parse error quotes the URL; only its redacted form is logged.
		s.fail(w, r, 502, "upstream_invalid", "Provider URL is invalid", errors.New(upstreamCause(err)))
		return
	}
	query := upstream.Query()
	query.Set("model", target.Model)
	upstream.RawQuery = query.Encode()
	// The server's read deadline would cut a long session after the
	// upgrade; the session gets its own bound instead.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	resp, ok := s.dialRealtime(w, r.WithContext(ctx), p, target, upstream)
	if !ok {
		return
	}
	backend := resp.Body.(io.ReadWriteCloser)
	// Of the provider's 101 only the handshake itself is relayed:
	// its other headers (the account's organization, the provider's request
	// ID and edge, cookies) stay inside the gateway, as on every
	// HTTP route; the rate-limit budget goes out only when the operator
	// turned it on. Extensions were not offered to the provider, so none is
	// confirmed to the client.
	h := w.Header()
	for _, name := range []string{"Upgrade", "Connection", "Sec-Websocket-Accept"} {
		if values := resp.Header.Values(name); len(values) > 0 {
			h[name] = values
		}
	}
	s.addResponseDetails(w, r, resp, target)
	// A browser that offered subprotocols drops the connection unless one
	// is selected; the client's list was not forwarded (it can carry a
	// token), so the gateway answers for it.
	if offeredSubprotocol(r, "realtime") {
		h.Set("Sec-Websocket-Protocol", "realtime")
	}
	conn, brw, err := rc.Hijack()
	if err != nil {
		_ = backend.Close()
		s.fail(w, r, 500, "internal_error", "Realtime upgrade failed", err)
		return
	}
	resp.Header, resp.Body = h, nil
	if err = resp.Write(brw); err == nil {
		err = brw.Flush()
	}
	// The hijacked 101 never passes through the status writer; logs and
	// metrics must still say the session was upgraded.
	if sw, ok := w.(*statusWriter); ok {
		sw.status, sw.wrote = http.StatusSwitchingProtocols, true
	}
	if err != nil {
		_ = conn.Close()
		_ = backend.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	rs.clientConn, rs.upstream, rs.started = conn, backend, time.Now()
	rs.fromClient = newWSReader(brw.Reader, true)
	rs.fromProvider = newWSReader(bufio.NewReader(backend), false)
	rs.toClient = &wsWriter{w: conn, deadline: conn.SetWriteDeadline}
	rs.toProvider = &wsWriter{w: backend, mask: true}
	s.log.InfoContext(r.Context(), "realtime_session_started", "realtime_session_id", rs.id, "provider", p.ID, "model", alias, "quota_enforced", rs.enforced)
	rs.run()
}

// dialRealtime opens the provider's WebSocket. Anything but a 101 is passed
// back to the client with the provider's status and body, and the headers
// an HTTP route relays (relayRealtimeRefusal), except a redirect, which
// would carry the provider credential elsewhere.
func (s *Server) dialRealtime(w http.ResponseWriter, r *http.Request, p *config.Provider, target config.Target, upstream *url.URL) (*http.Response, bool) {
	captured, credentialErr := primaryCredentialProvider(p)
	if credentialErr != nil {
		s.upstreamFailed(w, r, r.Context(), p.ID, credentialErr)
		return nil, false
	}
	p = captured

	out, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream.String(), nil)
	if err != nil {
		s.fail(w, r, 502, "upstream_invalid", "Provider URL is invalid", errors.New(upstreamCause(err)))
		return nil, false
	}
	out.Header = r.Header.Clone()
	// Hop-by-hop headers, and those the client's Connection names, do not
	// travel (RFC 9110 7.6.1); the upgrade is asked for again below.
	for _, field := range r.Header.Values("Connection") {
		for _, name := range strings.Split(field, ",") {
			if name = textproto.TrimString(name); name != "" {
				out.Header.Del(name)
			}
		}
	}
	for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		out.Header.Del(name)
	}
	// Nothing of the caller's identity reaches the provider. Extensions go
	// too: without permessage-deflate the frames stay readable for metering.
	for _, name := range []string{"Authorization", "Cookie", "Api-Key", "X-Api-Key", "Sec-Websocket-Protocol", "Sec-Websocket-Extensions", "X-Forwarded-For"} {
		out.Header.Del(name)
	}
	// A browser asks for compressed answers; a compressed refusal could not
	// be scrubbed of the credential below, so the transport negotiates (and
	// decodes) the encoding itself.
	out.Header.Del("Accept-Encoding")
	// Nor any other provider's credential, the gateway's own headers or AWS
	// signing headers.
	stripRealtimeClientHeaders(out.Header, p)
	if s.sourceIP != nil && s.sourceIP.enabled {
		stripSourceIdentityHeaders(out.Header)
	}
	out.Header.Set("Connection", "Upgrade")
	out.Header.Set("Upgrade", "websocket")
	if _, set := out.Header["User-Agent"]; !set {
		out.Header.Set("User-Agent", "")
	}
	out.Host = upstream.Host
	corekit.PropagateTrace(r.Context(), out)
	networkClient, releaseNetwork, networkErr := s.providerNetworkClient(r.Context(), p)
	if networkErr != nil {
		// gateway:problem-policy realtime transport policy refuses before handshake
		writeUpstreamProblem(w, r.Context(), networkErr)
		return nil, false
	}
	transport := networkClient.Transport
	unavailable := func(err error) {
		if stoppedByPanic(r.Context()) {
			s.log.InfoContext(r.Context(), "realtime_upstream_failed", "provider", p.ID, "error", errGatewayStopped.Error())
			// gateway:problem-logged realtime_upstream_failed records the operator emergency stop cause immediately above
			writeUpstreamProblem(w, r.Context(), err)
			return
		}
		if clientCanceled(r.Context()) {
			s.clientClosed(w, r, "upstream_unavailable", err)
			return
		}
		s.log.WarnContext(r.Context(), "realtime_upstream_failed", "provider", p.ID, "error", upstreamCause(err))
		// gateway:problem-logged realtime_upstream_failed records sanitized handshake transport cause
		problem(w, 502, "upstream_unavailable", "Realtime provider unavailable")
	}
	if err = s.authorizeUpstream(r.Context(), out, p, nil); err != nil {
		releaseNetwork()
		unavailable(err)
		return nil, false
	}
	resp, err := transport.RoundTrip(out)
	if err != nil {
		releaseNetwork()
	} else {
		holdProviderNetwork(resp, releaseNetwork)
	}
	if err != nil {
		unavailable(err)
		return nil, false
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		unavailable(errProviderAuth)
		return nil, false
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		upstreamStatus := resp.StatusCode
		// The refusal is relayed, but not an echo of the connection's
		// credential; as on every route, the scrubber sees only
		// the credential headers, so it cannot be an echo oracle.
		if resp.StatusCode >= 400 {
			resp = scrubProviderError(resp, p.Protocol, sentCredentials(out.Header, p), s.providerErrorNames)
		}
		s.logRemoteResponse(r.Context(), "realtime_response_failed", "provider", p.ID, resp.StatusCode, upstreamStatus)
		defer resp.Body.Close()
		s.relayRealtimeRefusal(w, r, resp, p, target)
		// gateway:problem-logged realtime_response_failed owns finite upstream HTTP failure metadata
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return nil, false
	}
	if _, rw := resp.Body.(io.ReadWriteCloser); !rw || !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		resp.Body.Close()
		unavailable(errors.New("provider switched to another protocol"))
		return nil, false
	}
	return resp, true
}

// relayRealtimeRefusal sets the headers of a refused dial the way the HTTP
// routes set those of a provider's answer: the body's type, the
// provider that answered, its back-off advice on 429 and 503, and the
// opt-in details of server.response_headers. Everything else the provider
// sent (cookies, its account and request identifiers, its edge's headers,
// a rate-limit budget the operator did not turn on, a second X-Request-Id
// beside the gateway's) stays inside the gateway.
func (s *Server) relayRealtimeRefusal(w http.ResponseWriter, r *http.Request, resp *http.Response, p *config.Provider, target config.Target) {
	h := w.Header()
	// Content-Encoding stays with a body the scrubber left encoded.
	for _, name := range []string{"Content-Type", "Content-Encoding"} {
		if value := resp.Header.Get(name); value != "" {
			h.Set(name, value)
		}
	}
	h.Set("X-Gateway-Provider", p.ID)
	s.addResponseDetails(w, r, resp, target)
	if retry := resp.Header.Get("Retry-After"); retry != "" && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) {
		h.Set("Retry-After", retry)
	}
}

// realtimeQuotaApplies says whether a budget or TPM policy applies to the
// session's key, failing closed (503) when quota storage is unavailable
// and refusing (422) a budget whose approved rate cannot price audio.
func (s *Server) realtimeQuotaApplies(w http.ResponseWriter, r *http.Request, a store.QuotaAdmission) (bool, bool) {
	c := s.current(r)
	if !c.Features["budget_limits"] && !c.Features["tpm_limits"] {
		return false, true
	}
	if s.quotaRepository() == nil {
		s.fail(w, r, 503, "quota_unavailable", "Quota admission unavailable", errNoStorage)
		return false, false
	}
	a.EnforceTPM = c.Features["tpm_limits"]
	a.EnforceTPD = c.Features["tpd_limits"] && c.Features["tpm_limits"]
	a.EnforceBudget = c.Features["budget_limits"]
	a.CalendarBudgetsEnabled = c.Features["calendar_budget_periods"]
	a.LifetimeBudgetsEnabled = c.Features["lifetime_budget_limits"]
	a.CustomerBudgetWindowsEnabled = c.Features["customer_budget_windows"]
	a.HierarchicalQuotasEnabled = c.Features["hierarchical_quotas"]
	a.AIToolBudgetsEnabled = c.Features[config.AIToolBudgetsFlag]
	a.TemporaryBudgetIncreasesEnabled = c.Features["temporary_budget_increases"]
	a.GlobalBudgetsEnabled = c.Features["global_budget_limits"]
	a.ProviderBudgetsEnabled = c.Features["provider_budget_limits"]
	ctx, cancel := s.admissionContext(r.Context())
	applies, err := s.quotaRepository().QuotaApplies(ctx, c.Quotas, a)
	cancel()
	switch {
	case errors.Is(err, store.ErrQuotaProfile):
		problem(w, 422, "quota_profile_unsupported", "A budget applies to this key, but the approved rate of the realtime model has no audio prices (audio_input_usd_per_million, audio_output_usd_per_million)")
		return false, false
	case err != nil:
		s.failAs(w, r, "quota_admission_failed", 503, "quota_unavailable", "Quota state unavailable or base changed; provider was not called", err)
		return false, false
	}
	return applies, true
}

// acquireRealtimeLease takes one of the key's session slots: a lease in
// PostgreSQL shared by every replica, renewed while the session runs (an
// in-process test server without a store counts through storeLess).
// Over the limit the upgrade gets
// 429 realtime_session_limit; a database failure refuses it (503).
func (s *Server) acquireRealtimeLease(w http.ResponseWriter, r *http.Request, sessionID, keyID string, limit int) (func(), bool) {
	if s.store == nil {
		if s.realtimeState.storeLess == nil {
			s.fail(w, r, 503, "realtime_session_limit_unavailable", "Realtime session limit unavailable; provider was not called", errNoStorage)
			return nil, false
		}
		release, ok := s.realtimeState.storeLess.acquire(keyID, limit)
		if !ok {
			w.Header().Set("Retry-After", "5")
			problem(w, 429, "realtime_session_limit", "This key already holds its maximum number of realtime sessions")
			return nil, false
		}
		return release, true
	}
	ctx, cancel := s.admissionContext(r.Context())
	err := s.store.AcquireRealtimeLease(ctx, sessionID, keyID, s.breakers.instanceID, limit, s.realtimeState.lease())
	cancel()
	var exceeded *store.RealtimeSessionLimitExceeded
	switch {
	case errors.As(err, &exceeded):
		if exceeded.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(exceeded.RetryAfter))
		}
		problem(w, 429, "realtime_session_limit", "This key already holds its maximum number of realtime sessions")
		return nil, false
	case err != nil:
		s.failAs(w, r, "realtime_session_limit_failed", 503, "realtime_session_limit_unavailable", "Realtime session limit unavailable; provider was not called", err)
		return nil, false
	}
	return func() {
		// timeout-policy:fixed the lease release is capped short on purpose (realtimeLeaseWriteTimeout) so a slow database never stalls a session's close; the lease expires on its own
		ctx, cancel := context.WithTimeout(context.Background(), realtimeLeaseWriteTimeout)
		defer cancel()
		if err := s.store.ReleaseRealtimeLease(ctx, sessionID); err != nil {
			// The lease expires on its own once it is no longer renewed.
			s.log.WarnContext(r.Context(), "realtime_lease_release_failed", "realtime_session_id", sessionID, "error", err)
		}
	}, true
}
