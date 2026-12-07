package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The Gemini Interactions API (gemini_interactions): the provider's
// current generation interface, served natively at POST /v1beta/interactions
// and /v1/interactions (https://aistudio.google.com/docs/interactions-overview,
// https://aistudio.google.com/api-reference/interactions-api). The body
// passes through with the alias replaced by the target model; no other
// protocol has an equivalent, so an interactions alias has Gemini API
// targets only (config validation).
//
// An interaction is stored at the provider by default (store: true), in the
// project every key shares, and its ID alone retrieves, cancels, deletes or
// continues it. The gateway therefore never hands out the provider's ID: it
// signs it to the key that created it, exactly like a stored response
// (responses_lifecycle.go), and accepts only its own signed IDs back. With
// one tenant a raw previous_interaction_id still passes, as the provider
// account is then the caller's own.
//
// Shapes and counters below were read from real answers on 2026-11-25
// (gemini-3.5-flash-lite): usage has total_input_tokens, total_output_tokens,
// total_thought_tokens, total_cached_tokens, total_tool_use_tokens,
// total_tokens and input_tokens_by_modality [{modality, tokens}]; a stream
// ends with interaction.completed carrying the same usage, then "done".

const wrappedInteractionPrefix = "int_gw1."

// interactionRef is what a signed interaction ID carries.
type interactionRef struct {
	Provider string `json:"p"`
	Upstream string `json:"r"`
	Key      string `json:"k"`
}

func (s *Server) wrapInteractionID(provider, upstream, key string) string {
	return signedID(s.responseIDKey(), wrappedInteractionPrefix, interactionRef{Provider: provider, Upstream: upstream, Key: key})
}

// unwrapInteractionID returns the reference only for a well-formed,
// correctly signed ID, under the current or a still-valid previous key.
func (s *Server) unwrapInteractionID(id string) (interactionRef, bool) {
	keys := [][]byte{s.responseIDKey()}
	if s.base.Features["session_key_rotation"] {
		keys = nil
		for _, key := range s.base.SessionVerificationKeys(time.Now()) {
			keys = append(keys, responseKeyFromSession(key))
		}
	}
	for _, key := range keys {
		var ref interactionRef
		if len(key) > 0 && openSignedID(key, wrappedInteractionPrefix, id, &ref) && ref.Provider != "" && ref.Upstream != "" {
			return ref, true
		}
	}
	return interactionRef{}, false
}

// interactionProblems explains each refusal of validInteraction.
var interactionProblems = map[string]string{
	"invalid_interaction":       "Interactions need a model, an input (a string or a list) and, when present, boolean stream and store",
	"member_spelling":           "Interactions members are snake_case (previous_interaction_id, generation_config); send them as the API reference spells them",
	"background_unsupported":    "A background interaction is stored at the provider until it is read: send it without store false, and not streamed",
	"webhook_unsupported":       "webhook_config is not served: the provider would post the result, with its own interaction ID, to a URL the gateway neither verifies nor routes per tenant; poll the interaction instead",
	"agents_disabled":           "Agent interactions and remote environments run provider-side tools and code outside the gateway's controls; they need the gemini_interactions_agents flag",
	"stateless_fallback_needed": "This alias has several targets: send store false, or use an alias with one target, so a stored interaction has one home",
}

// validInteraction names why an Interactions request is refused before any
// call, or returns "".
func validInteraction(body map[string]json.RawMessage, targets int) string {
	if !interactionSnakeCase(body) {
		return "member_spelling"
	}
	for _, name := range []string{"stream", "store", "background"} {
		if raw, ok := body[name]; ok && responseFieldPresent(raw) {
			var flag bool
			if json.Unmarshal(raw, &flag) != nil {
				return "invalid_interaction"
			}
		}
	}
	if !responseFieldPresent(body["input"]) {
		return "invalid_interaction"
	}
	if first := bytes.TrimSpace(body["input"])[0]; first != '"' && first != '[' {
		return "invalid_interaction"
	}
	// A background interaction is read later by its ID, so it must be
	// stored; a stream is its own delivery.
	if jsonTrue(body["background"]) && (jsonFalse(body["store"]) || jsonTrue(body["stream"])) {
		return "background_unsupported"
	}
	// The provider would deliver a webhook straight to the caller's URL,
	// around the gateway: nothing here could verify it, attribute it to a
	// tenant or keep the provider's ID out of it.
	if responseFieldPresent(body["webhook_config"]) {
		return "webhook_unsupported"
	}
	// A stored interaction lives at one provider: on a multi-target alias a
	// fallback could store the turn where its continuation is not looked for.
	if targets > 1 && !jsonFalse(body["store"]) && !responseFieldPresent(body["previous_interaction_id"]) {
		return "stateless_fallback_needed"
	}
	return ""
}

