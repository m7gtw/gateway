package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Conversations API. A conversation lives at the provider that
// created it and its routes carry no model, the problem stored Responses
// already had, solved the same way: the client gets a signed ID
// naming the provider, the provider's ID and the owner, so no database is
// needed and any replica can route it.
//
// The owner is the team of the key, or the key itself when it has no team.
// A conversation is durable state that several workloads of a team continue
// (the Agents SDK session pattern), like files and vector stores; tying it
// to one key would strand the history when that service is replaced.

const (
	wrappedConversationPrefix = "conv_gw1."
	conversationMaxItems      = 20
)

type conversationRef struct {
	Provider string `json:"p"`
	Upstream string `json:"c"`
	Owner    string `json:"o"`
}

func conversationOwner(k *config.Key) string {
	if k.Team != "" {
		return "team:" + k.Team
	}
	return "key:" + k.ID
}

// conversationIDKey is derived from the response ID key under its own label,
// so a signature over one kind of ID never validates the other.
func (s *Server) conversationIDKey() []byte {
	return conversationKeyFromResponse(s.responseIDKey())
}

func (s *Server) wrapConversationID(ref conversationRef) string {
	return signedID(s.conversationIDKey(), wrappedConversationPrefix, ref)
}

func (s *Server) unwrapConversationID(id string) (conversationRef, bool) {
	keys := [][]byte{s.conversationIDKey()}
	if s.base.Features["session_key_rotation"] {
		keys = nil
		for _, key := range s.base.SessionVerificationKeys(time.Now()) {
			keys = append(keys, conversationKeyFromResponse(responseKeyFromSession(key)))
		}
	}
	for _, key := range keys {
		var ref conversationRef
		if len(key) > 0 && openSignedID(key, wrappedConversationPrefix, id, &ref) && ref.Provider != "" && ref.Upstream != "" {
			return ref, true
		}
	}
	return conversationRef{}, false
}

func (s *Server) conversationsEnabled(r *http.Request) bool {
	f := s.current(r).Features
	return f["openai_responses"] && f["conversations"]
}

// conversationAliases lists the aliases key k may use for Responses that
// reach provider: the ways a conversation stored there can reach a model.
// A model alias the key may use counts as its canonical model, whose
// guardrails are the ones that apply to it.
func conversationAliases(c *config.Config, k *config.Key, provider string) []string {
	var out []string
	for _, declared := range c.Models {
		m, ok := c.ServedModel(declared)
		if !ok || m.Disabled || m.AutoRoute != nil || !m.Supports("responses") || !allowed(k, declared.ID) {
			continue
		}
		name := declared.ID
		if canonical := c.CanonicalOf(declared); canonical != "" {
			name = canonical
		}
		for _, t := range m.Targets {
			if t.Provider == provider {
				if !slices.Contains(out, name) {
					out = append(out, name)
				}
				break
			}
		}
	}
	return out
}

func openAIProvider(c *config.Config, id string) *config.Provider {
	for i := range c.Providers {
		if c.Providers[i].ID == id && c.Providers[i].Protocol == "openai" {
			return &c.Providers[i]
		}
	}
	return nil
}

// statefulHome picks the provider for a new native object: the first
// OpenAI target of the alias the client names in model (a gateway field,
// never forwarded), or the only OpenAI provider among the Responses aliases
// the key may use. Several providers without model is ambiguous, not a
// guess.
// statefulHome is conversationHome for any provider-held object that serves
// Responses (conversations, containers): plural and singular name the
// object in the refusals.
func statefulHome(w http.ResponseWriter, c *config.Config, k *config.Key, alias, title, plural, singular string) *config.Provider {
	if alias != "" {
		if !allowed(k, alias) {
			// No request here: the callers record their own usage.
			modelForbidden(w, nil, k, alias)
			return nil
		}
		model, _ := c.ResolveModel(alias)
		if model == nil || model.Disabled {
			problem(w, 404, "model_not_found", "Unknown model")
			return nil
		}
		if model.AutoRoute != nil || !model.Supports("responses") {
			problem(w, 422, "capability_unsupported", title+" need a model alias with the responses capability")
			return nil
		}
		for _, t := range model.Targets {
			if p := openAIProvider(c, t.Provider); p != nil {
				return p
			}
		}
		problem(w, 422, "capability_unsupported", "No target of this alias is an OpenAI provider that stores "+plural)
		return nil
	}
	var found []string
	for _, declared := range c.Models {
		m, ok := c.ServedModel(declared)
		if !ok || m.Disabled || m.AutoRoute != nil || !m.Supports("responses") || !allowed(k, declared.ID) {
			continue
		}
		for _, t := range m.Targets {
			if openAIProvider(c, t.Provider) != nil && !slices.Contains(found, t.Provider) {
				found = append(found, t.Provider)
			}
		}
	}
	switch len(found) {
	case 0:
		problem(w, 422, "capability_unsupported", "No model this key may use stores "+plural)
		return nil
	case 1:
		return openAIProvider(c, found[0])
	}
	problem(w, 422, "model_required", "This key reaches several providers; name the model alias "+singular+" is for in model")
	return nil
}

