package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// A2A agent gateway. The gateway authenticates the caller with
// its key, checks the agent's teams, and calls the agent with the agent's
// credential. Cards are rewritten so every later call returns here, which
// keeps logging and access on the path.

const (
	a2aMaxBody = 4 << 20
	a2aAccept  = "application/json, text/event-stream"
)

// Methods forwarded as sent: A2A 0.3 names and v1.0 PascalCase names. The
// client speaks the version the card advertises, so translating would
// break v1.0 agents. Push notification configs are not proxied: they hand
// the agent a callback URL the gateway cannot vouch for.
// a2aCancelMethods stop a task the caller started; they take no slot of the
// key's concurrency caps (scope_admission.go).
var a2aCancelMethods = map[string]bool{"tasks/cancel": true, "CancelTask": true}

var a2aMethods = map[string]bool{
	"message/send": true, "message/stream": true, "tasks/get": true, "tasks/cancel": true,
	"tasks/resubscribe": true, "agent/getAuthenticatedExtendedCard": true,
	"SendMessage": true, "SendStreamingMessage": true, "GetTask": true, "ListTasks": true,
	"CancelTask": true, "SubscribeToTask": true, "GetExtendedAgentCard": true,
}

type agentCardEntry struct {
	at   time.Time
	card map[string]any
}

// agentCards caches upstream cards for agentCardTTL. Entries are keyed by
// everything that decides which card comes back (agentCardKey), so editing
// an agent's URL or credential never serves the card of its old endpoint.
type agentCards struct {
	mu      sync.Mutex
	entries map[string]agentCardEntry
}

const (
	agentCardTTL   = 5 * time.Minute
	agentCardLimit = 256
)

func agentCardKey(a *config.Agent) string {
	secret := ""
	if a.SecretEnv != "" {
		secret = config.Secret(a.SecretEnv)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{a.URL, agentCardURL(a), a.AuthHeader, a.SecretEnv, secret}, "\x00")))
	return a.ID + "\x00" + hex.EncodeToString(sum[:])
}

func (c *agentCards) get(key string) (map[string]any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Since(e.at) >= agentCardTTL {
		return nil, false
	}
	return e.card, true
}

// put prunes expired entries before evicting the oldest live one, instead of
// dropping every card at once when the map fills up.
func (c *agentCards) put(key string, card map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]agentCardEntry{}
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= agentCardLimit {
		oldest := ""
		for k, e := range c.entries {
			if time.Since(e.at) >= agentCardTTL {
				delete(c.entries, k)
			} else if oldest == "" || e.at.Before(c.entries[oldest].at) {
				oldest = k
			}
		}
		if len(c.entries) >= agentCardLimit {
			delete(c.entries, oldest)
		}
	}
	c.entries[key] = agentCardEntry{at: time.Now(), card: card}
}

// forget drops every cached card of one agent, whatever its configuration.
func (c *agentCards) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if strings.HasPrefix(k, id+"\x00") {
			delete(c.entries, k)
		}
	}
}

func (s *Server) registerA2A(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/agents", s.listAgentsKey)
	mux.HandleFunc("GET /a2a/{agent_id}/.well-known/agent-card.json", s.agentCard)
	mux.HandleFunc("GET /a2a/{agent_id}/.well-known/agent.json", s.agentCard)
	mux.HandleFunc("POST /a2a/{agent_id}", s.invokeAgent)
	mux.HandleFunc("POST /ag-ui/{agent_id}", s.runAGUIAgent)
	mux.HandleFunc("GET /api/admin/agents", s.listAgentsAdmin)
	mux.HandleFunc("POST /api/admin/agents/{agent_id}/test", s.testAgentAdmin)
	mux.HandleFunc("PUT /api/admin/agents/{agent_id}", s.upsertAgent)
	mux.HandleFunc("DELETE /api/admin/agents/{agent_id}", s.deleteAgent)
	mux.HandleFunc("POST /api/admin/agents/{agent_id}/kill_switch", s.agentKillSwitch)
}