// interactionSnakeCase says no top-level member is spelled in lowerCamel.
// The API's members are snake_case; a twin (previousInteractionId) would
// pass every check made by name and could still be read by the provider,
// so none is forwarded.
func interactionSnakeCase(body map[string]json.RawMessage) bool {
	for name := range body {
		if strings.ToLower(name) != name {
			return false
		}
	}
	return true
}

// interactionRunsRemotely says the request asks the provider to run an
// agent or a remote environment.
func interactionRunsRemotely(body map[string]json.RawMessage) bool {
	for _, name := range []string{"agent", "agent_config", "environment", "environment_id"} {
		if responseFieldPresent(body[name]) {
			return true
		}
	}
	return false
}

// interactionStateless says the request neither stores nor continues an
// interaction, so it may be retried and fall back like any stateless call.
func interactionStateless(body map[string]json.RawMessage) bool {
	return jsonFalse(body["store"]) && !responseFieldPresent(body["previous_interaction_id"])
}

// interactionContinuation resolves previous_interaction_id on a create
// call. A signed ID must belong to this key and to a provider among the
// alias's targets; the body then carries the provider's own ID and the call
// is pinned there. found says the request continues an interaction; ok is
// false when it may not. A raw ID passes untouched only when rawAllowed.
func (s *Server) interactionContinuation(body map[string]json.RawMessage, keyID string, model *config.Model, rawAllowed bool) (provider string, found, ok bool) {
	if !responseFieldPresent(body["previous_interaction_id"]) {
		return "", false, true
	}
	var id string
	if json.Unmarshal(body["previous_interaction_id"], &id) != nil || id == "" {
		return "", true, false
	}
	if !strings.HasPrefix(id, wrappedInteractionPrefix) {
		return "", true, rawAllowed
	}
	ref, signed := s.unwrapInteractionID(id)
	if !signed || ref.Key != keyID {
		return "", true, false
	}
	for _, target := range model.Targets {
		if target.Provider == ref.Provider {
			body["previous_interaction_id"], _ = json.Marshal(ref.Upstream)
			return ref.Provider, true, true
		}
	}
	return "", true, false
}

// rewriteInteractionObject replaces the provider's interaction IDs in a
// JSON answer or one stream event with IDs signed for key: the id and
// previous_interaction_id of an interaction (top level, or inside an
// event's interaction member) and the interaction_id of a status event.
// Every other member keeps its bytes.
func (s *Server) rewriteInteractionObject(data []byte, provider, key string) []byte {
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || object == nil {
		return data
	}
	changed := false
	sign := func(target map[string]json.RawMessage, names ...string) {
		for _, name := range names {
			var id string
			if json.Unmarshal(target[name], &id) != nil || id == "" || strings.HasPrefix(id, wrappedInteractionPrefix) {
				continue
			}
			// Without a signing key (rotation on, no key loaded) the
			// provider's ID is withheld, never passed on: it would work
			// for any caller of the shared project.
			target[name] = json.RawMessage("null")
			if signed := s.wrapInteractionID(provider, id, key); signed != "" {
				target[name], _ = json.Marshal(signed)
			}
			changed = true
		}
	}
	var kind string
	_ = json.Unmarshal(object["object"], &kind)
	if kind == "interaction" || object["event_type"] == nil {
		// Anything that is not a stream event is an interaction (or an
		// answer about one): its id is never the provider's.
		sign(object, "id", "previous_interaction_id")
	}
	sign(object, "interaction_id")
	var inner map[string]json.RawMessage
	if json.Unmarshal(object["interaction"], &inner) == nil && inner != nil {
		before := changed
		changed = false
		sign(inner, "id", "previous_interaction_id")
		if changed {
			object["interaction"], _ = json.Marshal(inner)
		}
		changed = changed || before
	}
	if !changed {
		return data
	}
	out, err := json.Marshal(object)
	if err != nil {
		return data
	}
	return out
}

