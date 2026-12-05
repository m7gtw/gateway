package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Request parameter policy: per-target defaults, overrides, an output
// ceiling and removed parameters, plus a per-alias choice between refusing
// and dropping what a translated protocol cannot honor. The allowlist is
// closed so a typo or an unknown name fails at load, not at the provider.

// Unsupported-parameter modes of models[].unsupported_parameters.
const (
	UnsupportedParametersRefuse = "refuse"
	UnsupportedParametersDrop   = "drop"
)

// MaxOutputTokensLimit bounds max_output_tokens and the output-limit values
// of request_defaults/request_overrides.
const MaxOutputTokensLimit = 10_000_000

// maxDropParameters bounds models[].targets[].drop_parameters.
const maxDropParameters = 32

// requestParameterKinds is the closed allowlist of request_defaults and
// request_overrides, by the Chat Completions name, with its value type.
var requestParameterKinds = map[string]string{
	"reasoning_effort":      "effort",
	"service_tier":          "token",
	"temperature":           "temperature",
	"top_p":                 "probability",
	"max_tokens":            "count",
	"max_completion_tokens": "count",
	"verbosity":             "verbosity",
	"parallel_tool_calls":   "bool",
	"seed":                  "integer",
	"presence_penalty":      "penalty",
	"frequency_penalty":     "penalty",
	"store":                 "bool",
	// Asks the provider for a summary of its reasoning (Responses
	// reasoning.summary, Anthropic thinking.display: summarized).
	"reasoning_summary": "summary",
}

// protectedRequestParameters can never be removed by drop_parameters: they
// carry the conversation itself or the transport mode, or removing them
// would turn a client's safety or metering choice into its opposite:
// without store a Responses provider keeps the conversation (its default
// is true), and without stream_options a stream loses the usage chunk the
// gateway meters from.
var protectedRequestParameters = map[string]bool{"model": true, "messages": true, "input": true, "contents": true, "stream": true, "store": true, "stream_options": true}

var requestParameterToken = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)
var requestParameterName = lazyregexp.New(`^[a-z][a-z0-9_]{0,63}$`)

// maxDropParameterSteps bounds one drop_parameters path: its field names
// and [*] steps together.
const maxDropParameterSteps = 8

// maxDropParameterLength bounds the text of one drop_parameters entry.
const maxDropParameterLength = 200

// DropParameterStep is one step of a drop_parameters path: a member name,
// or every element of an array when Each is set.
type DropParameterStep struct {
	Key  string
	Each bool
}

var dropParameterMember = lazyregexp.New(`^[A-Za-z_$][A-Za-z0-9_$-]{0,63}$`)

// ParseDropParameter reads one drop_parameters entry. A plain name is
// a top-level field. A path names a member below it: a dot enters an
// object, [*] enters every element of an array. The first step is a
// top-level field name and the last is always a member name, so a path
// removes members and never empties an array. The grammar is small on
// purpose: no indexes, no quoting, no recursion.
func ParseDropParameter(entry string) ([]DropParameterStep, bool) {
	if entry == "" || len(entry) > maxDropParameterLength {
		return nil, false
	}
	var steps []DropParameterStep
	rest := entry
	for first := true; rest != ""; first = false {
		end := strings.IndexAny(rest, ".[")
		name := rest
		if end >= 0 {
			name = rest[:end]
		}
		valid := dropParameterMember.MatchString(name)
		if first {
			valid = requestParameterName.MatchString(name)
		}
		if !valid {
			return nil, false
		}
		steps = append(steps, DropParameterStep{Key: name})
		rest = rest[len(name):]
		for strings.HasPrefix(rest, "[*]") {
			steps = append(steps, DropParameterStep{Each: true})
			rest = rest[3:]
		}
		if rest == "" {
			break
		}
		// After a name and its [*] steps only a dot and another name follow.
		if rest[0] != '.' || len(rest) == 1 {
			return nil, false
		}
		rest = rest[1:]
	}
	if len(steps) == 0 || len(steps) > maxDropParameterSteps || steps[len(steps)-1].Each {
		return nil, false
	}
	return steps, true
}

