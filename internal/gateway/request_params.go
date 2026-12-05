package gateway

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/telemetry"
)

// The typed generation parameters a client sent: read once per
// request, only when something records them (the span store's recorder, or
// an attempt span exporter), and kept on the provider attempt spans and the
// OTLP attempt spans as gen_ai.request.*. Only numbers and one allowlisted
// enum are read; stop sequences, tools and every text member are content and
// stay out.

// noteRequestParams reads the parameters of a Chat, Completions, Messages or
// Responses body (gemini: a generateContent body's generationConfig).
func (s *Server) noteRequestParams(r *http.Request, body map[string]json.RawMessage, gemini bool) {
	u := usageFor(r)
	if u == nil || body == nil {
		return
	}
	var p *telemetry.RequestParams
	switch {
	case u.spans != nil:
		p = &u.spans.params
	case s.attemptGenAIConsumed():
		p = new(telemetry.RequestParams)
	default:
		return
	}
	if gemini {
		var config map[string]json.RawMessage
		if raw, ok := body["generationConfig"]; !ok || json.Unmarshal(raw, &config) != nil {
			return
		}
		readRequestParams(p, config, "temperature", "topP", "frequencyPenalty", "presencePenalty", "topK", "seed", "candidateCount")
		if v, ok := rawInt(config["maxOutputTokens"]); ok {
			p.MaxTokens, p.Set = v, p.Set|telemetry.ParamMaxTokens
		}
	} else {
		readRequestParams(p, body, "temperature", "top_p", "frequency_penalty", "presence_penalty", "top_k", "seed", "n")
		// The output ceiling has three spellings; the newest wins.
		for _, key := range [...]string{"max_tokens", "max_output_tokens", "max_completion_tokens"} {
			if v, ok := rawInt(body[key]); ok {
				p.MaxTokens, p.Set = v, p.Set|telemetry.ParamMaxTokens
			}
		}
		effort := body["reasoning_effort"]
		if raw, ok := body["reasoning"]; ok && effort == nil {
			var reasoning struct {
				Effort json.RawMessage `json:"effort"`
			}
			if json.Unmarshal(raw, &reasoning) == nil {
				effort = reasoning.Effort
			}
		}
		if code, ok := effortOf(effort); ok {
			p.Effort, p.Set = code, p.Set|telemetry.ParamReasoningEffort
		}
	}
	if p.Set != 0 {
		u.genParams = p
	}
}

// readRequestParams reads the four float and three integer parameters under
// the dialect's names, in RequestParams order.
func readRequestParams(p *telemetry.RequestParams, body map[string]json.RawMessage, temperature, topP, frequency, presence, topK, seed, count string) {
	floats := [...]struct {
		key string
		bit uint16
		v   *float64
	}{{temperature, telemetry.ParamTemperature, &p.Temperature}, {topP, telemetry.ParamTopP, &p.TopP}, {frequency, telemetry.ParamFrequencyPenalty, &p.FrequencyPenalty}, {presence, telemetry.ParamPresencePenalty, &p.PresencePenalty}}
	for _, f := range floats {
		if v, ok := rawFloat(body[f.key]); ok {
			*f.v, p.Set = v, p.Set|f.bit
		}
	}
	ints := [...]struct {
		key string
		bit uint16
		v   *int64
	}{{topK, telemetry.ParamTopK, &p.TopK}, {seed, telemetry.ParamSeed, &p.Seed}, {count, telemetry.ParamChoiceCount, &p.ChoiceCount}}
	for _, i := range ints {
		if v, ok := rawInt(body[i.key]); ok {
			*i.v, p.Set = v, p.Set|i.bit
		}
	}
}

// rawFloat is a JSON number member; anything else (absent, null, a string,
// a non-finite value) is not a parameter value.
func rawFloat(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || len(raw) > 32 || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return 0, false
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v, true
}

// rawInt is a JSON integer member.
func rawInt(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || len(raw) > 20 || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return 0, false
	}
	v, err := strconv.ParseInt(string(raw), 10, 64)
	return v, err == nil
}

// effortOf reads a reasoning effort level; apart, so a request without one
// allocates nothing.
func effortOf(raw json.RawMessage) (uint8, bool) {
	if raw == nil {
		return 0, false
	}
	var level string
	if json.Unmarshal(raw, &level) != nil {
		return 0, false
	}
	return telemetry.EffortCode(level)
}