// wrapInteractionBody rewrites the IDs of a JSON answer or, line by line,
// of an SSE stream.
func (s *Server) wrapInteractionBody(resp *http.Response, provider, key string) {
	if resp == nil || resp.StatusCode >= 300 {
		return
	}
	if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		reader, writer := io.Pipe()
		src := resp.Body
		translateInBackground(src, writer, "interactions_rewrite", func() error {
			scanner, buffer := newLineScanner(src, 16<<20)
			defer buffer.release()
			var err error
			for scanner.Scan() {
				line := scanner.Bytes()
				// SSE allows "data:" with or without the space.
				if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
					if data = bytes.TrimLeft(data, " "); len(data) > 0 && data[0] == '{' {
						if !json.Valid(data) {
							// An event cut mid-way cannot be rewritten and
							// may hold the provider's ID: it is withheld.
							continue
						}
						line = append([]byte("data: "), s.rewriteInteractionObject(data, provider, key)...)
					}
				}
				if _, err = writer.Write(append(line, '\n')); err != nil {
					break
				}
			}
			if err == nil {
				err = scanner.Err()
			}
			return err
		})
		resp.Body = reader
		resp.ContentLength = -1
		resp.Header.Del("Content-Length")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	resp.Body.Close()
	var object map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &object) != nil || object == nil {
		// An answer the rewrite cannot read (not a JSON object, or cut at
		// the limit) may hold the provider's ID: it is withheld, never
		// relayed as it came.
		out := []byte(`{"error":{"code":"invalid_provider_response","message":"The provider's answer could not be read"}}`)
		resp.StatusCode = http.StatusBadGateway
		resp.Header.Set("Content-Type", "application/json")
		resp.Body = io.NopCloser(bytes.NewReader(out))
		resp.ContentLength = int64(len(out))
		resp.Header.Del("Content-Length")
		return
	}
	out := s.rewriteInteractionObject(raw, provider, key)
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header.Del("Content-Length")
}

// interactionRoutes serves a stored interaction by its signed ID: read,
// cancel and delete, on both API versions the provider documents.
func (s *Server) interactionRoutes(mux *http.ServeMux) {
	handle := func(method, suffix string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if query, err := url.ParseQuery(r.URL.RawQuery); err != nil || query.Has("key") {
				problem(w, 400, "invalid_request", "Send the gateway key in the x-goog-api-key or Authorization header, not in the URL")
				return
			}
			r = withDialectKey(r, "X-Goog-Api-Key")
			if !s.inferenceEnabled(w, r, "interactions") {
				return
			}
			// A cancellation counts in RPM and takes no concurrency slot:
			// a background interaction streaming to the key may hold the
			// key's only one.
			if suffix == "/cancel" {
				r = deferSlot(r)
			}
			k := s.callerFor(w, r, "route:interactions")
			if k == nil || suffix == "/cancel" && !s.countRequest(w, r, k, false) {
				return
			}
			ref, ok := s.unwrapInteractionID(r.PathValue("id"))
			// Another key's interaction is reported as missing, not
			// forbidden, so IDs cannot be probed.
			if !ok || ref.Key != k.ID {
				problem(w, 404, "interaction_not_found", "Unknown interaction ID")
				return
			}
			var provider *config.Provider
			for i := range s.current(r).Providers {
				if p := &s.current(r).Providers[i]; p.ID == ref.Provider && p.Protocol == "gemini" && !p.VertexGemini() {
					provider = p
				}
			}
			if provider == nil {
				problem(w, 404, "interaction_not_found", "The provider of this interaction is no longer configured")
				return
			}
			// A background interaction whose reservation is still open is
			// settled from what the provider shows; deleting it first
			// would leave the reservation without proof (as for a stored
			// response).
			background, backgroundStore, pending, lookupErr := s.backgroundPending(r, k, provider, ref.Upstream)
			if lookupErr != nil && method == http.MethodDelete {
				s.fail(w, r, 503, "background_state_unavailable", "Background interaction state unavailable; the interaction was not deleted", lookupErr)
				return
			}
			if pending && method == http.MethodDelete {
				problem(w, 409, "background_interaction_pending", "The background interaction is still open under its budget reservation; cancel it or wait until it ends before deleting it")
				return
			}
			path := "/interactions/" + url.PathEscape(ref.Upstream) + suffix
			if r.URL.RawQuery != "" {
				path += "?" + r.URL.RawQuery
			}
			var payload []byte
			if method == http.MethodPost {
				payload = []byte("{}")
			}
			if u := usageFor(r); u != nil {
				// A read of stored state: no tokens are generated or billed.
				u.operation, u.provider = "interactions", provider.ID
				u.storedResponseCall = true
			}
			ctx, cancel := context.WithTimeout(r.Context(), s.current(r).Network.TotalTimeout())
			defer cancel()
			upstream, err := s.forwardMethod(ctx, method, provider, path, "application/json", payload)
			if err != nil {
				s.upstreamFailed(w, r, ctx, provider.ID, err)
				return
			}
			defer upstream.Body.Close()
			if pending && method != http.MethodDelete {
				// Read from the provider's own answer, before the rewrite.
				s.observeBackgroundLifecycle(r, upstream, background, backgroundStore)
			}
			s.wrapInteractionBody(upstream, provider.ID, k.ID)
			w.Header().Set("Content-Type", upstream.Header.Get("Content-Type"))
			w.Header().Set("X-Gateway-Provider", provider.ID)
			// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
			w.WriteHeader(upstream.StatusCode)
			s.relayStream(w, r, upstream.Body, provider.ID)
		}
	}
	for _, version := range []string{"/v1beta", "/v1"} {
		mux.HandleFunc("GET "+version+"/interactions/{id}", handle(http.MethodGet, ""))
		mux.HandleFunc("DELETE "+version+"/interactions/{id}", handle(http.MethodDelete, ""))
		mux.HandleFunc("POST "+version+"/interactions/{id}/cancel", handle(http.MethodPost, "/cancel"))
	}
}

