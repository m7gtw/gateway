package telemetry

import (
	"strconv"
	"unicode"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// GenAI holds the OpenTelemetry GenAI semantic-convention attributes of one
// span. Every value is metadata the gateway knows or the provider
// reported; empty strings and nil counters are left out, never sent as an
// empty or zero value. Prompts, answers, tool arguments and tool results are
// never part of it: content belongs to encrypted content capture only.
type GenAI struct {
	// Operation is gen_ai.operation.name (chat, embeddings,
	// text_completion, generate_content, execute_tool, or a gateway
	// operation name where no well-known value applies).
	Operation string
	// ProviderName is gen_ai.provider.name, the well-known product name
	// (openai, anthropic, aws.bedrock, gcp.gemini, gcp.vertex_ai, ...).
	ProviderName string
	// RequestModel is the model the call was made to: the provider model on
	// an attempt span, the model the client asked for on the server span.
	RequestModel string
	// ResponseModel and ResponseID are only what the provider reported in
	// an answer the gateway did not translate.
	ResponseModel string
	ResponseID    string
	FinishReasons []string
	// Token counters reported by the provider; nil is unknown, never zero.
	InputTokens, OutputTokens *int64
	CacheReadTokens           *int64
	CacheWriteTokens          *int64
	ReasoningTokens           *int64
	// TimeToFirstChunk is in seconds, the convention's unit.
	TimeToFirstChunk *float64
	ConversationID   string
	ServerAddress    string
	ServerPort       int
	ErrorType        string
	ToolName         string
	ToolType         string
	Stream           bool
	// Gateway extensions: the configured connection and the alias.
	ProviderID string
	ModelAlias string
	// Client-asserted agent labels; never authentication.
	AgentID, TurnID, ParentConversationID string
	// Params are the typed generation parameters the client sent
	// (gen_ai.request.*); nil when none were read.
	Params *RequestParams
}

// RequestParams are the typed generation parameters of a model call, as the
// client sent them: numbers and one allowlisted enum, never text. Set has
// one bit per field present.
type RequestParams struct {
	Temperature, TopP, FrequencyPenalty, PresencePenalty float64
	MaxTokens, TopK, Seed, ChoiceCount                   int64
	Set                                                  uint16
	// Effort indexes ReasoningEfforts (a code keeps the struct small: it
	// travels inside every span recorder).
	Effort uint8
}

// ReasoningEfforts are the reasoning effort levels a request may name.
var ReasoningEfforts = [...]string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// EffortCode is a level's index in ReasoningEfforts, or false.
func EffortCode(level string) (uint8, bool) {
	for i, name := range ReasoningEfforts {
		if name == level {
			return uint8(i), true // #nosec G115 -- seven levels
		}
	}
	return 0, false
}

// Request parameter bits of RequestParams.Set.
const (
	ParamTemperature uint16 = 1 << iota
	ParamTopP
	ParamFrequencyPenalty
	ParamPresencePenalty
	ParamMaxTokens
	ParamTopK
	ParamSeed
	ParamChoiceCount
	ParamReasoningEffort
)

// Each calls fn for every parameter present, in a fixed order, with its
// attribute key and either a float, an integer or a string value.
func (p *RequestParams) Each(fn func(key string, f *float64, i *int64, s string)) {
	if p == nil {
		return
	}
	floats := []struct {
		bit uint16
		key string
		v   *float64
	}{{ParamTemperature, "gen_ai.request.temperature", &p.Temperature}, {ParamTopP, "gen_ai.request.top_p", &p.TopP}, {ParamFrequencyPenalty, "gen_ai.request.frequency_penalty", &p.FrequencyPenalty}, {ParamPresencePenalty, "gen_ai.request.presence_penalty", &p.PresencePenalty}}
	for _, f := range floats {
		if p.Set&f.bit != 0 {
			fn(f.key, f.v, nil, "")
		}
	}
	ints := []struct {
		bit uint16
		key string
		v   *int64
	}{{ParamMaxTokens, "gen_ai.request.max_tokens", &p.MaxTokens}, {ParamTopK, "gen_ai.request.top_k", &p.TopK}, {ParamSeed, "gen_ai.request.seed", &p.Seed}, {ParamChoiceCount, "gen_ai.request.choice.count", &p.ChoiceCount}}
	for _, i := range ints {
		if p.Set&i.bit != 0 {
			fn(i.key, nil, i.v, "")
		}
	}
	if p.Set&ParamReasoningEffort != 0 && int(p.Effort) < len(ReasoningEfforts) {
		fn("gateway.request.reasoning_effort", nil, nil, ReasoningEfforts[p.Effort])
	}
}

const (
	genAIValueLimit        = 256
	genAIFinishReasonLimit = 16
)

// genAIIdentifier admits provider/model/response identifiers; anything else
// is left out rather than exported.
var genAIIdentifier = lazyregexp.New(`^[A-Za-z0-9_.:/@+=-]{1,256}$`)

// genAIReason is the shape of a finish reason (stop, tool_calls, end_turn,
// MAX_TOKENS, content_filter, ...).
var genAIReason = lazyregexp.New(`^[A-Za-z0-9_.-]{1,64}$`)

// SafeGenAIIdentifier reports whether v may be exported as an identifier.
func SafeGenAIIdentifier(v string) bool { return genAIIdentifier.MatchString(v) }

// SafeFinishReason reports whether v may be exported as a finish reason.
func SafeFinishReason(v string) bool { return genAIReason.MatchString(v) }

func (g *GenAI) attributes() []attribute {
	if g == nil {
		return nil
	}
	attrs := make([]attribute, 0, 16)
	str := func(key, value string, safe func(string) bool) {
		if value == "" || len(value) > genAIValueLimit || safe != nil && !safe(value) {
			return
		}
		attrs = append(attrs, attribute{Key: key, Value: anyValue{StringValue: value}})
	}
	num := func(key string, value *int64) {
		if value != nil && *value >= 0 {
			attrs = append(attrs, attribute{Key: key, Value: anyValue{IntValue: strconv.FormatInt(*value, 10)}})
		}
	}
	str("gen_ai.operation.name", g.Operation, SafeGenAIIdentifier)
	str("gen_ai.provider.name", g.ProviderName, SafeGenAIIdentifier)
	str("gen_ai.request.model", g.RequestModel, SafeGenAIIdentifier)
	if g.Stream {
		t := true
		attrs = append(attrs, attribute{Key: "gen_ai.request.stream", Value: anyValue{BoolValue: &t}})
	}
	str("gen_ai.response.model", g.ResponseModel, SafeGenAIIdentifier)
	str("gen_ai.response.id", g.ResponseID, SafeGenAIIdentifier)
	if reasons := boundedReasons(g.FinishReasons); len(reasons) > 0 {
		values := make([]anyValue, len(reasons))
		for i, r := range reasons {
			values[i] = anyValue{StringValue: r}
		}
		attrs = append(attrs, attribute{Key: "gen_ai.response.finish_reasons", Value: anyValue{ArrayValue: &arrayValue{Values: values}}})
	}
	num("gen_ai.usage.input_tokens", g.InputTokens)
	num("gen_ai.usage.output_tokens", g.OutputTokens)
	num("gen_ai.usage.cache_read.input_tokens", g.CacheReadTokens)
	num("gen_ai.usage.cache_write.input_tokens", g.CacheWriteTokens)
	num("gen_ai.usage.reasoning.output_tokens", g.ReasoningTokens)
	if g.TimeToFirstChunk != nil && *g.TimeToFirstChunk >= 0 {
		seconds := *g.TimeToFirstChunk
		attrs = append(attrs, attribute{Key: "gen_ai.response.time_to_first_chunk", Value: anyValue{DoubleValue: &seconds}})
	}
	// Conversation and agent labels are client-declared, validated at
	// ingress (1-128 printable characters); they are exported as given.
	str("gen_ai.conversation.id", g.ConversationID, printable)
	str("gen_ai.tool.name", g.ToolName, SafeGenAIIdentifier)
	str("gen_ai.tool.type", g.ToolType, SafeGenAIIdentifier)
	str("server.address", g.ServerAddress, SafeGenAIIdentifier)
	if g.ServerAddress != "" && g.ServerPort > 0 && g.ServerPort < 65536 {
		attrs = append(attrs, attribute{Key: "server.port", Value: anyValue{IntValue: strconv.Itoa(g.ServerPort)}})
	}
	str("error.type", g.ErrorType, SafeFinishReason)
	str("gateway.provider.id", g.ProviderID, printable)
	str("gateway.model.alias", g.ModelAlias, printable)
	str("gateway.agent.id", g.AgentID, printable)
	str("gateway.turn.id", g.TurnID, printable)
	str("gateway.conversation.parent_id", g.ParentConversationID, printable)
	g.Params.Each(func(key string, f *float64, i *int64, v string) {
		switch {
		case f != nil:
			value := *f
			attrs = append(attrs, attribute{Key: key, Value: anyValue{DoubleValue: &value}})
		case i != nil:
			attrs = append(attrs, attribute{Key: key, Value: anyValue{IntValue: strconv.FormatInt(*i, 10)}})
		default:
			str(key, v, SafeGenAIIdentifier)
		}
	})
	return attrs
}

// boundedReasons keeps up to 16 well-formed reasons, in provider order.
func boundedReasons(in []string) []string {
	out := make([]string, 0, min(len(in), genAIFinishReasonLimit))
	for _, r := range in {
		if len(out) == genAIFinishReasonLimit {
			break
		}
		if SafeFinishReason(r) {
			out = append(out, r)
		}
	}
	return out
}

func printable(v string) bool {
	if len(v) > 128 {
		return false
	}
	for _, c := range v {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}
