package gateway

import (
	"bytes"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/corekit"
	"net/http"
	"strings"
)

// Provider-held state in multi-tenant mode. Every organization's
// stored responses, conversations, items and code-execution containers
// live in the same provider account, so a provider's own ID names them for
// any caller. The gateway accepts only IDs it signed for the caller's key
// or team; in multi-tenant mode it refuses a provider ID it cannot
// attribute, before the provider, with the setting that fixes it. Single
// tenant mode is unchanged.

// tenantProviderStateRefusal returns the code and message refusing body,
// or "" when nothing in it names unattributable provider state.
func (s *Server) tenantProviderStateRefusal(r *http.Request, capability string, body map[string]json.RawMessage) (string, string) {
	if !corekit.OrganizationAdminsEnabled(s.current(r)) {
		return "", ""
	}
	switch capability {
	case "responses":
		if responseFieldPresent(body["previous_response_id"]) && !s.responsesLifecycleEnabled(r) {
			return "provider_state_not_isolated", "previous_response_id names a response in the provider account every organization shares; turn on responses_lifecycle so the gateway signs response IDs per key"
		}
		if responseFieldPresent(body["conversation"]) && !s.conversationsEnabled(r) {
			return "provider_state_not_isolated", "conversation names a conversation in the provider account every organization shares; turn on conversations so the gateway signs conversation IDs per team"
		}
		if inputNamesItemReference(body["input"]) {
			return "provider_state_not_isolated", "an item reference (or a reasoning item without encrypted_content) names a stored item in the provider account every organization shares; continue with the key's own signed previous_response_id (responses_lifecycle), or send reasoning items with their encrypted_content (include reasoning.encrypted_content)"
		}
		if refs, _ := containerRefs(body); len(refs) > 0 && !s.containersEnabled(r) {
			return "provider_state_not_isolated", "a container ID names a code-interpreter container in the provider account every organization shares; turn on containers so the gateway binds containers to their team"
		}
		if responsesReadsProviderFile(body["input"]) {
			return "provider_state_not_isolated", "a file_id names a file in the provider account every organization shares; send the file's content inline instead"
		}
	case "chat":
		if chatReadsProviderFile(body["messages"]) {
			return "provider_state_not_isolated", "a file_id names a file in the provider account every organization shares; send the file's content inline instead"
		}
	case "messages":
		if messagesNamesContainer(body["container"]) {
			return "provider_state_not_isolated", "container names a code-execution container in the provider account every organization shares; omit its ID so the provider creates a new one"
		}
		if messagesReadsProviderFile(body["messages"]) {
			return "provider_state_not_isolated", "a file source or container_upload names a file in the provider account every organization shares; send the file's content inline instead"
		}
	case "generate_content":
		if geminiReadsProviderState(body) {
			return "provider_state_not_isolated", "cachedContent, a fileData fileUri or a file search tool names state in the provider project every organization shares; send the content in the request instead"
		}
	case "interactions":
		// Stored interactions are covered by the signed IDs; files, file
		// search stores and continuation tokens are the other references
		// into the shared project.
		if reason := interactionNamesProviderState(body); reason != "" {
			return "provider_state_not_isolated", reason
		}
	}
	return "", ""
}

// The provider reads a stored file only from the input positions below;
// file IDs elsewhere (output annotations, citations and tool results a
// client replays) are inert and stay accepted.

func objects(raw json.RawMessage) []map[string]json.RawMessage {
	var out []map[string]json.RawMessage
	_ = json.Unmarshal(raw, &out)
	return out
}

func stringField(m map[string]json.RawMessage, names ...string) string {
	for _, n := range names {
		var v string
		if json.Unmarshal(m[n], &v) == nil && v != "" {
			return v
		}
	}
	return ""
}