// interactionBlocks calls visit for every content block of an Interactions
// input: the list itself, and the content or result lists of its steps
// (a user_input step, a function_result).
func interactionBlocks(raw json.RawMessage, depth int, visit func(block map[string]json.RawMessage) bool) (json.RawMessage, bool) {
	var list []json.RawMessage
	if depth > 3 || json.Unmarshal(raw, &list) != nil {
		return raw, false
	}
	changed := false
	for i, item := range list {
		var block map[string]json.RawMessage
		if json.Unmarshal(item, &block) != nil || block == nil {
			continue
		}
		touched := visit(block)
		for _, member := range []string{"content", "result"} {
			if inner, did := interactionBlocks(block[member], depth+1, visit); did {
				block[member], touched = inner, true
			}
		}
		if touched {
			list[i], _ = json.Marshal(block)
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	out, _ := json.Marshal(list)
	return out, true
}

// interactionNamesProviderState names what in an Interactions request
// points into the provider project every organization shares, or returns
// "": a Files API file anywhere in the input (a uri on the API's host, or a
// files/<id> resource name, in any member and at any depth, since the
// request shapes are many and a missed one is a leak), a file search store
// a tool names, or a continuation token, which resumes stored state the
// gateway did not sign.
func interactionNamesProviderState(body map[string]json.RawMessage) string {
	if responseFieldPresent(body["continuation_token"]) {
		return "continuation_token resumes state in the provider project every organization shares"
	}
	if responseFieldPresent(body["environment_id"]) || responseFieldPresent(body["environment"]) {
		return "a remote environment is state in the provider project every organization shares"
	}
	var names func(value any, depth int) bool
	names = func(value any, depth int) bool {
		if depth > 64 {
			// Deeper than any documented shape: not inspected, so refused.
			return true
		}
		switch v := value.(type) {
		case string:
			lower := strings.ToLower(v)
			return strings.Contains(lower, "generativelanguage.googleapis.com") || strings.HasPrefix(lower, "files/") || strings.HasPrefix(lower, "filesearchstores/")
		case []any:
			for _, item := range v {
				if names(item, depth+1) {
					return true
				}
			}
		case map[string]any:
			for key, item := range v {
				// Only references are read: the text of a turn or the
				// description of a function may mention the host without
				// naming a file. A block is a reference by its other
				// members, which are all read.
				if key == "text" || key == "description" {
					continue
				}
				if names(item, depth+1) {
					return true
				}
			}
		}
		return false
	}
	var input, tools any
	if json.Unmarshal(body["input"], &input) != nil {
		return "the input could not be inspected for provider-held state"
	}
	if _, isText := input.(string); !isText && names(input, 0) {
		return "a Files API uri names a file in the provider project every organization shares; send the content inline in data instead"
	}
	// An agent's configuration may name stores and files of its own.
	if responseFieldPresent(body["agent_config"]) {
		var settings any
		if json.Unmarshal(body["agent_config"], &settings) != nil || names(settings, 0) {
			return "agent_config names state in the provider project every organization shares"
		}
	}
	if responseFieldPresent(body["tools"]) {
		list, isList := []any(nil), false
		if json.Unmarshal(body["tools"], &tools) == nil {
			list, isList = tools.([]any)
		}
		if !isList {
			// Not the documented shape: not inspected, so refused.
			return "the tools could not be inspected for provider-held state"
		}
		for _, item := range list {
			tool, _ := item.(map[string]any)
			if kind, _ := tool["type"].(string); tool == nil || kind == "file_search" || names(item, 0) {
				return "a file search tool reads a store in the provider project every organization shares"
			}
		}
	}
	return ""
}

// withInteractionFileDefaults gives the document, image and video blocks of
// an Interactions input the alias's default slice and resolution where they
// name none (gemini_file_defaults), in this API's own spelling, and counts
// the blocks it changed. body is copied, never modified.
func withInteractionFileDefaults(body map[string]json.RawMessage, d *config.FileDefaults) (out map[string]json.RawMessage, applied, untyped int) {
	if d == nil {
		return body, 0, 0
	}
	input, changed := interactionBlocks(body["input"], 0, func(block map[string]json.RawMessage) bool {
		kind := stringField(block, "type")
		if kind != "document" && kind != "image" && kind != "video" {
			return false
		}
		touched := false
		if stringField(block, "mime_type") == "" {
			// The default slice cannot be chosen for it.
			untyped++
		}
		file := fileKind(stringField(block, "mime_type"))
		// A text document has no resolution; an image or a video block is
		// one whatever type it declares.
		if d.Resolution != "" && !responseFieldPresent(block["resolution"]) && (kind != "document" || file == "document" || file == "spreadsheet") {
			block["resolution"], _ = json.Marshal(d.Resolution)
			touched = true
		}
		if kind == "document" && !responseFieldPresent(block["processing"]) {
			processing := map[string]any{"type": "static"}
			switch {
			case file == "document" && d.Document():
				options := map[string]any{}
				if d.StartPage != 0 {
					options["start_page"] = d.StartPage
				}
				if d.EndPage != 0 {
					options["end_page"] = d.EndPage
				}
				if len(d.DocumentLayers) > 0 {
					options["content_layers"] = d.DocumentLayers
				}
				processing["page_options"] = options
			case file == "spreadsheet" && d.Spreadsheet():
				options := map[string]any{}
				if d.SheetIndex != 0 {
					options["sheet_index"] = d.SheetIndex
				}
				if d.VisibleCells != "" {
					options["visible_cells"] = d.VisibleCells
				}
				if len(d.SpreadsheetLayers) > 0 {
					options["content_layers"] = d.SpreadsheetLayers
				}
				processing["spreadsheet_options"] = options
			}
			if len(processing) > 1 {
				block["processing"], _ = json.Marshal(processing)
				touched = true
			}
		}
		if touched {
			applied++
		}
		return touched
	})
	if !changed {
		return body, 0, untyped
	}
	out = make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		out[k] = v
	}
	out["input"] = input
	return out, applied, untyped
}

// interactionModalities reads a *_tokens_by_modality list. A modality
// listed twice or unknown proves nothing.
func interactionModalities(value any) (geminiModalityCounts, bool, bool) {
	if value == nil {
		return nil, false, true
	}
	list, ok := value.([]any)
	if !ok || len(list) > 8 {
		return nil, false, false
	}
	out := geminiModalityCounts{}
	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok || !quotaKeys(entry, "modality", "tokens") {
			return nil, false, false
		}
		name, _ := entry["modality"].(string)
		modality := strings.ToUpper(name)
		switch modality {
		case "TEXT", "IMAGE", "AUDIO", "VIDEO", "DOCUMENT":
		default:
			return nil, false, false
		}
		tokens, ok := quotaCount(entry["tokens"])
		if _, seen := out[modality]; !ok || seen {
			return nil, false, false
		}
		out[modality] = tokens
	}
	return out, true, true
}

