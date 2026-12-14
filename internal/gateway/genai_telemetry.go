package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// GenAI semantic telemetry. The gateway maps each model call to the
// OpenTelemetry GenAI semantic conventions: the provider-attempt span is the
// CLIENT inference span (operation, provider, provider model, server, error)
// and the request's SERVER span carries the outcome the client received
// (requested model, provider-reported response model/ID, finish reasons and
// token usage, conversation). Usage is on the server span only, so a backend
// that sums gen_ai.usage.* over a trace counts each request once, however
// many attempts it made. No prompt, answer, tool argument or tool result is
// read into telemetry.

// genAIResponse is what an answer reported about itself.
type genAIResponse struct {
	model, id string
	reasons   []string
}

// note records the reasons of one answer, bounded and well-formed.
func (g *genAIResponse) noteReason(reason string) {
	if reason == "" || len(g.reasons) >= 16 || !telemetry.SafeFinishReason(reason) {
		return
	}
	g.reasons = append(g.reasons, reason)
}

func (g *genAIResponse) noteIdentity(id, model string) {
	if id != "" && telemetry.SafeGenAIIdentifier(id) {
		g.id = id
	}
	if model != "" && telemetry.SafeGenAIIdentifier(model) {
		g.model = model
	}
}

// observeBody reads the identity and finish reasons of a buffered answer in
// the shapes the gateway relays: Chat Completions, Responses, Messages and
// Gemini generateContent. Only those members are decoded.
func (g *genAIResponse) observeBody(body []byte) {
	var answer struct {
		ID           string `json:"id"`
		Model        string `json:"model"`
		ResponseID   string `json:"responseId"`
		ModelVersion string `json:"modelVersion"`
		Object       string `json:"object"`
		Status       string `json:"status"`
		StopReason   string `json:"stop_reason"`
		Incomplete   *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return
	}
	g.noteIdentity(answer.ID, answer.Model)
	if answer.ResponseID != "" || answer.ModelVersion != "" {
		g.noteIdentity(answer.ResponseID, answer.ModelVersion)
	}
	g.reasons = g.reasons[:0]
	for _, c := range answer.Choices {
		g.noteReason(c.FinishReason)
	}
	for _, c := range answer.Candidates {
		g.noteReason(c.FinishReason)
	}
	g.noteReason(answer.StopReason)
	if answer.Object == "response" {
		g.noteReason(responsesFinishReason(answer.Status, answer.Incomplete))
	}
}

// responsesFinishReason maps a Responses API terminal status to a finish
// reason: completed is stop, incomplete names its reason, failed is error.
func responsesFinishReason(status string, incomplete *struct {
	Reason string `json:"reason"`
}) string {
	switch status {
	case "completed":
		return "stop"
	case "incomplete":
		if incomplete != nil && incomplete.Reason != "" {
			return incomplete.Reason
		}
		return "incomplete"
	case "failed":
		return "error"
	}
	return ""
}

// observeStreamEventFull reads one decoded stream event of the given
// profile with the full decode; observeStreamEvent tries the byte reading
// of observeStreamEventFast first.
func (g *genAIResponse) observeStreamEventFull(profile, kind string, envelope map[string]json.RawMessage) {
	str := func(raw json.RawMessage) string {
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return ""
		}
		return v
	}
	switch profile {
	case "chat":
		g.noteIdentity(str(envelope["id"]), str(envelope["model"]))
		var choices []struct {
			Index        int    `json:"index"`
			FinishReason string `json:"finish_reason"`
		}
		if json.Unmarshal(envelope["choices"], &choices) == nil {
			for _, c := range choices {
				g.noteReason(c.FinishReason)
			}
		}
	case "responses":
		if kind == "response.completed" || kind == "response.incomplete" || kind == "response.failed" {
			var response struct {
				ID         string `json:"id"`
				Model      string `json:"model"`
				Status     string `json:"status"`
				Incomplete *struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
			}
			if json.Unmarshal(envelope["response"], &response) == nil {
				g.noteIdentity(response.ID, response.Model)
				g.reasons = g.reasons[:0]
				g.noteReason(responsesFinishReason(response.Status, response.Incomplete))
			}
		}
	case "messages":
		switch kind {
		case "message_start":
			var message struct {
				ID    string `json:"id"`
				Model string `json:"model"`
			}
			if json.Unmarshal(envelope["message"], &message) == nil {
				g.noteIdentity(message.ID, message.Model)
			}
		case "message_delta":
			var delta struct {
				StopReason string `json:"stop_reason"`
			}
			if json.Unmarshal(envelope["delta"], &delta) == nil {
				g.noteReason(delta.StopReason)
			}
		}
	case "generate_content":
		g.noteIdentity(str(envelope["responseId"]), str(envelope["modelVersion"]))
		var candidates []struct {
			FinishReason string `json:"finishReason"`
		}
		if json.Unmarshal(envelope["candidates"], &candidates) == nil {
			for _, c := range candidates {
				g.noteReason(c.FinishReason)
			}
		}
	}
}

