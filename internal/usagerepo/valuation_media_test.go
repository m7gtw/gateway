package usagerepo

import (
	"github.com/m7gtw/gateway/internal/config"
	"math/big"
	"testing"
)

// mediaRate is a text rate with per-token media prices, USD
// per million tokens.
func mediaRate() *RateSnapshot {
	return &RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2", CacheReadPerMillion: "0.1",
		AudioInputPerMillion: "3", ImageInputPerMillion: "4", VideoInputPerMillion: "5", ImageOutputPerMillion: "30", AudioOutputPerMillion: "20",
		LongContext:  &RateSnapshotLongTier{ThresholdTokens: 100000, InputPerMillion: "2", OutputPerMillion: "4"},
		ServiceTiers: map[string]RateSnapshotServiceTier{"flex": {InputPerMillion: "0.5", OutputPerMillion: "1", Source: "cost_map"}}}
}

func mustAmount(t *testing.T, v UsageValuation, want string) {
	t.Helper()
	if v.State != "known" || v.AmountUSD == nil {
		t.Fatalf("not known: %+v", v)
	}
	got, _ := new(big.Rat).SetString(*v.AmountUSD)
	expected, _ := new(big.Rat).SetString(want)
	if got.Cmp(expected) != 0 {
		t.Fatalf("amount %s, want %s", *v.AmountUSD, want)
	}
}

func TestMediaTokensArePricedByModality(t *testing.T) {
	// 1000 input: 100 cache read, 100 audio, 100 image, 100 video, 600 text;
	// 500 output: 100 image, 100 audio, 300 text.
	tokens := config.QuotaTokens{Input: 1000, Output: 500, CacheRead: 100, Media: config.QuotaMediaTokens{InputAudio: 100, InputImage: 100, InputVideo: 100, OutputImage: 100, OutputAudio: 100}}
	v := EvaluateUsage(UsageEvent{Status: 200, Tokens: &tokens}, mediaRate(), "")
	// 600*1 + 100*0.1 + 100*3 + 100*4 + 100*5 = 1810; 300*2 + 100*30 + 100*20 = 5600.
	mustAmount(t, v, "0.00741")
	if v.Reason != "media_token_estimate" || *v.InputAmountUSD != "0.001810000000000000000000" || *v.OutputAmountUSD != "0.005600000000000000000000" {
		t.Fatalf("%+v", v)
	}
	// Each unpriced media category uses a modality ceiling.
	for name, clear := range map[string]func(*RateSnapshot){
		"audio in":  func(r *RateSnapshot) { r.AudioInputPerMillion = "" },
		"image in":  func(r *RateSnapshot) { r.ImageInputPerMillion = "" },
		"video in":  func(r *RateSnapshot) { r.VideoInputPerMillion = "" },
		"image out": func(r *RateSnapshot) { r.ImageOutputPerMillion = "" },
		"audio out": func(r *RateSnapshot) { r.AudioOutputPerMillion = "" },
	} {
		rate := mediaRate()
		clear(rate)
		if v := EvaluateUsage(UsageEvent{Status: 200, Tokens: &tokens}, rate, ""); v.State != ValuationEstimated || v.Reason != "nearest_field_estimate" {
			t.Errorf("%s: %+v", name, v)
		}
	}
	// A service tier carries no media prices; nor does the long-context tier.
	flex := tokens
	flex.ServiceTier, flex.CacheRead = "flex", 0
	if v := EvaluateUsage(UsageEvent{Status: 200, Tokens: &flex}, mediaRate(), ""); v.State != ValuationEstimated || v.Reason != "nearest_field_estimate" {
		t.Errorf("flex media: %+v", v)
	}
	long := config.QuotaTokens{Input: 200000, Output: 10, Media: config.QuotaMediaTokens{InputAudio: 10}}
	if v := EvaluateUsage(UsageEvent{Status: 200, Tokens: &long}, mediaRate(), ""); v.State != ValuationEstimated || v.Reason != "nearest_field_estimate" {
		t.Errorf("long-context media: %+v", v)
	}
	// Media larger than the input or output that holds it is invalid.
	for _, bad := range []config.QuotaTokens{
		{Input: 10, Output: 1, Media: config.QuotaMediaTokens{InputAudio: 11}},
		{Input: 10, Output: 1, CacheRead: 5, Media: config.QuotaMediaTokens{InputAudio: 6}},
		{Input: 10, Output: 1, Media: config.QuotaMediaTokens{OutputImage: 2}},
		{Input: 10, Output: 1, Media: config.QuotaMediaTokens{InputVideo: -1}},
	} {
		if v := EvaluateUsage(UsageEvent{Status: 200, Tokens: &bad}, mediaRate(), ""); v.State != ValuationEstimated || v.Reason != "token_count_estimate" {
			t.Errorf("%+v: %+v", bad, v)
		}
	}
	// Without media the reason is unchanged.
	plain := config.QuotaTokens{Input: 10, Output: 1}
	if v := EvaluateUsage(UsageEvent{Status: 200, Tokens: &plain}, mediaRate(), ""); v.Reason != "text_token_estimate" {
		t.Errorf("plain: %+v", v)
	}
}

