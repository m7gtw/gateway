package store

import "testing"

func TestUsageValuationExactAndIncomplete(t *testing.T) {
	n := int64(3)
	zero := int64(0)
	negative := int64(-1)
	rate := &RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.1", OutputPerMillion: "0.2"}
	cases := []struct {
		name                 string
		input, output        *int64
		reason, state, total string
	}{
		{"exact", &n, &n, "", "known", "0.000000900000000000000000"},
		{"explicitzero", &zero, &zero, "", "known", "0.000000000000000000000000"},
		{"partial", &n, nil, "", "partial", ""},
		{"absent", nil, nil, "", "unknown", ""},
		{"invalid", &negative, &n, "", "unknown", ""},
		{"stream", &n, &n, "stream_unvalued", "unknown", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := EvaluateUsage(UsageEvent{Status: 200, InputTokens: tc.input, OutputTokens: tc.output}, rate, tc.reason)
			if v.State != tc.state {
				t.Fatalf("state=%s", v.State)
			}
			if tc.total == "" {
				if v.AmountUSD != nil {
					t.Fatal("incomplete event has amount")
				}
			} else if v.AmountUSD == nil || *v.AmountUSD != tc.total {
				t.Fatalf("amount=%v", v.AmountUSD)
			}
		})
	}
	if v := EvaluateUsage(UsageEvent{Status: 200, InputTokens: &n, OutputTokens: &n}, nil, ""); v.State != "unknown" || v.AmountUSD != nil {
		t.Fatal("missing rate interpreted as free")
	}
}

// A media answer is priced by its counted units, into the amount
// its unit bills (images output, speech and transcription input).
func TestUsageValuationMediaUnits(t *testing.T) {
	str := func(s string) *string { return &s }
	image := &RateSnapshot{Currency: "USD", Unit: "per_image", UnitPrice: "0.04"}
	v := EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("2")}, image, "")
	if v.State != "known" || v.Reason != "media_unit_estimate" || *v.AmountUSD != "0.080000000000000000000000" || v.OutputAmountUSD == nil || v.InputAmountUSD != nil {
		t.Fatalf("images %+v", v)
	}
	speech := &RateSnapshot{Currency: "USD", Unit: "per_character", UnitPrice: "0.00008"}
	v = EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("50")}, speech, "")
	if v.State != "known" || *v.AmountUSD != "0.004000000000000000000000" || v.InputAmountUSD == nil || v.OutputAmountUSD != nil {
		t.Fatalf("speech %+v", v)
	}
	seconds := &RateSnapshot{Currency: "USD", Unit: "per_audio_second", UnitPrice: "0.00007167"}
	if v = EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("2.5")}, seconds, ""); *v.AmountUSD != "0.000179175000000000000000" {
		t.Fatalf("transcription %+v", v)
	}
	video := &RateSnapshot{Currency: "USD", Unit: "per_video_second", UnitPrice: "0.12"}
	if v = EvaluateUsage(UsageEvent{Status: 202, MediaUnits: str("5")}, video, ""); v.State != "known" || *v.AmountUSD != "0.600000000000000000000000" || v.OutputAmountUSD == nil || v.InputAmountUSD != nil {
		t.Fatalf("video %+v", v)
	}
	// A margin applies to media as to tokens; the base stays visible.
	marked := *image
	marked.MarginPercent = "0.1"
	if v = EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("1")}, &marked, ""); *v.AmountUSD != "0.044000000000000000000000" || v.BaseAmountUSD == nil {
		t.Fatalf("margin %+v", v)
	}
	for name, tc := range map[string]struct {
		units  *string
		rate   *RateSnapshot
		reason string
	}{
		"no count":    {nil, image, "usage_unreported"},
		"bad count":   {str("-1"), image, "invalid_counters"},
		"exponent":    {str("1e3"), image, "invalid_counters"},
		"bad price":   {str("1"), &RateSnapshot{Currency: "USD", Unit: "per_image", UnitPrice: "x"}, "unsupported_rate"},
		"other money": {str("1"), &RateSnapshot{Currency: "EUR", Unit: "per_image", UnitPrice: "1"}, "unsupported_rate"},
	} {
		if v := EvaluateUsage(UsageEvent{Status: 200, MediaUnits: tc.units}, tc.rate, ""); v.State != "unknown" || v.Reason != tc.reason || v.AmountUSD != nil {
			t.Errorf("%s: %+v", name, v)
		}
	}
	if v := EvaluateUsage(UsageEvent{Status: 500, MediaUnits: str("1")}, image, ""); v.Reason != "non_success_response" {
		t.Fatal("failed media answer priced", v.Reason)
	}
}