// interactionUsageTokens reads an interaction's usage with the rules of
// geminiUsageTokens: thoughts bill as output, cache reads are part of the
// input, each modality other than text is a media category priced apart
// (or left unknown), and tool-use or grounding counters have no per-token
// text price. images says the request's images are billed as input.
func interactionUsageTokens(value any, images bool) (config.QuotaTokens, bool) {
	var t config.QuotaTokens
	usage, ok := value.(map[string]any)
	if !ok || !quotaKeys(usage, "total_tokens", "total_input_tokens", "initial_input_tokens", "input_tokens_by_modality", "total_cached_tokens", "cached_tokens_by_modality",
		"total_output_tokens", "output_tokens_by_modality", "total_tool_use_tokens", "tool_use_tokens_by_modality", "total_thought_tokens", "grounding_tool_count") {
		return t, false
	}
	for _, field := range []string{"total_tool_use_tokens", "tool_use_tokens_by_modality", "grounding_tool_count"} {
		if nonzeroValuationDetail(usage[field]) {
			return t, false
		}
	}
	count := func(field string) (int64, bool, bool) {
		raw, exists := usage[field]
		if !exists {
			return 0, false, true
		}
		n, ok := quotaCount(raw)
		return n, true, ok
	}
	input, inputReported, ok1 := count("total_input_tokens")
	output, outputReported, ok2 := count("total_output_tokens")
	thoughts, _, ok3 := count("total_thought_tokens")
	cached, _, ok4 := count("total_cached_tokens")
	total, totalReported, ok5 := count("total_tokens")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !inputReported || !outputReported && !totalReported {
		return t, false
	}
	if totalReported && total != input+output+thoughts || cached > input {
		return t, false
	}
	inputDetails, _, ok := interactionModalities(usage["input_tokens_by_modality"])
	if !ok {
		return t, false
	}
	outputDetails, _, ok := interactionModalities(usage["output_tokens_by_modality"])
	if !ok {
		return t, false
	}
	cacheDetails, cacheListed, ok := interactionModalities(usage["cached_tokens_by_modality"])
	if !ok {
		return t, false
	}
	if _, ok := inputDetails.text(input); !ok {
		return t, false
	}
	if _, ok := outputDetails.text(output); !ok {
		return t, false
	}
	inputImages := inputDetails["IMAGE"]
	if images {
		inputImages = 0
	}
	media := inputImages > 0 || inputDetails["AUDIO"] > 0 || inputDetails["VIDEO"] > 0
	switch {
	case inputDetails["DOCUMENT"] > 0 || outputDetails["DOCUMENT"] > 0 || outputDetails["VIDEO"] > 0:
		// No per-token price of their own here.
		return t, false
	case cacheListed && (cacheDetails["AUDIO"] > 0 || cacheDetails["VIDEO"] > 0 || cacheDetails["DOCUMENT"] > 0 || !images && cacheDetails["IMAGE"] > 0):
		// A cached media token has no cache price of its own here.
		return t, false
	case cached > 0 && media && (!cacheListed || cacheDetails.sum() != cached):
		// Beside media in the input, which modality was cached is not proven.
		return t, false
	}
	t.Input, t.CacheRead, t.Output = input, cached, output+thoughts
	t.Media = config.QuotaMediaTokens{InputAudio: inputDetails["AUDIO"], InputImage: inputImages, InputVideo: inputDetails["VIDEO"], OutputImage: outputDetails["IMAGE"], OutputAudio: outputDetails["AUDIO"]}
	return t, t.Valid()
}

