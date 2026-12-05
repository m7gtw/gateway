package config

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
//   - cost gives the valued cost in USD, which reveals the operator's prices.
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
