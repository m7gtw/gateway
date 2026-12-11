package config

// ConcurrentChecksFlag is the feature that makes the provider guardrails
// of one stage that only block check the text at the same time, instead of
// one after the other in the declared order.
const ConcurrentChecksFlag = "guardrail_concurrent_checks"