func agentAllowed(k *config.Key, a *config.Agent) bool {
	// callerFor already required agents:invoke.
	return !a.Disabled && slices.Contains(a.Teams, k.Team)
}

// agentProtocolLabels names each protocol in messages.
var agentProtocolLabels = map[string]string{config.AgentProtocolA2A: "A2A", config.AgentProtocolAGUI: "AG-UI"}

// agentRegistryEnabled reports whether any agent protocol is on: the
// registry (admin routes, the key's agent list) serves them all.
func agentRegistryEnabled(c *config.Config) bool {
	for _, flag := range config.AgentProtocolFlags {
		if c.Features[flag] {
			return true
		}
	}
	return false
}

// agentFor authenticates the caller and finds an agent of the route's
// protocol it may call. An agent outside the caller's teams, or one that
// speaks another protocol, answers like a missing one.
func (s *Server) agentFor(w http.ResponseWriter, r *http.Request, protocol string) (*config.Key, *config.Agent, bool) {
	c := s.current(r)
	if !c.Features[config.AgentProtocolFlags[protocol]] {
		problem(w, 404, "feature_disabled", agentProtocolLabels[protocol]+" agents are disabled")
		return nil, nil, false
	}
	k := s.callerFor(w, r, "agents:invoke")
	if k == nil {
		return nil, nil, false
	}
	for i := range c.Agents {
		if a := &c.Agents[i]; a.ID == r.PathValue("agent_id") && a.EffectiveProtocol() == protocol && agentAllowed(k, a) {
			if u := usageFor(r); u != nil {
				u.operation, u.model = protocol, "agent:"+a.ID
			}
			return k, a, true
		}
	}
	// A refusal is a request of the key too. An A2A call defers its count
	// until its method is read (invokeAgent), so it is counted here; a
	// request already counted is not counted again.
	if !s.countRequest(w, r, k, false) {
		return nil, nil, false
	}
	problem(w, 404, "agent_not_found", "Agent not found")
	return nil, nil, false
}

// agentQuotaCall is the rate an agent's call reserves against: the
// agent's ID, its protocol and its endpoint's fingerprint.
func agentQuotaCall(a *config.Agent) quotaCall {
	return quotaCall{unit: config.QuotaUnitAgentCall, providerID: a.ID, model: "agent", variant: a.EffectiveProtocol(), connection: config.QuotaAgentConnection(*a)}
}

// agentRequest calls the agent with its credential. accept is the media
// types the caller can relay; version, when set, is the A2A-Version header.
func (s *Server) agentRequest(ctx context.Context, a *config.Agent, method, target string, body []byte, accept, version string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if version != "" {
		req.Header.Set("A2A-Version", version)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	corekit.PropagateTrace(ctx, req)
	if a.SecretEnv != "" {
		value := config.Secret(a.SecretEnv)
		if strings.EqualFold(a.AuthHeader, "Authorization") {
			value = "Bearer " + value
		}
		req.Header.Set(a.AuthHeader, value)
	}
	// The agent's credential must never follow a redirect elsewhere.
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client.Do(req)
}

func agentCardURL(a *config.Agent) string {
	if a.CardURL != "" {
		return a.CardURL
	}
	u, _ := url.Parse(a.URL)
	return u.Scheme + "://" + u.Host + "/.well-known/agent-card.json"
}

// fetchCard reads the agent's card, cached for five minutes per agent
// configuration.
func (s *Server) fetchCard(ctx context.Context, a *config.Agent) (map[string]any, error) {
	key := agentCardKey(a)
	if card, ok := s.agentCards.get(key); ok {
		return card, nil
	}
	// timeout-policy:outbound the remote agent's card is a short metadata read; no gateway setting governs it
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := s.agentRequest(ctx, a, http.MethodGet, agentCardURL(a), nil, a2aAccept, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var card map[string]any
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&card) != nil || card == nil {
		return nil, errAgentCard
	}
	s.agentCards.put(key, card)
	return card, nil
}

var errAgentCard = &agentError{"agent card unavailable"}

type agentError struct{ msg string }

func (e *agentError) Error() string { return e.msg }

// agentProtocolPaths is where the gateway serves each protocol's agents.
var agentProtocolPaths = map[string]string{config.AgentProtocolA2A: "/a2a/", config.AgentProtocolAGUI: "/ag-ui/"}

func gatewayAgentURL(r *http.Request, a *config.Agent) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host + agentProtocolPaths[a.EffectiveProtocol()] + a.ID
}