// responsesReadsProviderFile: an input_file or input_image part with a
// file_id, given as an item, in a message's content or in a tool call
// output's parts.
func responsesReadsProviderFile(input json.RawMessage) bool {
	for _, item := range objects(input) {
		parts := append([]map[string]json.RawMessage{item}, objects(item["content"])...)
		parts = append(parts, objects(item["output"])...)
		for _, part := range parts {
			kind := stringField(part, "type")
			if (kind == "input_file" || kind == "input_image") && stringField(part, "file_id") != "" {
				return true
			}
		}
	}
	return false
}

// messagesReadsProviderFile: a block whose source is a provider file, or a
// container_upload, in a message or inside a tool result's content (the
// only nesting Messages has today; a deeper one must be added here).
func messagesReadsProviderFile(messages json.RawMessage) bool {
	var blocks func(raw json.RawMessage, depth int) bool
	blocks = func(raw json.RawMessage, depth int) bool {
		if depth > 2 {
			return false
		}
		for _, b := range objects(raw) {
			if stringField(b, "type") == "container_upload" {
				return true
			}
			var source map[string]json.RawMessage
			if json.Unmarshal(b["source"], &source) == nil && stringField(source, "type") == "file" {
				return true
			}
			if stringField(b, "type") == "tool_result" && blocks(b["content"], depth+1) {
				return true
			}
		}
		return false
	}
	for _, m := range objects(messages) {
		if blocks(m["content"], 0) {
			return true
		}
	}
	return false
}

// chatReadsProviderFile: a Chat Completions file part with a file_id.
func chatReadsProviderFile(messages json.RawMessage) bool {
	for _, m := range objects(messages) {
		for _, part := range objects(m["content"]) {
			var file map[string]json.RawMessage
			if stringField(part, "type") == "file" && json.Unmarshal(part["file"], &file) == nil && stringField(file, "file_id") != "" {
				return true
			}
		}
	}
	return false
}

// geminiReadsProviderState: a cached context, or a part naming an uploaded
// file (fileData.fileUri).
func geminiReadsProviderState(body map[string]json.RawMessage) bool {
	if responseFieldPresent(body["cachedContent"]) || responseFieldPresent(body["cached_content"]) {
		return true
	}
	var parts []map[string]json.RawMessage
	for _, c := range objects(body["contents"]) {
		parts = append(parts, objects(c["parts"])...)
	}
	for _, name := range []string{"systemInstruction", "system_instruction"} {
		var system map[string]json.RawMessage
		if json.Unmarshal(body[name], &system) == nil {
			parts = append(parts, objects(system["parts"])...)
		}
	}
	// A multimodal function response carries parts of its own.
	for _, part := range parts {
		for _, name := range []string{"functionResponse", "function_response"} {
			var response map[string]json.RawMessage
			if json.Unmarshal(part[name], &response) == nil {
				parts = append(parts, objects(response["parts"])...)
			}
		}
	}
	// A file search store is state in the same shared project: a
	// tool that searches one, or names one, could read another
	// organization's documents.
	if raw := bytes.TrimSpace(body["tools"]); responseFieldPresent(raw) && raw[0] != '[' {
		// Not the documented list: not inspected, so refused.
		return true
	}
	for _, tool := range objects(body["tools"]) {
		for name, raw := range tool {
			lower := strings.ToLower(strings.ReplaceAll(name, "_", ""))
			if lower == "functiondeclarations" {
				// A function's description may mention a store by name
				// without the provider reading one.
				continue
			}
			if lower == "filesearch" || lower == "retrieval" || bytes.Contains(bytes.ToLower(raw), []byte("filesearchstores/")) {
				return true
			}
		}
	}
	for _, part := range parts {
		for _, name := range []string{"fileData", "file_data"} {
			var data map[string]json.RawMessage
			if json.Unmarshal(part[name], &data) == nil && stringField(data, "fileUri", "file_uri") != "" {
				return true
			}
		}
	}
	return false
}