// conversationTarget resolves the conversation of a Responses call (an ID
// string or {"id": ...}) to the provider holding it and swaps in the
// provider's ID. Only a gateway ID of the caller's owner, at a provider the
// alias targets, is usable.
func (s *Server) conversationTarget(body map[string]json.RawMessage, k *config.Key, model *config.Model) (string, bool) {
	var id string
	var object map[string]json.RawMessage
	if json.Unmarshal(body["conversation"], &id) != nil {
		if json.Unmarshal(body["conversation"], &object) != nil || object == nil || json.Unmarshal(object["id"], &id) != nil {
			return "", false
		}
	}
	ref, ok := s.unwrapConversationID(id)
	if !ok || ref.Owner != conversationOwner(k) {
		return "", false
	}
	for _, t := range model.Targets {
		if t.Provider != ref.Provider {
			continue
		}
		upstream, _ := json.Marshal(ref.Upstream)
		if object != nil {
			object["id"] = upstream
			body["conversation"], _ = json.Marshal(object)
		} else {
			body["conversation"] = upstream
		}
		return ref.Provider, true
	}
	return "", false
}

// itemIDPattern matches the provider's item IDs (msg_…, fc_…, rs_…); it
// keeps dot segments and separators out of the upstream path.
var itemIDPattern = lazyregexp.New(`^[A-Za-z0-9_-]{1,128}$`)

// conversationQuery forwards only the documented query parameters, checked
// here so a malformed page request never costs a provider call.
func conversationQuery(w http.ResponseWriter, values url.Values, allowedNames ...string) (string, bool) {
	for name, list := range values {
		if !slices.Contains(allowedNames, name) {
			problem(w, 400, "invalid_request", "Unsupported query parameter "+name)
			return "", false
		}
		if name == "include" || name == "include[]" {
			if len(list) > 16 {
				problem(w, 400, "invalid_request", "include accepts at most 16 values")
				return "", false
			}
			for _, v := range list {
				if v == "" || len(v) > 128 {
					problem(w, 400, "invalid_request", "include values must have 1-128 characters")
					return "", false
				}
			}
			continue
		}
		if len(list) != 1 {
			problem(w, 400, "invalid_request", name+" must appear once")
			return "", false
		}
		v := list[0]
		switch name {
		case "limit":
			if n, err := strconv.Atoi(v); err != nil || n < 1 || n > 100 {
				problem(w, 400, "invalid_request", "limit must be an integer from 1 to 100")
				return "", false
			}
		case "order":
			if v != "asc" && v != "desc" {
				problem(w, 400, "invalid_request", "order must be asc or desc")
				return "", false
			}
		case "after":
			if !itemIDPattern.MatchString(v) {
				problem(w, 400, "invalid_request", "after must be an item ID")
				return "", false
			}
		}
	}
	if len(values) == 0 {
		return "", true
	}
	return "?" + values.Encode(), true
}