// agentCard returns the upstream card with every endpoint rewritten to
// the gateway; security schemes become the gateway key.
func (s *Server) agentCard(w http.ResponseWriter, r *http.Request) {
	_, a, ok := s.agentFor(w, r, config.AgentProtocolA2A)
	if !ok {
		return
	}
	card, err := s.fetchCard(r.Context(), a)
	if err != nil {
		s.fail(w, r, 502, "agent_unavailable", "The agent card could not be read", err)
		return
	}
	out := map[string]any{}
	for k, v := range card {
		out[k] = v
	}
	proxy := gatewayAgentURL(r, a)
	// Only JSON-RPC interfaces survive, each pointing here; gRPC and REST
	// would bypass the gateway.
	jsonrpcOnly := func(field, binding string) {
		list, ok := out[field].([]any)
		if !ok {
			return
		}
		rewritten := []any{}
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok || (m[binding] != nil && m[binding] != "JSONRPC") {
				continue
			}
			copyItem := map[string]any{}
			for k, v := range m {
				copyItem[k] = v
			}
			copyItem["url"] = proxy
			rewritten = append(rewritten, copyItem)
		}
		out[field] = rewritten
	}
	description := "AI gateway key with the agents:invoke scope"
	if _, v1 := out["supportedInterfaces"]; v1 {
		// A2A 1.0 cards follow the protobuf JSON shape.
		jsonrpcOnly("supportedInterfaces", "protocolBinding")
		out["securitySchemes"] = map[string]any{"gateway": map[string]any{"httpAuthSecurityScheme": map[string]any{"scheme": "Bearer", "description": description}}}
		delete(out, "securityRequirements")
	} else {
		out["url"], out["preferredTransport"] = proxy, "JSONRPC"
		jsonrpcOnly("additionalInterfaces", "transport")
		out["securitySchemes"] = map[string]any{"gateway": map[string]any{"type": "http", "scheme": "bearer", "description": description}}
		out["security"] = []any{map[string]any{"gateway": []any{}}}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteManagedJSON(w, 200, out)
}

func jsonRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (s *Server) invokeAgent(w http.ResponseWriter, r *http.Request) {
	// The request is counted once its method is read: a task
	// cancellation takes no concurrency slot.
	r = deferSlot(r)
	k, a, ok := s.agentFor(w, r, config.AgentProtocolA2A)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, a2aMaxBody+1))
	tooLarge := err != nil || len(raw) > a2aMaxBody
	var call map[string]json.RawMessage
	parsed := !tooLarge && json.Unmarshal(raw, &call) == nil
	var version, method string
	_ = json.Unmarshal(call["jsonrpc"], &version)
	_ = json.Unmarshal(call["method"], &method)
	// Every call counts in the key's limits, a malformed one included:
	// a slot of its concurrency caps, then one request in its RPM
	// counters. A task cancellation counts in RPM and takes no slot:
	// refused by a cap, it would leave the task it cancels running and
	// holding the slot that refused it. A body that names a member twice,
	// or in another spelling, takes its slot: the agent might read another
	// method than the one read here.
	if parsed && a2aCancelMethods[method] && !repeatsMember(raw) {
		if !s.countRequest(w, r, k, false) {
			return
		}
	} else if !s.countCaller(w, r, k, false) {
		return
	}
	if tooLarge {
		problem(w, 413, "request_too_large", "A2A requests are limited to 4 MiB")
		return
	}
	if !parsed {
		jsonRPCError(w, nil, -32700, "Parse error")
		return
	}
	if version != "2.0" {
		jsonRPCError(w, call["id"], -32600, "Invalid Request: jsonrpc must be 2.0")
		return
	}
	if !a2aMethods[method] {
		jsonRPCError(w, call["id"], -32601, "Method not found or not proxied")
		return
	}
	named := parseA2ACall(method, call["params"])
	if !s.a2aAdmit(r.Context(), w, r, k, a, call["id"], named) {
		return
	}
	// The agent's guardrails, before it is called (guardrail_agents.go).
	if raw, ok = s.a2aGuardCall(w, r, a, method, call, raw); !ok {
		return
	}
	var charge *callCharge
	if a2aMessageMethods[method] {
		// A message is the call an agent bills; reading, listing or
		// cancelling a task and reading the card are not priced.
		if charge, ok = s.reserveCall(w, r, func() quotaCall { return agentQuotaCall(a) }); !ok {
			return
		}
		defer s.settleCall(r, charge)
	}
	charge.send()
	resp, err := s.agentRequest(r.Context(), a, http.MethodPost, a.URL, raw, a2aAccept, r.Header.Get("A2A-Version"))
	if err != nil {
		s.log.WarnContext(r.Context(), "a2a_agent_failed", "agent", a.ID, "error", upstreamCause(err))
		jsonRPCError(w, call["id"], -32603, "Agent unavailable")
		return
	}
	defer resp.Body.Close()
	charge.answer(resp.StatusCode, false)
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		s.log.WarnContext(r.Context(), "a2a_agent_redirect_refused", "agent", a.ID, "upstream_status", resp.StatusCode, "error", "agent redirect refused by outbound policy")
		jsonRPCError(w, call["id"], -32603, "Agent redirected; refused")
		return
	}
	s.logRemoteResponse(r.Context(), "a2a_response_failed", "agent", a.ID, resp.StatusCode)
	contentType := resp.Header.Get("Content-Type")
	filtered := named.list && s.store != nil && corekit.OrganizationAdminsEnabled(s.current(r))
	if filtered && strings.HasPrefix(contentType, "text/event-stream") {
		s.a2aOwnershipFailed(r.Context(), w, call["id"], a.ID, 502, errors.New("ListTasks answered with a stream, which cannot be filtered by team"))
		return
	}
	if strings.HasPrefix(contentType, "text/event-stream") && !a2aStreamMethods[method] && s.current(r).Features["guardrails"] && len(s.outputGuardrails(r, agentGuardrailAlias(a.ID))) > 0 {
		// A stream answering a call that asked for one answer: the agent
		// ran, but an enforcing output guardrail cannot read its events.
		s.log.WarnContext(r.Context(), "guardrail_output_uninspectable", "request_id", requestIDOf(r), "agent", a.ID, "reason", "agent_stream")
		s.a2aGuardrailError(w, call["id"], 502, "guardrail_output_unavailable", "The agent answered with a stream, which output guardrails cannot inspect")
		return
	}
	if strings.HasPrefix(contentType, "text/event-stream") {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		// gateway:problem-logged a2a_response_failed owns finite upstream HTTP failure metadata
		w.WriteHeader(resp.StatusCode)
		// Only an answer to a message creates tasks and contexts to bind;
		// a resubscription names an already admitted one.
		var src io.Reader = resp.Body
		if a2aMessageMethods[method] {
			src = &a2aStreamBinder{s: s, ctx: r.Context(), k: k, a: a, src: bufio.NewReaderSize(resp.Body, 64<<10)}
		}
		// The agent accepted the message with its headers; a stream
		// that completed proves the call, one that broke does not.
		charge.answer(resp.StatusCode, s.relayStream(w, r, src, a.ID))
		return
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	charge.answer(resp.StatusCode, readErr == nil)
	body, ok = s.a2aJSONAnswer(r.Context(), r, k, a, named, body)
	if !ok {
		s.a2aOwnershipFailed(r.Context(), w, call["id"], a.ID, 502, errors.New("ListTasks answer could not be filtered by team"))
		return
	}
	// The agent's output guardrails, before the answer leaves.
	s.a2aGuardAnswer(w, r, a, method, call["id"], resp.StatusCode, body)
}