// interactionTier is the tier an interaction reports in service_tier, in
// the gateway's names; ok is false for a name Gemini does not document.
func interactionTier(value any) (tier string, present, ok bool) {
	if value == nil {
		return "", false, true
	}
	name, isString := value.(string)
	tier, known := geminiServiceTiers[strings.ToLower(name)]
	return tier, true, isString && known
}

// interactionHostedTools says the request declares a tool the provider
// runs and bills per use (search, code execution, URL context, computer
// use, MCP, file search): only function tools are input text.
func interactionHostedTools(tools any) bool {
	list, ok := tools.([]any)
	if !ok {
		return tools != nil
	}
	for _, item := range list {
		tool, _ := item.(map[string]any)
		if tool == nil || tool["type"] != "function" {
			return true
		}
	}
	return false
}

// valuationInteractionProfile is valuationRequestProfile for an
// Interactions request: what would make its usage unpriceable is named
// before the call, and the media its input carries is recorded so the
// answer's usage must account for it. The input text itself needs no walk:
// the answer's usage counts every input token.
func valuationInteractionProfile(payload []byte, images bool) (string, geminiMedia) {
	m := geminiMedia{imagesAsInput: images}
	var body map[string]any
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if decoder.Decode(&body) != nil || body == nil {
		return "non_json_request", m
	}
	if interactionHostedTools(body["tools"]) || body["background"] == true {
		return "non_text_or_stateful_profile", geminiMedia{}
	}
	// An agent or a remote environment runs tools the usage does not price.
	for _, name := range []string{"agent", "agent_config", "environment", "environment_id"} {
		if body[name] != nil {
			return "non_text_or_stateful_profile", geminiMedia{}
		}
	}
	if generation, _ := body["generation_config"].(map[string]any); generation != nil {
		for _, field := range []string{"video_config", "structured_speech_config", "image_config", "speech_config"} {
			if generation[field] != nil {
				return "non_text_modality", geminiMedia{}
			}
		}
	}
	if modalities, exists := body["response_modalities"]; exists && modalities != nil {
		list, ok := modalities.([]any)
		if !ok {
			return "non_text_modality", geminiMedia{}
		}
		for _, item := range list {
			switch name, _ := item.(string); strings.ToLower(name) {
			case "text":
			case "image":
				m.imageOut = true
			case "audio":
				m.audioOut = true
			default:
				return "non_text_modality", geminiMedia{}
			}
		}
	}
	undeclared := false
	var walk func(value any, depth int)
	walk = func(value any, depth int) {
		list, ok := value.([]any)
		if !ok || depth > 3 {
			return
		}
		for _, item := range list {
			block, _ := item.(map[string]any)
			if block == nil {
				continue
			}
			switch kind, _ := block["type"].(string); kind {
			case "audio":
				m.audioIn = true
			case "video":
				m.videoIn = true
			case "image", "document":
				m.files = m.files || kind == "document"
				mime, _ := block["mime_type"].(string)
				modality := "IMAGE"
				if kind == "document" {
					modality = interactionDocumentModality(block, mime)
				}
				switch {
				case modality == "":
					undeclared = true
				case modality == "IMAGE" && images:
					m.fileImages = true
				case modality == "IMAGE":
					m.imageIn = true
				}
			}
			walk(block["content"], depth+1)
			walk(block["result"], depth+1)
		}
	}
	walk(body["input"], 0)
	if undeclared {
		return "non_text_or_stateful_profile", geminiMedia{}
	}
	return "", m
}