// conversationItems validates an items array (1-20 objects, or 0-20 on
// create) and runs the input guardrails of every alias that can later send
// these items to a model; callers pass at least one, so a global guardrail
// (no model list) always applies. It writes the problem and returns false
// on refusal.
func (s *Server) conversationItems(w http.ResponseWriter, r *http.Request, body map[string]json.RawMessage, aliases []string, required bool) bool {
	raw, present := body["items"]
	if !present && !required {
		return true
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil || slices.ContainsFunc(items, func(item map[string]json.RawMessage) bool { return item == nil }) || len(items) > conversationMaxItems || (required && len(items) == 0) {
		problem(w, 400, "invalid_request", "items must be an array of 1-20 item objects")
		return false
	}
	scan := map[string]json.RawMessage{"input": raw}
	if !s.applyGuardrailsTo(w, r, aliases, "responses", scan) {
		return false
	}
	body["items"] = scan["input"]
	return true
}

// conversationCaller gates every conversation route on the flag and the
// Responses scope, since conversations only exist to feed Responses.
func (s *Server) conversationCaller(w http.ResponseWriter, r *http.Request) *config.Key {
	if !s.conversationsEnabled(r) {
		problem(w, 404, "feature_disabled", "Conversations are disabled")
		return nil
	}
	k := s.callerFor(w, r, "route:responses")
	if k != nil {
		if u := usageFor(r); u != nil {
			u.operation = "conversations"
		}
	}
	return k
}

// readConversationBody reads a JSON object body; unknown fields go to the
// provider as sent, which owns the rest of the contract.
func readConversationBody(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, bool) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		problem(w, 415, "unsupported_media_type", "application/json required")
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		problem(w, 413, "request_too_large", "Request exceeds 8 MiB")
		return nil, false
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || body == nil {
		problem(w, 400, "invalid_request", "JSON object required")
		return nil, false
	}
	return body, true
}

// relayConversation sends the call to the provider and copies its answer,
// wrapping conversation IDs in conversation objects.
func (s *Server) relayConversation(w http.ResponseWriter, r *http.Request, provider *config.Provider, owner, method, path string, body map[string]json.RawMessage) {
	if err := s.providerNetworkCheck(r.Context(), provider); err != nil {
		// gateway:problem-policy a pinned connection transport refuses before any conversation call
		writeUpstreamProblem(w, r.Context(), err)
		return
	}
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	if u := usageFor(r); u != nil {
		u.provider = provider.ID
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.current(r).Network.TotalTimeout())
	defer cancel()
	// The provider call gets its own span and attempt log, like inference
	// attempts, so a conversation operation is traceable end to end.
	parent := telemetry.FromContext(ctx)
	attempt := parent.Child()
	started := time.Now()
	upstream, err := s.forwardMethod(telemetry.ContextWithSpan(ctx, attempt), method, provider, path, "application/json", payload)
	if providerNotSent(err) {
		// gateway:problem-policy a known-unsent resource call emits no provider attempt
		writeUpstreamProblem(w, ctx, err)
		return
	}
	status := upstreamErrorStatus(ctx, err)
	if upstream != nil {
		status = upstream.StatusCode
	}
	s.tracer.Record(telemetry.Span{Context: attempt, Name: method + " provider.conversations", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: parent.RequestID, Provider: provider.ID})
	spanAttempt(ctx, attempt, started, status, err, provider.ID, "", "", "", "conversations", method, false, false)
	s.log.LogAttrs(r.Context(), slog.LevelInfo, "upstream_attempt", slog.String("request_id", parent.RequestID), slog.String("correlation_id", parent.RequestID), slog.String("trace_id", parent.TraceID), slog.String("span_id", attempt.SpanID), slog.String("parent_span_id", parent.SpanID), slog.String("provider", provider.ID), slog.String("capability", "conversations"), slog.Int("status", status), slog.Int64("duration_ms", time.Since(started).Milliseconds()))
	if err != nil {
		s.upstreamFailed(w, r, ctx, provider.ID, err)
		return
	}
	defer upstream.Body.Close()
	s.wrapResponseBody(upstream, idRewrite{provider: provider.ID, conversationOwner: owner})
	w.Header().Set("Content-Type", upstream.Header.Get("Content-Type"))
	w.Header().Set("X-Gateway-Provider", provider.ID)
	// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
	w.WriteHeader(upstream.StatusCode)
	s.relayStream(w, r, upstream.Body, provider.ID)
}

