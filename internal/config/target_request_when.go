package config

import (
	"errors"
)

// MaxTargetRequestTokens bounds the output-token thresholds of a request
// condition; no model answers with more.
const MaxTargetRequestTokens = 10_000_000

// TargetRequestWhen narrows a target by what the request carries
// (request_attribute_routing): whether it declares tools, carries image
// input or streams, and the output limit it asks for. Each field is one
// fixed comparison; there is no expression, pattern or path. Every field
// that is set must hold. Like the rest of TargetWhen it only removes
// targets from what the caller may already use.
type TargetRequestWhen struct {
	// Tools is whether the request declares at least one tool.
	Tools *bool `yaml:"tools,omitempty" json:"tools,omitempty"`
	// Images is whether the request carries image input, in any turn.
	Images *bool `yaml:"images,omitempty" json:"images,omitempty"`
	// Stream is whether the request asks for a streamed answer.
	Stream *bool `yaml:"stream,omitempty" json:"stream,omitempty"`
	// MaxTokensAbove matches a request whose output limit is greater than
	// this number. A request that names no limit does not match.
	MaxTokensAbove *int64 `yaml:"max_tokens_above,omitempty" json:"max_tokens_above,omitempty"`
	// MaxTokensUpTo is the complement: a request that names no output
	// limit, or one no greater than this number.
	MaxTokensUpTo *int64 `yaml:"max_tokens_up_to,omitempty" json:"max_tokens_up_to,omitempty"`
}

// RequestAttributes is what a surface read of one request for request
// conditions. MaxTokensInvalid marks an output limit that is present and
// is not a whole number of zero or more: no threshold matches it.
type RequestAttributes struct {
	Tools, Images, Stream bool
	MaxTokens             int64
	MaxTokensSet          bool
	MaxTokensInvalid      bool
}

func cloneTargetRequestWhen(v *TargetRequestWhen) *TargetRequestWhen {
	if v == nil {
		return nil
	}
	flag := func(p *bool) *bool {
		if p == nil {
			return nil
		}
		value := *p
		return &value
	}
	number := func(p *int64) *int64 {
		if p == nil {
			return nil
		}
		value := *p
		return &value
	}
	return &TargetRequestWhen{Tools: flag(v.Tools), Images: flag(v.Images), Stream: flag(v.Stream), MaxTokensAbove: number(v.MaxTokensAbove), MaxTokensUpTo: number(v.MaxTokensUpTo)}
}

func validateTargetRequestWhen(v *TargetRequestWhen) error {
	if v == nil {
		return nil
	}
	if v.Tools == nil && v.Images == nil && v.Stream == nil && v.MaxTokensAbove == nil && v.MaxTokensUpTo == nil {
		return errors.New("a target request condition needs at least one of tools, images, stream, max_tokens_above and max_tokens_up_to")
	}
	if v.MaxTokensAbove != nil && (*v.MaxTokensAbove < 0 || *v.MaxTokensAbove > MaxTargetRequestTokens) {
		return errors.New("target request condition: max_tokens_above is 0 to 10000000")
	}
	if v.MaxTokensUpTo != nil && (*v.MaxTokensUpTo < 1 || *v.MaxTokensUpTo > MaxTargetRequestTokens) {
		return errors.New("target request condition: max_tokens_up_to is 1 to 10000000")
	}
	if v.MaxTokensAbove != nil && v.MaxTokensUpTo != nil && *v.MaxTokensAbove >= *v.MaxTokensUpTo {
		return errors.New("target request condition: max_tokens_above must be below max_tokens_up_to")
	}
	return nil
}

// matches fails closed: with a condition and nothing read of the request
// (a surface that reads no attributes) the target is not eligible.
func (v *TargetRequestWhen) matches(request *RequestAttributes) bool {
	if v == nil {
		return true
	}
	if request == nil {
		return false
	}
	if v.Tools != nil && *v.Tools != request.Tools || v.Images != nil && *v.Images != request.Images || v.Stream != nil && *v.Stream != request.Stream {
		return false
	}
	if v.MaxTokensAbove == nil && v.MaxTokensUpTo == nil {
		return true
	}
	if request.MaxTokensInvalid {
		return false
	}
	if v.MaxTokensAbove != nil && (!request.MaxTokensSet || request.MaxTokens <= *v.MaxTokensAbove) {
		return false
	}
	return v.MaxTokensUpTo == nil || !request.MaxTokensSet || request.MaxTokens <= *v.MaxTokensUpTo
}

// ModelHasTargetRequestWhen reports whether a target of the model reads
// the request's attributes.
func ModelHasTargetRequestWhen(m *Model) bool {
	if m == nil {
		return false
	}
	for _, target := range m.Targets {
		if target.When != nil && target.When.Request != nil {
			return true
		}
	}
	return false
}