// listAgentsKey lists the agents the key may call, with gateway URLs.
// Agents of a protocol whose flag is off, or that the team's plan does not
// include, are left out.
func (s *Server) listAgentsKey(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !agentRegistryEnabled(c) {
		problem(w, 404, "feature_disabled", "Agents are disabled")
		return
	}
	k := s.callerFor(w, r, "agents:invoke")
	if k == nil {
		return
	}
	served := map[string]bool{}
	for protocol, flag := range config.AgentProtocolFlags {
		served[protocol] = c.Features[flag] && s.hasFeatureRight(r, k, flag)
	}
	if !served[config.AgentProtocolA2A] && !served[config.AgentProtocolAGUI] {
		problem(w, 403, "entitlement_forbidden", "Team and organization plans do not include this feature")
		return
	}
	data := []map[string]any{}
	for i := range c.Agents {
		if a := &c.Agents[i]; served[a.EffectiveProtocol()] && agentAllowed(k, a) {
			proxy := gatewayAgentURL(r, a)
			item := map[string]any{"id": a.ID, "object": "agent", "name": a.Name, "description": a.Description, "protocol": a.EffectiveProtocol(), "url": proxy}
			if a.EffectiveProtocol() == config.AgentProtocolA2A {
				item["card_url"] = proxy + "/.well-known/agent-card.json"
			}
			data = append(data, item)
		}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"object": "list", "data": data})
}

func (s *Server) listAgentsAdmin(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !agentRegistryEnabled(c) {
		problem(w, 404, "feature_disabled", "Agents are disabled")
		return
	}
	data := []map[string]any{}
	for _, a := range c.Agents {
		source, declared := a.Source, false
		if source == "" {
			source = "yaml"
		}
		for _, base := range s.base.Agents {
			declared = declared || base.ID == a.ID
		}
		// The env var name is configuration, shown so an editor can keep it;
		// the secret itself is never read back.
		data = append(data, map[string]any{"id": a.ID, "name": a.Name, "description": a.Description, "protocol": a.EffectiveProtocol(), "protocol_enabled": c.Features[config.AgentProtocolFlags[a.EffectiveProtocol()]], "url": sanitizedURL(a.URL), "card_url": sanitizedURL(a.CardURL), "url_redacted": urlHidesParts(a.URL) || urlHidesParts(a.CardURL), "auth_header": a.AuthHeader, "secret_env": a.SecretEnv, "teams": nonNilStrings(a.Teams), "disabled": a.Disabled, "source": source, "declared": declared, "credential_configured": a.SecretEnv != "" && config.Secret(a.SecretEnv) != ""})
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"version": s.version.Load(), "data": data})
}

// testAgentAdmin checks the connection now: an A2A agent's card is read,
// bypassing the cache; an AG-UI agent, which has no card, is probed.
func (s *Server) testAgentAdmin(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) {
		return
	}
	c := s.current(r)
	if !agentRegistryEnabled(c) {
		problem(w, 404, "feature_disabled", "Agents are disabled")
		return
	}
	for i := range c.Agents {
		if a := &c.Agents[i]; a.ID == r.PathValue("agent_id") {
			if a.EffectiveProtocol() == config.AgentProtocolAGUI {
				corekit.WriteManagedJSON(w, 200, s.probeAGUIAgent(r.Context(), a))
				return
			}
			s.agentCards.forget(a.ID)
			card, err := s.fetchCard(r.Context(), a)
			if err != nil {
				corekit.WriteManagedJSON(w, 200, map[string]any{"ok": false, "protocol": config.AgentProtocolA2A, "error": "agent card unavailable"})
				return
			}
			skills := []any{}
			if list, ok := card["skills"].([]any); ok {
				skills = list
			}
			corekit.WriteManagedJSON(w, 200, map[string]any{"ok": true, "protocol": config.AgentProtocolA2A, "name": card["name"], "version": card["version"], "protocol_version": card["protocolVersion"], "skills": skills})
			return
		}
	}
	problem(w, 404, "agent_not_found", "Agent not found")
}