// genAIProviderName is the well-known gen_ai.provider.name of a connection:
// its preset first, then its protocol and endpoint. A protocol without a
// well-known value keeps its own name, as the convention allows.
func genAIProviderName(p *config.Provider) string {
	if p == nil {
		return ""
	}
	switch preset := p.Preset; {
	case strings.HasPrefix(preset, "azure_openai"):
		return "azure.ai.openai"
	case strings.HasPrefix(preset, "azure_ai_foundry"):
		return "azure.ai.inference"
	case strings.HasPrefix(preset, "vertex_"):
		return "gcp.vertex_ai"
	case strings.HasPrefix(preset, "bedrock"):
		return "aws.bedrock"
	case preset == "ollama":
		return "ollama"
	}
	switch p.Protocol {
	case "openai":
		if u, err := url.Parse(p.BaseURL); err == nil && strings.HasSuffix(strings.ToLower(u.Hostname()), ".openai.azure.com") {
			return "azure.ai.openai"
		}
		return "openai"
	case "gemini":
		if p.VertexGemini() {
			return "gcp.vertex_ai"
		}
		return "gcp.gemini"
	case "bedrock":
		return "aws.bedrock"
	case "anthropic", "cohere":
		return p.Protocol
	}
	return p.Protocol
}

// providerServer is the host and port of a connection's base URL; the
// path, query and any user information are never exported.
func providerServer(p *config.Provider) (string, int) {
	if p == nil {
		return "", 0
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Hostname() == "" {
		return "", 0
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 {
		switch u.Scheme {
		case "https":
			port = 443
		case "http":
			port = 80
		}
	}
	return strings.ToLower(u.Hostname()), port
}

// genAIOperation maps a gateway capability to gen_ai.operation.name. A
// capability without a well-known value keeps its own name.
func genAIOperation(capability string) string {
	switch capability {
	case "chat", "messages", "responses":
		return "chat"
	case "completions":
		return "text_completion"
	case "embeddings":
		return "embeddings"
	case "generate_content", "interactions":
		// Both are Gemini's multimodal generation call.
		return "generate_content"
	}
	return capability
}

// wellKnownOperation reports whether a span named for the convention fits.
func wellKnownOperation(op string) bool {
	switch op {
	case "chat", "text_completion", "embeddings", "generate_content":
		return true
	}
	return false
}

// genAIErrorType is error.type of a failed call: the HTTP status the
// provider answered, or the class of a failure before any answer.
func genAIErrorType(ctx context.Context, status int, err error) string {
	if err == nil {
		if status >= 400 {
			return strconv.Itoa(status)
		}
		return ""
	}
	var netErr net.Error
	switch {
	case clientCanceled(ctx):
		return "cancelled"
	case timeoutKindOf(ctx, err) != "" || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	}
	return "transport_error"
}

// genAIConsumed reports whether anything reads a request's GenAI answer
// attributes (identity, finish reasons): the trace exporter (server span),
// the request events writer (gen_ai block) or, with agent_sessions, the
// session step. Both writers are attached at startup only; the flag is read
// from the request's configuration snapshot, which is also what the root
// handler hands the session step.
func (s *Server) genAIConsumed(c *config.Config) bool {
	return s.tracer != nil || s.requestEvents != nil || c != nil && c.Features["agent_sessions"]
}

// attemptGenAIConsumed reports whether an attempt's CLIENT span attributes
// have a reader: the attempt span (a trace exporter) or the request event,
// whose gen_ai block takes the latest attempt's provider and server from
// them.
func (s *Server) attemptGenAIConsumed() bool {
	return s.tracer != nil || s.requestEvents != nil
}

// attemptGenAI builds the CLIENT span attributes of one provider attempt.
func attemptGenAI(r *http.Request, p *config.Provider, providerID, providerModel, alias, capability string, status int, err error) *telemetry.GenAI {
	host, port := providerServer(p)
	g := &telemetry.GenAI{Operation: genAIOperation(capability), ProviderName: genAIProviderName(p), RequestModel: providerModel, ServerAddress: host, ServerPort: port, ProviderID: providerID, ModelAlias: alias, ErrorType: genAIErrorType(r.Context(), status, err)}
	if u := usageFor(r); u != nil {
		g.ConversationID = u.sessionID
		g.Stream = u.stream
		g.Params = u.genParams
		u.genaiProvider, u.serverAddress, u.serverPort = g.ProviderName, host, port
	}
	return g
}

// requestEventGenAI is the request event's semantic-convention block,
// added within schema version 1. Null is unknown or not applicable.
type requestEventGenAI struct {
	OperationName *string  `json:"operation_name"`
	ProviderName  *string  `json:"provider_name"`
	RequestModel  *string  `json:"request_model"`
	ResponseModel *string  `json:"response_model"`
	ResponseID    *string  `json:"response_id"`
	FinishReasons []string `json:"finish_reasons"`
	ServerAddress *string  `json:"server_address"`
	ServerPort    *int     `json:"server_port"`
	ErrorType     *string  `json:"error_type"`
}

// genAIEvent projects the request's model call for the request event: the
// operation and the latest provider attempt, with the same response rules
// as the server span.
func (s *Server) genAIEvent(c *config.Config, u *usageState, status int) requestEventGenAI {
	out := requestEventGenAI{FinishReasons: []string{}}
	g := s.serverGenAI(c, u, status, nil)
	if g == nil {
		return out
	}
	out.OperationName = optionalString(g.Operation)
	if u.sends > 0 {
		out.ProviderName = optionalString(u.genaiProvider)
		out.RequestModel = optionalString(u.sentModel)
		out.ServerAddress = optionalString(u.serverAddress)
		if u.serverAddress != "" && u.serverPort > 0 {
			port := u.serverPort
			out.ServerPort = &port
		}
	}
	if telemetry.SafeGenAIIdentifier(g.ResponseModel) {
		out.ResponseModel = optionalString(g.ResponseModel)
	}
	if telemetry.SafeGenAIIdentifier(g.ResponseID) {
		out.ResponseID = optionalString(g.ResponseID)
	}
	for _, reason := range g.FinishReasons {
		if len(out.FinishReasons) < 16 && telemetry.SafeFinishReason(reason) {
			out.FinishReasons = append(out.FinishReasons, reason)
		}
	}
	out.ErrorType = optionalString(g.ErrorType)
	return out
}

// attemptSpanName is the convention's "{operation} {model}" for a
// well-known operation, else the gateway's own provider span name.
func attemptSpanName(fallback string, g *telemetry.GenAI) string {
	if g != nil && wellKnownOperation(g.Operation) && telemetry.SafeGenAIIdentifier(g.RequestModel) {
		return g.Operation + " " + g.RequestModel
	}
	return fallback
}

// serverGenAI builds the SERVER span attributes of an inference request:
// what the client asked for and what it received. Response identity is
// left out for an answer the gateway translated or served from its cache,
// since that body names the alias, not what a provider reported.
func (s *Server) serverGenAI(c *config.Config, u *usageState, status int, firstChunk *float64) *telemetry.GenAI {
	// Only a request that named a model or reached a provider is a model
	// call; files, batches, MCP listings and the like are not.
	// Token counting generates nothing; a stored-response read, delete or
	// cancel (responses_lifecycle) is not an inference either.
	if u == nil || u.operation == "" || u.model == "" && u.provider == "" || nonModelOperations[u.operation] || strings.HasSuffix(u.operation, "_token_count") || u.storedResponseCall {
		return nil
	}
	requested := u.requestedModel
	if requested == "" {
		requested = u.model
	}
	g := &telemetry.GenAI{Operation: genAIOperation(u.operation), RequestModel: requested, ConversationID: u.sessionID, Stream: u.stream,
		InputTokens: u.inputTokens, OutputTokens: u.outputTokens, CacheReadTokens: u.cachedInput, CacheWriteTokens: u.cacheWriteTokens, ReasoningTokens: u.reasoningTokens}
	if u.stream && status < 400 && !u.fallbackServed {
		g.TimeToFirstChunk = firstChunk
	}
	// A cache hit called no provider: no provider or response identity.
	if p := configuredProvider(c, u.provider); p != nil && u.cacheKind == "" {
		g.ProviderName = genAIProviderName(p)
	}
	g.ProviderID = u.provider
	if u.cacheKind == "" {
		g.FinishReasons = append([]string(nil), u.genai.reasons...)
		if !u.answerTranslated && !u.ingressTranslated {
			g.ResponseModel, g.ResponseID = u.genai.model, u.genai.id
		}
	}
	if status >= 400 {
		g.ErrorType = strconv.Itoa(status)
	} else if u.streamCut == "provider" {
		// The answer started and the provider cut it: the status is
		// the 200 already sent, the call still failed.
		g.ErrorType = streamInterruptedCode
	}
	g.AgentID, g.TurnID, g.ParentConversationID = u.agentID, u.turnID, u.parentSessionID
	return g
}

// nonModelOperations reach a provider but are not model calls: their
// spans and request events carry no GenAI attributes.
var nonModelOperations = map[string]bool{"containers": true, "conversations": true, "fine_tuning": true, "vector_stores": true, "mcp_tools_call": true, "mcp_tools_list": true, "mcp_resources_list": true, "mcp_resources_read": true}

func mcpOperationName(op string) bool {
	return op == "mcp_tools_call" || op == "mcp_tools_list" || op == "mcp_resources_list" || op == "mcp_resources_read"
}

// mcpOperation is the request log operation of an MCP execution.
func mcpOperation(op mcpOp) string {
	switch op.kind {
	case mcpCallTool:
		return "mcp_tools_call"
	case mcpListAppResources:
		return "mcp_resources_list"
	case mcpReadAppResource:
		return "mcp_resources_read"
	}
	return "mcp_tools_list"
}

func configuredProvider(c *config.Config, id string) *config.Provider {
	if c == nil || id == "" {
		return nil
	}
	for i := range c.Providers {
		if c.Providers[i].ID == id {
			return &c.Providers[i]
		}
	}
	return nil
}