// interactionDocumentModality is how a document block bills: IMAGE for
// page images or a spreadsheet's visual layer, TEXT otherwise, "" for a
// type the provider does not document as a document.
func interactionDocumentModality(block map[string]any, mime string) string {
	layers := func(member string) (list []string) {
		processing, _ := block["processing"].(map[string]any)
		options, _ := processing[member].(map[string]any)
		raw, _ := options["content_layers"].([]any)
		for _, item := range raw {
			name, _ := item.(string)
			list = append(list, strings.ToLower(name))
		}
		return list
	}
	contains := func(list []string, want string) bool {
		for _, v := range list {
			if v == want {
				return true
			}
		}
		return false
	}
	switch fileKind(mime) {
	case "document":
		if list := layers("page_options"); len(list) > 0 && !contains(list, "page_image") {
			return "TEXT"
		}
		return "IMAGE"
	case "spreadsheet":
		if contains(layers("spreadsheet_options"), "visual") {
			return "IMAGE"
		}
		return "TEXT"
	case "text":
		return "TEXT"
	}
	return ""
}

// consumeInteractions follows an Interactions stream to its end: the
// terminal event is interaction.completed, whose interaction carries the
// final usage. Any other closing status proves no complete answer.
func (o *streamUsageObserver) consumeInteractions(envelope map[string]json.RawMessage) {
	var kind string
	_ = json.Unmarshal(envelope["event_type"], &kind)
	if kind != "interaction.completed" {
		if o.terminal {
			o.invalidate("invalid")
		}
		return
	}
	var interaction struct {
		Status      string          `json:"status"`
		Usage       json.RawMessage `json:"usage"`
		ServiceTier any             `json:"service_tier"`
	}
	// At the output limit the terminal event's status is incomplete, with
	// the usage of what was generated (measured on 2026-11-25).
	// requires_action ends a turn in a function call for the client to run.
	if o.terminal || json.Unmarshal(envelope["interaction"], &interaction) != nil || interaction.Status != "completed" && interaction.Status != "incomplete" && interaction.Status != "requires_action" {
		o.invalidate("invalid")
		return
	}
	if tier, present, ok := interactionTier(interaction.ServiceTier); present {
		if !ok {
			o.tierClash = true
		} else {
			o.noteTier(tier)
		}
	}
	input, output, err := streamUsageFields(interaction.Usage, "total_input_tokens", "total_output_tokens")
	if err != nil {
		o.invalidate("invalid")
		return
	}
	var details struct {
		Cached   *int64 `json:"total_cached_tokens"`
		Thoughts *int64 `json:"total_thought_tokens"`
	}
	if json.Unmarshal(interaction.Usage, &details) == nil {
		o.cached, o.reasoningTokens = nonNegative(details.Cached), nonNegative(details.Thoughts)
	}
	o.input, o.output = input, output
	o.terminal = true
	o.termination = kind
}

// guardedInteraction prepares an Interactions request for the alias's
// output guardrails and reports whether any applies. An enforcing one
// masks or blocks the answer, which only holds when the original exists
// nowhere else: a stored interaction keeps it at the provider, readable by
// its ID, a continuation builds on stored answers, and a background one is
// read later, after this request ended. Those are refused, and an
// interaction that does not say so is sent with store false. Monitors only
// observe, so they change nothing.
func (s *Server) guardedInteraction(w http.ResponseWriter, r *http.Request, alias string, body map[string]json.RawMessage) (map[string]json.RawMessage, bool, bool) {
	rails := s.answerGuardrails(r, alias)
	if len(rails) == 0 {
		return body, false, true
	}
	if !enforcingGuardrails(rails) {
		return body, true, true
	}
	reason, detail := "", ""
	switch {
	case jsonTrue(body["background"]):
		reason, detail = "background", "a background interaction is read later and is not inspected; send background false"
	case responseFieldPresent(body["previous_interaction_id"]):
		reason, detail = "continuation", "a continued interaction builds on answers stored at the provider; send the history in input instead"
	case jsonTrue(body["store"]):
		reason, detail = "stored", "a stored interaction keeps the original answer readable by its ID; send store false"
	}
	if reason != "" {
		id := ""
		for _, g := range rails {
			if !g.Monitor() {
				id = g.ID
				break
			}
		}
		s.log.InfoContext(r.Context(), "guardrail_output_uninspectable", "request_id", requestIDOf(r), "guardrail_id", id, "reason", reason)
		problem(w, 400, "guardrail_output_unsupported", "Guardrail "+id+" checks answers: "+detail)
		return body, true, false
	}
	out := make(map[string]json.RawMessage, len(body)+1)
	for k, v := range body {
		out[k] = v
	}
	out["store"] = json.RawMessage("false")
	return out, true, true
}