func (s *Server) createConversation(w http.ResponseWriter, r *http.Request) {
	k := s.conversationCaller(w, r)
	if k == nil {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Creating a conversation takes no query parameters")
		return
	}
	body, ok := readConversationBody(w, r)
	if !ok {
		return
	}
	var alias string
	if responseFieldPresent(body["model"]) && (json.Unmarshal(body["model"], &alias) != nil || alias == "") {
		problem(w, 400, "invalid_model", "model must be a model alias")
		return
	}
	delete(body, "model")
	c := s.current(r)
	provider := s.conditionalStatefulHome(w, r, k, alias, "Conversations", "conversations", "the conversation")
	if provider == nil {
		return
	}
	if alias != "" {
		model, _ := c.ResolveModel(alias)
		alias = servedName(r, alias, model)
	}
	if u := usageFor(r); u != nil && alias != "" {
		u.model = alias
	}
	aliases := conversationAliases(c, k, provider.ID)
	if alias != "" && !slices.Contains(aliases, alias) {
		aliases = append(aliases, alias)
	}
	if !s.conversationItems(w, r, body, aliases, false) {
		return
	}
	s.relayConversation(w, r, provider, conversationOwner(k), http.MethodPost, "/conversations", body)
}

// conversationRoute serves the operations on an existing conversation. Each
// resolves the signed ID, checks it belongs to the caller's owner and goes
// to the provider holding the conversation.
func (s *Server) conversationRoute(method, suffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		k := s.conversationCaller(w, r)
		if k == nil {
			return
		}
		owner := conversationOwner(k)
		ref, ok := s.unwrapConversationID(r.PathValue("id"))
		// Another team's conversation is reported as missing, not
		// forbidden, so IDs cannot be probed.
		if !ok || ref.Owner != owner {
			problem(w, 404, "conversation_not_found", "Unknown conversation ID")
			return
		}
		c := s.current(r)
		provider := openAIProvider(c, ref.Provider)
		if provider == nil {
			problem(w, 404, "conversation_not_found", "The provider of this conversation is no longer configured")
			return
		}
		path := "/conversations/" + url.PathEscape(ref.Upstream)
		var queryNames []string
		switch suffix {
		case "/items":
			path += "/items"
			queryNames = []string{"include", "include[]"}
			if method == http.MethodGet {
				queryNames = append(queryNames, "after", "limit", "order")
			}
		case "/items/{item_id}":
			item := r.PathValue("item_id")
			if !itemIDPattern.MatchString(item) {
				problem(w, 404, "item_not_found", "Unknown conversation item ID")
				return
			}
			path += "/items/" + item
			if method == http.MethodGet {
				queryNames = []string{"include", "include[]"}
			}
		}
		query, ok := conversationQuery(w, r.URL.Query(), queryNames...)
		if !ok {
			return
		}
		var body map[string]json.RawMessage
		if method == http.MethodPost {
			if body, ok = readConversationBody(w, r); !ok {
				return
			}
			if suffix == "/items" {
				// New items reach a model on the next turn, so they pass the
				// input guardrails now; a key with no alias left at this
				// provider cannot add any.
				aliases := conversationAliases(c, k, provider.ID)
				if len(aliases) == 0 {
					problem(w, 403, "model_forbidden", "No model this key may use reaches the provider of this conversation")
					return
				}
				if !s.conversationItems(w, r, body, aliases, true) {
					return
				}
			} else if _, ok := body["metadata"]; !ok {
				problem(w, 400, "invalid_request", "metadata is required to update a conversation")
				return
			}
		}
		s.relayConversation(w, r, provider, owner, method, path+query, body)
	}
}

func (s *Server) conversationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/conversations", s.createConversation)
	mux.HandleFunc("GET /v1/conversations/{id}", s.conversationRoute(http.MethodGet, ""))
	mux.HandleFunc("POST /v1/conversations/{id}", s.conversationRoute(http.MethodPost, ""))
	mux.HandleFunc("DELETE /v1/conversations/{id}", s.conversationRoute(http.MethodDelete, ""))
	mux.HandleFunc("GET /v1/conversations/{id}/items", s.conversationRoute(http.MethodGet, "/items"))
	mux.HandleFunc("POST /v1/conversations/{id}/items", s.conversationRoute(http.MethodPost, "/items"))
	mux.HandleFunc("GET /v1/conversations/{id}/items/{item_id}", s.conversationRoute(http.MethodGet, "/items/{item_id}"))
	mux.HandleFunc("DELETE /v1/conversations/{id}/items/{item_id}", s.conversationRoute(http.MethodDelete, "/items/{item_id}"))
}