// RequestParameterNames lists the allowlist in a stable order.
func RequestParameterNames() []string {
	out := make([]string, 0, len(requestParameterKinds))
	for name := range requestParameterKinds {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// OutputLimitParameter reports the two Chat Completions names of the output
// ceiling, which the policy treats as one parameter.
func OutputLimitParameter(name string) bool {
	return name == "max_tokens" || name == "max_completion_tokens"
}

// Thinking modes of models[].targets[].thinking_mode.
const (
	ThinkingModeBudget   = "budget"
	ThinkingModeAdaptive = "adaptive"
)

// AdaptiveThinking reports whether the target takes adaptive thinking.
func (t Target) AdaptiveThinking() bool { return t.ThinkingMode == ThinkingModeAdaptive }

// dropPresets are the ready-made lists of models[].targets[].drop_presets.
// sampling is the sampling parameters the Claude models from
// Opus 4.7 on refuse: writing the three names on every such target is the
// kind of repetition a preset is for. The list is closed and each preset
// is a fixed set of plain names, so what a preset removes is always
// visible in the docs and reported per request like any other drop.
var dropPresets = map[string][]string{
	"sampling": {"temperature", "top_p", "top_k"},
}

// DropPresetNames lists the presets in a stable order.
func DropPresetNames() []string {
	out := make([]string, 0, len(dropPresets))
	for name := range dropPresets {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// EffectiveDropParameters is drop_parameters followed by what the target's
// presets add, without repeating a name.
func (t Target) EffectiveDropParameters() []string {
	if len(t.DropPresets) == 0 {
		return t.DropParameters
	}
	out := append([]string(nil), t.DropParameters...)
	for _, preset := range t.DropPresets {
		for _, name := range dropPresets[preset] {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// HasRequestPolicy reports whether a target declares any request policy.
func (t Target) HasRequestPolicy() bool {
	return len(t.RequestDefaults) > 0 || len(t.RequestOverrides) > 0 || t.MaxOutputTokens != 0 || len(t.DropParameters) > 0 || len(t.DropPresets) > 0
}

// HasRequestPolicy reports whether the alias declares any request policy.
func (m Model) HasRequestPolicy() bool {
	if m.UnsupportedParameters != "" {
		return true
	}
	for _, t := range m.Targets {
		if t.HasRequestPolicy() {
			return true
		}
	}
	return false
}

// DropsUnsupportedParameters reports the drop mode; empty means refuse.
func (m Model) DropsUnsupportedParameters() bool {
	return m.UnsupportedParameters == UnsupportedParametersDrop
}

// RequestParameterJSON validates one allowlisted value and returns its JSON
// encoding. YAML integers, JSON numbers and their float64 decodings are all
// accepted, so a value round-trips through the API and storage unchanged.
func RequestParameterJSON(name string, value any) (json.RawMessage, error) {
	kind, ok := requestParameterKinds[name]
	if !ok {
		return nil, fmt.Errorf("%s is not an allowed request parameter (allowed: %s)", name, strings.Join(RequestParameterNames(), ", "))
	}
	switch kind {
	case "bool":
		if _, ok := value.(bool); !ok {
			return nil, fmt.Errorf("%s must be a boolean", name)
		}
	case "token":
		s, ok := value.(string)
		if !ok || !requestParameterToken.MatchString(s) {
			return nil, fmt.Errorf("%s must be a lowercase word such as auto, default, flex or priority", name)
		}
	case "verbosity":
		if s, ok := value.(string); !ok || (s != "low" && s != "medium" && s != "high") {
			return nil, fmt.Errorf("%s must be low, medium or high", name)
		}
	case "summary":
		if s, ok := value.(string); !ok || (s != "auto" && s != "concise" && s != "detailed") {
			return nil, fmt.Errorf("%s must be auto, concise or detailed", name)
		}
	case "effort":
		switch v := value.(type) {
		case string:
			if !requestParameterToken.MatchString(v) {
				return nil, fmt.Errorf("%s must be a lowercase word such as minimal, low, medium or high", name)
			}
		case map[string]any:
			if len(v) == 0 {
				return nil, fmt.Errorf("%s object needs effort or summary", name)
			}
			for key, item := range v {
				s, ok := item.(string)
				if (key != "effort" && key != "summary") || !ok || !requestParameterToken.MatchString(s) {
					return nil, fmt.Errorf("%s object accepts only effort and summary, each a lowercase word", name)
				}
			}
		default:
			return nil, fmt.Errorf("%s must be a string or an object with effort and summary", name)
		}
	default:
		n, ok := requestParameterNumber(value)
		if !ok {
			return nil, fmt.Errorf("%s must be a number", name)
		}
		switch kind {
		case "temperature":
			if n < 0 || n > 2 {
				return nil, fmt.Errorf("%s must be between 0 and 2", name)
			}
		case "probability":
			if n < 0 || n > 1 {
				return nil, fmt.Errorf("%s must be between 0 and 1", name)
			}
		case "penalty":
			if n < -2 || n > 2 {
				return nil, fmt.Errorf("%s must be between -2 and 2", name)
			}
		case "count":
			if n != math.Trunc(n) || n < 1 || n > MaxOutputTokensLimit {
				return nil, fmt.Errorf("%s must be a whole number from 1 to %d", name, MaxOutputTokensLimit)
			}
			value = int64(n)
		case "integer":
			// Within the exactly representable range, so JSON clients agree.
			if n != math.Trunc(n) || math.Abs(n) > 1<<53 {
				return nil, fmt.Errorf("%s must be a whole number", name)
			}
			value = int64(n)
		}
	}
	return json.Marshal(value)
}

func requestParameterNumber(value any) (float64, bool) {
	var n float64
	switch v := value.(type) {
	case int:
		n = float64(v)
	case int64:
		n = float64(v)
	case uint64:
		n = float64(v)
	case float64:
		n = v
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		n = f
	default:
		return 0, false
	}
	return n, !math.IsNaN(n) && !math.IsInf(n, 0)
}

// requestPolicyCapability is an alias capability whose requests go through
// the chat pipeline or the native Messages/Responses paths.
func requestPolicyCapability(capability string) bool {
	return capability == "chat" || capability == "messages" || capability == "responses" || capability == "generate_content"
}

// ValidateRequestPolicies checks every declared policy whether or not the
// request_parameter_policy flag is on, so turning the flag on never
// activates a stored policy that was never valid.
func (c *Config) ValidateRequestPolicies() error {
	for _, m := range c.Models {
		if m.UnsupportedParameters != "" && m.UnsupportedParameters != UnsupportedParametersRefuse && m.UnsupportedParameters != UnsupportedParametersDrop {
			return fmt.Errorf("model %q: unsupported_parameters must be refuse or drop", m.ID)
		}
		for _, t := range m.Targets {
			if err := c.validateThinkingMode(m, t); err != nil {
				return fmt.Errorf("model %q target %q: %w", m.ID, t.Provider, err)
			}
		}
		if !m.HasRequestPolicy() {
			continue
		}
		capabilities := m.Capabilities
		if len(capabilities) == 0 {
			capabilities = []string{"chat"}
		}
		for _, capability := range capabilities {
			if !requestPolicyCapability(capability) {
				return fmt.Errorf("model %q: request parameter policy applies only to chat, messages, responses and generate_content aliases", m.ID)
			}
		}
		for _, t := range m.Targets {
			if err := validateTargetRequestPolicy(t); err != nil {
				return fmt.Errorf("model %q target %q: %w", m.ID, t.Provider, err)
			}
		}
	}
	return nil
}

// validateThinkingMode checks thinking_mode. It is refused wherever it
// would do nothing, so a value in the configuration always has an effect:
// only a request that goes through the chat pipeline (chat, messages,
// responses or generate_content alias) to a target that speaks to Claude
// (Anthropic Messages, or a Claude model on Bedrock Converse) reads it.
func (c *Config) validateThinkingMode(m Model, t Target) error {
	switch t.ThinkingMode {
	case "":
		return nil
	case ThinkingModeBudget, ThinkingModeAdaptive:
	default:
		return errors.New("thinking_mode must be budget or adaptive")
	}
	capabilities := m.Capabilities
	if len(capabilities) == 0 {
		capabilities = []string{"chat"}
	}
	if !slices.ContainsFunc(capabilities, requestPolicyCapability) {
		return errors.New("thinking_mode applies only to chat, messages, responses and generate_content aliases")
	}
	for _, p := range c.Providers {
		if p.ID != t.Provider {
			continue
		}
		switch p.Protocol {
		case "anthropic":
			return nil
		case "bedrock":
			id := t.Model
			for _, prefix := range []string{"us.", "eu.", "apac.", "global."} {
				id = strings.TrimPrefix(id, prefix)
			}
			if strings.HasPrefix(id, "anthropic.claude") {
				return nil
			}
			return errors.New("thinking_mode on a bedrock target applies only to a Claude model")
		}
		return errors.New("thinking_mode applies only to anthropic and bedrock targets")
	}
	return errors.New("thinking_mode names a target whose provider is not configured")
}

func validateTargetRequestPolicy(t Target) error {
	if t.MaxOutputTokens < 0 || t.MaxOutputTokens > MaxOutputTokensLimit {
		return fmt.Errorf("max_output_tokens must be from 1 to %d", MaxOutputTokensLimit)
	}
	for _, block := range []struct {
		name   string
		values map[string]any
	}{{"request_defaults", t.RequestDefaults}, {"request_overrides", t.RequestOverrides}} {
		limits := 0
		for name, value := range block.values {
			raw, err := RequestParameterJSON(name, value)
			if err != nil {
				return fmt.Errorf("%s: %w", block.name, err)
			}
			if OutputLimitParameter(name) {
				limits++
				var n int64
				_ = json.Unmarshal(raw, &n)
				if t.MaxOutputTokens > 0 && n > int64(t.MaxOutputTokens) {
					return fmt.Errorf("%s: %s %d exceeds max_output_tokens %d", block.name, name, n, t.MaxOutputTokens)
				}
			}
		}
		if limits > 1 {
			return fmt.Errorf("%s: set max_tokens or max_completion_tokens, not both", block.name)
		}
	}
	for name := range t.RequestOverrides {
		if _, both := t.RequestDefaults[name]; both {
			return fmt.Errorf("%s is in both request_defaults and request_overrides", name)
		}
	}
	seenPresets := map[string]bool{}
	for _, preset := range t.DropPresets {
		names, known := dropPresets[preset]
		if !known {
			return fmt.Errorf("drop_presets accepts only: %s", strings.Join(DropPresetNames(), ", "))
		}
		if seenPresets[preset] {
			return fmt.Errorf("drop_presets repeats %s", preset)
		}
		seenPresets[preset] = true
		for _, name := range names {
			_, defaulted := t.RequestDefaults[name]
			_, overridden := t.RequestOverrides[name]
			if defaulted || overridden {
				return fmt.Errorf("%s is set, and dropped by the %s preset", name, preset)
			}
		}
	}
	if len(t.DropParameters) > maxDropParameters {
		return fmt.Errorf("drop_parameters accepts at most %d names", maxDropParameters)
	}
	seen := map[string]bool{}
	for _, name := range t.DropParameters {
		path, ok := ParseDropParameter(name)
		if !ok {
			return fmt.Errorf("drop_parameters entries are lowercase top-level request fields, or paths below one such as tools[*].input_examples or metadata.user_id (at most %d steps)", maxDropParameterSteps)
		}
		if protectedRequestParameters[path[0].Key] {
			return fmt.Errorf("drop_parameters cannot remove %s or anything below it", path[0].Key)
		}
		if seen[name] {
			return fmt.Errorf("drop_parameters repeats %s", name)
		}
		seen[name] = true
		_, defaulted := t.RequestDefaults[name]
		_, overridden := t.RequestOverrides[name]
		if defaulted || overridden {
			return fmt.Errorf("%s is both dropped and set; use request_overrides to replace a value", name)
		}
	}
	return nil
}
