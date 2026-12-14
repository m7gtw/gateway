package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// ResponseHeaders (server.response_headers) chooses what the gateway
// adds to inference responses. Every part is off by default because each one
// tells a client something about the operator, not about its own request:
//
//   - provider_rate_limits relays the provider's x-ratelimit-* headers, which
//     describe the operator's provider account, shared by every key and team
//     on that connection;
//   - attempts says how many provider sends the answer took, which reveals
//     retries and fallbacks;
//   - served_target names the target model that answered, which reveals how
//     an alias is routed;
//   - cost gives the valued cost in USD, which reveals the operator's prices;
//   - quota_remaining gives what the caller's own quota policies have left,
//     which reveals the ceilings the operator set for that caller.
//
// An operator turns on what its clients may know. No part ever carries a
// provider or credential identifier, and the cost is sent only when it is
// known, never estimated.
type ResponseHeaders struct {
	ProviderRateLimits bool `yaml:"provider_rate_limits"`
	Attempts           bool `yaml:"attempts"`
	ServedTarget       bool `yaml:"served_target"`
	Cost               bool `yaml:"cost"`
	// StreamCost also writes the cost on a stream's final usage
	// event as gateway_cost_usd, for clients that cannot read trailers
	// (browser fetch). Same value and unknown rule as the trailer; requires
	// cost.
	StreamCost bool `yaml:"stream_cost"`
	// BodyCost also writes the cost in the JSON body of a buffered
	// answer as the top-level member gateway_cost_usd, for clients whose
	// SDK or pipeline keeps the body and drops the headers. Same value and
	// unknown rule as the header; requires cost.
	BodyCost bool `yaml:"body_cost"`
	// QuotaRemaining adds X-Gateway-Quota-Remaining-* to an answer the
	// quota admitted: per dimension, the least the caller's own counters
	// (its key, team, user, end user, a per-child counter) have left after
	// this request's reservation. Never a global, provider, model,
	// organization or customer ceiling.
	QuotaRemaining bool `yaml:"quota_remaining"`
	// override is the runtime policy (the admin API and the console), nil
	// while the YAML is in force. The fields above then hold it, so every
	// reader keeps reading them per request. Not serialized: the
	// configuration copy carries it (Clone).
	override *ResponseHeadersPolicy
}

// ResponseHeadersPolicy is the whole server.response_headers block as the
// admin API and the console set it at run time: every part explicit.
type ResponseHeadersPolicy struct {
	ProviderRateLimits bool `json:"provider_rate_limits"`
	Attempts           bool `json:"attempts"`
	ServedTarget       bool `json:"served_target"`
	Cost               bool `json:"cost"`
	StreamCost         bool `json:"stream_cost"`
	BodyCost           bool `json:"body_cost"`
	QuotaRemaining     bool `json:"quota_remaining"`
}

var responseHeadersPolicyFields = []string{"provider_rate_limits", "attempts", "served_target", "cost", "stream_cost", "body_cost", "quota_remaining"}

// UnmarshalJSON accepts exactly the seven parts, each once, a boolean and
// none null: an override is a whole policy, never a partial patch.
func (p *ResponseHeadersPolicy) UnmarshalJSON(raw []byte) error {
	fields, err := realtimeObject(raw)
	if err != nil {
		return errors.New("response_headers must be one JSON object")
	}
	for name, value := range fields {
		if !slices.Contains(responseHeadersPolicyFields, name) {
			return fmt.Errorf("unknown response_headers setting %q", name)
		}
		if v := bytes.TrimSpace(value); !bytes.Equal(v, []byte("true")) && !bytes.Equal(v, []byte("false")) {
			return fmt.Errorf("response_headers.%s must be true or false", name)
		}
	}
	if len(fields) != len(responseHeadersPolicyFields) {
		return errors.New("response_headers requires every setting")
	}
	type plain ResponseHeadersPolicy
	var v plain
	if err := json.Unmarshal(raw, &v); err != nil {
		return errors.New("response_headers settings must be booleans")
	}
	*p = ResponseHeadersPolicy(v)
	return nil
}

// Validate checks the parts that depend on another: the cost in streams and
// in bodies require the cost.
func (p ResponseHeadersPolicy) Validate() error {
	if p.StreamCost && !p.Cost {
		return errors.New("server.response_headers.stream_cost requires server.response_headers.cost")
	}
	if p.BodyCost && !p.Cost {
		return errors.New("server.response_headers.body_cost requires server.response_headers.cost")
	}
	return nil
}

// Policy is the block in force as a policy.
func (h ResponseHeaders) Policy() ResponseHeadersPolicy {
	return ResponseHeadersPolicy{ProviderRateLimits: h.ProviderRateLimits, Attempts: h.Attempts, ServedTarget: h.ServedTarget, Cost: h.Cost, StreamCost: h.StreamCost, BodyCost: h.BodyCost, QuotaRemaining: h.QuotaRemaining}
}

// Override is the runtime policy, nil while the YAML is in force.
func (h ResponseHeaders) Override() *ResponseHeadersPolicy {
	if h.override == nil {
		return nil
	}
	v := *h.override
	return &v
}

// WithPolicy returns the YAML block h with p in force, or h itself for nil.
// h is the YAML block (the base configuration's), never one that already
// holds a runtime policy.
func (h ResponseHeaders) WithPolicy(p *ResponseHeadersPolicy) (ResponseHeaders, error) {
	h.override = nil
	if p == nil {
		return h, nil
	}
	if err := p.Validate(); err != nil {
		return h, err
	}
	v := *p
	return ResponseHeaders{ProviderRateLimits: v.ProviderRateLimits, Attempts: v.Attempts, ServedTarget: v.ServedTarget, Cost: v.Cost, StreamCost: v.StreamCost, BodyCost: v.BodyCost, QuotaRemaining: v.QuotaRemaining, override: &v}, nil
}

// Clone is a copy that keeps the runtime policy, which serialization drops.
func (h ResponseHeaders) Clone() ResponseHeaders {
	if h.override != nil {
		v := *h.override
		h.override = &v
	}
	return h
}

// Sources names where each part comes from: console while a runtime policy
// is in force, yaml for a part the YAML turns on, default otherwise (every
// part defaults to false, so a part the YAML leaves false is the default).
func (h ResponseHeaders) Sources() map[string]string {
	on := map[string]bool{"provider_rate_limits": h.ProviderRateLimits, "attempts": h.Attempts, "served_target": h.ServedTarget, "cost": h.Cost, "stream_cost": h.StreamCost, "body_cost": h.BodyCost, "quota_remaining": h.QuotaRemaining}
	out := map[string]string{}
	for _, name := range responseHeadersPolicyFields {
		switch {
		case h.override != nil:
			out[name] = "console"
		case on[name]:
			out[name] = "yaml"
		default:
			out[name] = "default"
		}
	}
	return out
}

// Any reports whether at least one part is on.
func (h ResponseHeaders) Any() bool {
	return h.ProviderRateLimits || h.Attempts || h.ServedTarget || h.Cost
}

// ProviderRateLimitHeaders is the fixed allowlist relayed under
// provider_rate_limits: the OpenAI-compatible request and token budgets.
var ProviderRateLimitHeaders = []string{
	"X-Ratelimit-Limit-Requests",
	"X-Ratelimit-Limit-Tokens",
	"X-Ratelimit-Remaining-Requests",
	"X-Ratelimit-Remaining-Tokens",
	"X-Ratelimit-Reset-Requests",
	"X-Ratelimit-Reset-Tokens",
}