// refuseTenantProviderState answers the refusal, when there is one.
func (s *Server) refuseTenantProviderState(w http.ResponseWriter, r *http.Request, capability string, body map[string]json.RawMessage) bool {
	code, message := s.tenantProviderStateRefusal(r, capability, body)
	if code == "" {
		return false
	}
	problem(w, 422, code, message)
	return true
}

// inputNamesItemReference reports an item reference in a Responses input:
// type item_reference, or an item that has an id but no type (the type of
// a reference is optional).
func inputNamesItemReference(raw json.RawMessage) bool {
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return false
	}
	for _, it := range items {
		var kind string
		_ = json.Unmarshal(it["type"], &kind)
		if kind == "item_reference" || kind == "" && responseFieldPresent(it["id"]) {
			return true
		}
		// A reasoning item without its encrypted content is loaded by ID
		// from the provider's store.
		if kind == "reasoning" && responseFieldPresent(it["id"]) && !responseFieldPresent(it["encrypted_content"]) {
			return true
		}
	}
	return false
}

// messagesNamesContainer reports a Messages container given by ID: a
// string, or an object with an id (an object with only skills asks for a
// new container).
func messagesNamesContainer(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if !responseFieldPresent(raw) {
		return false
	}
	if raw[0] == '"' {
		var id string
		return json.Unmarshal(raw, &id) == nil && id != ""
	}
	var obj struct {
		ID string `json:"id"`
	}
	return json.Unmarshal(raw, &obj) == nil && obj.ID != ""
}

// passthroughProviderStateRefusal applies the same rule to a passthrough
// action with an inspectable Responses or Messages usage profile: its
// body may not name provider state, and an action subpath (which
// addresses a stored object by its provider ID) or a body the gateway
// cannot read is refused in multi-tenant mode.
func (s *Server) passthroughProviderStateRefusal(r *http.Request, profile, suffix string, payload []byte) (string, string) {
	if !corekit.OrganizationAdminsEnabled(s.current(r)) || profile != "responses" && profile != "messages" && profile != "chat" && profile != "generate_content" {
		return "", ""
	}
	if suffix != "" {
		return "provider_state_not_isolated", "a passthrough subpath addresses a stored object by the provider's own ID in the account every organization shares; use the gateway's own routes for stored state"
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		return "", ""
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil || body == nil {
		return "provider_state_not_isolated", "this passthrough body cannot be inspected for provider-held state in multi-tenant mode; send uncompressed JSON"
	}
	if profile == "chat" {
		if chatReadsProviderFile(body["messages"]) {
			return "provider_state_not_isolated", "a file_id names a file in the provider account every organization shares; send the file's content inline instead"
		}
		return "", ""
	}
	if profile == "generate_content" {
		if geminiReadsProviderState(body) {
			return "provider_state_not_isolated", "cachedContent or a fileData fileUri names state in the provider project every organization shares; send the content in the request instead"
		}
		return "", ""
	}
	if profile == "responses" {
		if responsesReadsProviderFile(body["input"]) {
			return "provider_state_not_isolated", "a file_id names a file in the provider account every organization shares; send the file's content inline instead"
		}
		for _, field := range []string{"previous_response_id", "conversation"} {
			if responseFieldPresent(body[field]) {
				return "provider_state_not_isolated", field + " names state in the provider account every organization shares; use /v1/responses with responses_lifecycle (and conversations)"
			}
		}
		if inputNamesItemReference(body["input"]) {
			return "provider_state_not_isolated", "an item_reference input names a stored item in the provider account every organization shares; use /v1/responses with responses_lifecycle"
		}
		return "", ""
	}
	if messagesNamesContainer(body["container"]) {
		return "provider_state_not_isolated", "container names a code-execution container in the provider account every organization shares; omit its ID so the provider creates a new one"
	}
	if messagesReadsProviderFile(body["messages"]) {
		return "provider_state_not_isolated", "a file source or container_upload names a file in the provider account every organization shares; send the file's content inline instead"
	}
	return "", ""
}