func TestProvisionedThroughputIsAnEstimateUnlessApproved(t *testing.T) {
	tokens := config.QuotaTokens{Input: 1000, Output: 500, ServiceTier: "provisioned"}
	// No provisioned price: the standard price, marked as an estimate.
	v := EvaluateUsage(UsageEvent{Status: 200, Tokens: &tokens}, mediaRate(), "")
	if v.AmountUSD == nil || *v.AmountUSD != "0.002000000000000000000000" ||
		v.State != ValuationEstimated || v.Reason != "nearest_field_estimate" || len(v.Basis) == 0 ||
		v.Rate == nil || v.Rate.ServiceTier != "provisioned" {
		t.Fatalf("%+v", v)
	}
	prices, reason := SelectTokenPrices(mediaRate(), "provisioned", false)
	if reason != "" || prices.Input != "1" {
		t.Fatalf("select: %+v %q", prices, reason)
	}
	// An approved provisioned price (zero, or a committed rate) is used.
	rate := mediaRate()
	rate.ServiceTiers["provisioned"] = RateSnapshotServiceTier{InputPerMillion: "0", OutputPerMillion: "0", Source: "approved_rate"}
	v = EvaluateUsage(UsageEvent{Status: 200, Tokens: &tokens}, rate, "")
	mustAmount(t, v, "0")
	if v.Reason != "text_token_estimate" || v.Rate.ServiceTier != "provisioned" {
		t.Fatalf("%+v", v)
	}
	// An approved quota rate's provisioned tier travels into its snapshot.
	approved := config.QuotaRate{InputUSDPerMillion: "1", OutputUSDPerMillion: "2", ServiceTiers: map[string]config.QuotaTierRate{"provisioned": {InputUSDPerMillion: "0.5", OutputUSDPerMillion: "0.5"}}}
	if prices, reason := SelectTokenPrices(ApprovedRateSnapshot(approved), "provisioned", false); reason != "" || prices.Input != "0.5" {
		t.Fatalf("approved: %+v %q", prices, reason)
	}
	// An unpublished priority tier falls back to the standard price.
	priority := config.QuotaTokens{Input: 1, Output: 1, ServiceTier: "priority"}
	if v := EvaluateUsage(UsageEvent{Status: 200, Tokens: &priority}, mediaRate(), ""); v.State != ValuationEstimated ||
		v.Reason != "nearest_field_estimate" || len(v.Basis) == 0 ||
		v.AmountUSD == nil || *v.AmountUSD != "0.000003000000000000000000" {
		t.Fatalf("%+v", v)
	}
}