// heldAnswer keeps what the output guardrails wrote (the checked answer, a
// refusal, or an error) until it is delivered in the shape the client
// asked for.
type heldAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newHeldAnswer() *heldAnswer { return &heldAnswer{header: http.Header{}, status: http.StatusOK} }

func (h *heldAnswer) Header() http.Header         { return h.header }
func (h *heldAnswer) WriteHeader(status int)      { h.status = status }
func (h *heldAnswer) Write(p []byte) (int, error) { return h.body.Write(p) }

// deliverInteractionStream sends a checked interaction as the events of an
// Interactions stream: created, in progress, each step with its content in
// one delta, completed with the usage, then done. The text arrives at once
// instead of token by token, because all of it was checked first. Anything
// that is not a finished interaction (a guardrail error) goes out as it is.
func (h *heldAnswer) deliverInteractionStream(w http.ResponseWriter) {
	var doc map[string]json.RawMessage
	var steps []map[string]json.RawMessage
	if h.status != http.StatusOK || json.Unmarshal(h.body.Bytes(), &doc) != nil || doc == nil || stringField(doc, "object") != "interaction" || doc["steps"] != nil && json.Unmarshal(doc["steps"], &steps) != nil {
		for name, values := range h.header {
			w.Header()[name] = values
		}
		// gateway:problem-logged writeGuardedAnswer logged the failure it wrote into the held answer; this relays its status
		w.WriteHeader(h.status)
		_, _ = w.Write(h.body.Bytes())
		return
	}
	for name, values := range h.header {
		if name != "Content-Length" && name != "Content-Type" {
			w.Header()[name] = values
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	event := func(kind string, payload map[string]any) {
		payload["event_type"] = kind
		encoded, _ := json.Marshal(payload)
		_, _ = w.Write([]byte("event: " + kind + "\ndata: " + string(encoded) + "\n\n"))
	}
	head := map[string]json.RawMessage{}
	for _, name := range []string{"id", "object", "model"} {
		if v, ok := doc[name]; ok {
			head[name] = v
		}
	}
	event("interaction.created", map[string]any{"interaction": head})
	event("interaction.status_update", map[string]any{"status": "in_progress"})
	for i, step := range steps {
		kind := stringField(step, "type")
		var parts []map[string]json.RawMessage
		switch {
		case kind == "thought" && len(step) <= 2 && stringField(step, "signature") != "":
			// As the provider streams it: the signature in a delta.
			event("step.start", map[string]any{"index": i, "step": map[string]string{"type": kind}})
			event("step.delta", map[string]any{"index": i, "delta": map[string]any{"type": "thought_signature", "signature": stringField(step, "signature")}})
			event("step.stop", map[string]any{"index": i})
			continue
		case kind == "function_call" && step["arguments"] != nil:
			// The call opens with empty arguments, which arrive as text.
			start := maps.Clone(step)
			start["arguments"] = json.RawMessage("{}")
			event("step.start", map[string]any{"index": i, "step": start})
			event("step.delta", map[string]any{"index": i, "delta": map[string]any{"type": "arguments_delta", "arguments": string(step["arguments"])}})
			event("step.stop", map[string]any{"index": i})
			continue
		case kind != "model_output" || json.Unmarshal(step["content"], &parts) != nil:
			// Anything else travels whole in its start event.
			event("step.start", map[string]any{"index": i, "step": step})
			event("step.stop", map[string]any{"index": i})
			continue
		}
		event("step.start", map[string]any{"index": i, "step": map[string]string{"type": kind}})
		for _, part := range parts {
			event("step.delta", map[string]any{"index": i, "delta": part})
		}
		event("step.stop", map[string]any{"index": i})
	}
	final := map[string]json.RawMessage{}
	for name, value := range doc {
		if name != "steps" {
			final[name] = value
		}
	}
	event("interaction.completed", map[string]any{"interaction": final})
	_, _ = w.Write([]byte("event: done\ndata: [DONE]\n\n"))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}
