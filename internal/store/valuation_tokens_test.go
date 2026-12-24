package store

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestEvaluateTokensPricesEachCategoryInItsTier(t *testing.T) {
	rate := &RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "3", OutputPerMillion: "15", CacheReadPerMillion: "0.3", CacheWritePerMillion: "3.75", CacheWrite1hPerMillion: "6",
		LongContext: &RateSnapshotLongTier{ThresholdTokens: 200000, InputPerMillion: "6", OutputPerMillion: "22.5", CacheReadPerMillion: "0.6"}}
	event := func(t config.QuotaTokens) UsageEvent {
		in, out := t.Input, t.Output
		return UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out, Tokens: &t}
	}
	// 1,000 input: 600 plain, 300 read, 50 five-minute and 50 one-hour
	// writes; 200 output.
	v := EvaluateUsage(event(config.QuotaTokens{Input: 1000, Output: 200, CacheRead: 300, CacheWrite: 50, CacheWrite1h: 50}), rate, "")
	if v.State != "known" || v.InputAmountUSD == nil || v.OutputAmountUSD == nil || v.AmountUSD == nil ||
		*v.InputAmountUSD != "0.002377500000000000000000" || *v.OutputAmountUSD != "0.003000000000000000000000" || *v.AmountUSD != "0.005377500000000000000000" {
		t.Fatalf("base tier %+v", v)
	}
	// Above the threshold the whole request is at the tier.
	v = EvaluateUsage(event(config.QuotaTokens{Input: 200001, Output: 10, CacheRead: 1}), rate, "")
	if v.State != "known" || v.AmountUSD == nil || *v.AmountUSD != "1.200225600000000000000000" {
		t.Fatalf("long tier %+v", v)
	}
	// A missing long-context write price uses the published base write price.
	if v = EvaluateUsage(event(config.QuotaTokens{Input: 200001, Output: 10, CacheWrite: 1}), rate, ""); v.State != "estimated" || v.Reason != "nearest_field_estimate" ||
		v.AmountUSD == nil || *v.AmountUSD != "1.200228750000000000000000" {
		t.Fatalf("unpriced tier write %+v", v)
	}
	plain := *rate
	plain.CacheReadPerMillion, plain.LongContext = "", nil
	if v = EvaluateUsage(event(config.QuotaTokens{Input: 10, Output: 1, CacheRead: 4}), &plain, ""); v.State != "estimated" || v.Reason != "nearest_field_estimate" ||
		v.AmountUSD == nil || *v.AmountUSD != "0.000045000000000000000000" {
		t.Fatalf("cache read without a price %+v", v)
	}
	// Without the split, the event's own counters value as before.
	in, out := int64(10), int64(1)
	if v = EvaluateUsage(UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out}, &plain, ""); v.State != "known" || v.AmountUSD == nil || *v.AmountUSD != "0.000045000000000000000000" {
		t.Fatalf("unsplit %+v", v)
	}
}
