package config

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRealtimeConfigDefaultsAndBounds(t *testing.T) {
	var zero RealtimeConfig
	if zero.Validate() != nil || zero.SessionCeiling() != 30*time.Minute || zero.SessionLimit("k") != DefaultRealtimeSessionsPerKey || zero.MaxOutputTokens() != DefaultRealtimeMaxOutputTokens {
		t.Fatal("defaults")
	}
	r := RealtimeConfig{MaxSession: "2h", MaxSessionsPerKey: 5, KeySessionLimits: map[string]int{"big": 50}, DefaultMaxOutputTokens: 8000}
	if r.Validate() != nil || r.SessionCeiling() != 2*time.Hour || r.SessionLimit("k") != 5 || r.SessionLimit("big") != 50 || r.MaxOutputTokens() != 8000 {
		t.Fatal("configured values")
	}
	for name, bad := range map[string]RealtimeConfig{
		"short session":    {MaxSession: "30s"},
		"long session":     {MaxSession: "25h"},
		"not a duration":   {MaxSession: "soon"},
		"negative limit":   {MaxSessionsPerKey: -1},
		"huge limit":       {MaxSessionsPerKey: 100_001},
		"zero key limit":   {KeySessionLimits: map[string]int{"k": 0}},
		"empty key":        {KeySessionLimits: map[string]int{"": 1}},
		"long key":         {KeySessionLimits: map[string]int{strings.Repeat("k", 257): 1}},
		"negative output":  {DefaultMaxOutputTokens: -1},
		"output too large": {DefaultMaxOutputTokens: 100_001},
	} {
		if bad.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	many := map[string]int{}
	for i := range 1025 {
		many["k"+strconv.Itoa(i)] = 1
	}
	if (RealtimeConfig{KeySessionLimits: many}).Validate() == nil {
		t.Error("unbounded key overrides accepted")
	}
}

func TestQuotaRateAudioPrices(t *testing.T) {
	base := QuotaRate{ProviderID: "openai", Model: "rt", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "4", OutputUSDPerMillion: "16", Revision: "rev-1"}
	withAudio := base
	withAudio.AudioInputUSDPerMillion, withAudio.AudioOutputUSDPerMillion = "32", "64"
	if ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{withAudio}}) != nil || ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{base}}) != nil {
		t.Fatal("valid rates refused")
	}
	half := base
	half.AudioInputUSDPerMillion = "32"
	bad := withAudio
	bad.AudioOutputUSDPerMillion = "-1"
	unit := QuotaRate{ProviderID: "openai", Model: "img", Connection: strings.Repeat("a", 64), Unit: "image", Variant: "std", UnitUSD: "0.04", AudioInputUSDPerMillion: "1", AudioOutputUSDPerMillion: "1", Revision: "rev-1"}
	for name, r := range map[string]QuotaRate{"one audio price": half, "invalid audio price": bad, "audio on a unit rate": unit} {
		if ValidateQuotaConfig(QuotaConfig{Rates: []QuotaRate{r}}) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// Category pricing, in 1e-12 USD.
	cost, err := QuotaRealtimeCost(withAudio, QuotaRealtimeTokens{TextInput: 30, AudioInput: 70, TextOutput: 20, AudioOutput: 60})
	if err != nil || cost != 6_520_000_000 {
		t.Fatal(cost, err)
	}
	if _, err = QuotaRealtimeCost(base, QuotaRealtimeTokens{AudioInput: 1}); err == nil {
		t.Fatal("audio priced without an audio rate")
	}
	if cost, err = QuotaRealtimeCost(base, QuotaRealtimeTokens{TextInput: 10, TextOutput: 10}); err != nil || cost != 200_000_000 {
		t.Fatal(cost, err)
	}
	if _, err = QuotaRealtimeCost(withAudio, QuotaRealtimeTokens{TextInput: -1}); err == nil {
		t.Fatal("negative tokens priced")
	}
	// The reservation takes the higher price of each direction.
	if cost, err = QuotaRealtimeReserveCost(withAudio, 100, 100); err != nil || cost != 100*32_000_000+100*64_000_000 {
		t.Fatal(cost, err)
	}
	textHigh := withAudio
	textHigh.InputUSDPerMillion = "50"
	if cost, err = QuotaRealtimeReserveCost(textHigh, 100, 100); err != nil || cost != 100*50_000_000+100*64_000_000 {
		t.Fatal(cost, err)
	}
	if cost, err = QuotaRealtimeReserveCost(base, 100, 100); err != nil || cost != 100*4_000_000+100*16_000_000 {
		t.Fatal(cost, err)
	}
	long := withAudio
	long.LongContext = &QuotaLongContext{ThresholdTokens: 100, InputUSDPerMillion: "10", OutputUSDPerMillion: "80"}
	if cost, err = QuotaRealtimeCost(long, QuotaRealtimeTokens{TextInput: 100, TextOutput: 5}); err != nil || cost != 480_000_000 {
		t.Fatal("at the threshold", cost, err)
	}
	if cost, err = QuotaRealtimeCost(long, QuotaRealtimeTokens{TextInput: 101, TextOutput: 5}); err != nil || cost != 1_410_000_000 {
		t.Fatal("long-context text", cost, err)
	}
	for _, usage := range []QuotaRealtimeTokens{{TextInput: 100, AudioInput: 1}, {TextInput: 101, AudioOutput: 1}} {
		if _, err = QuotaRealtimeCost(long, usage); err == nil {
			t.Fatal("long-context audio priced without an approved long-context audio rate")
		}
	}
	if cost, err = QuotaRealtimeReserveCost(long, 101, 5); err != nil || cost != 3_632_000_000 {
		t.Fatal("reservation must include both context tiers and audio", cost, err)
	}
}

func TestApplicationRealtimeGetterFallbackIsNotValidation(t *testing.T) {
	c := RealtimeConfig{MaxSession: "bad", MaxSessionsPerKey: -1, DefaultMaxOutputTokens: -1, KeySessionLimits: map[string]int{"declared": -2}}
	if c.SessionCeiling() != 30*time.Minute || c.SessionLimit("other") != 100 || c.SessionLimit("declared") != -2 || c.MaxOutputTokens() != 4096 || c.Validate() == nil {
		t.Fatal("getter/validation distinction lost")
	}
	for _, n := range []int{1, 100000} {
		if (RealtimeConfig{MaxSessionsPerKey: n, DefaultMaxOutputTokens: int64(n)}).Validate() != nil {
			t.Fatal("valid boundary")
		}
	}
	if (RealtimeConfig{KeySessionLimits: map[string]int{strings.Repeat("é", 128): 1}}).Validate() != nil || (RealtimeConfig{KeySessionLimits: map[string]int{strings.Repeat("é", 129): 1}}).Validate() == nil {
		t.Fatal("key bound must count UTF8 bytes")
	}
}
