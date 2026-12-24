package config

import (
	"fmt"
	"math/big"
)

// QuotaRealtimeTokens is the usage of one realtime response, split by the
// categories the provider prices differently. Cached input tokens are part
// of TextInput and AudioInput and are charged at the full rate: a discount
// the gateway cannot price exactly is never assumed.
type QuotaRealtimeTokens struct {
	TextInput, AudioInput, TextOutput, AudioOutput int64
}

// QuotaRateHasAudio says the approved rate prices realtime audio tokens.
func QuotaRateHasAudio(rate QuotaRate) bool {
	return rate.Unit == "" && rate.AudioInputUSDPerMillion != "" && rate.AudioOutputUSDPerMillion != ""
}

// QuotaRealtimeCost prices a realtime response category by category. Audio
// tokens without an approved audio price cannot be priced: the caller keeps
// the reservation held instead of charging them as text.
func QuotaRealtimeCost(rate QuotaRate, t QuotaRealtimeTokens) (int64, error) {
	if rate.Unit != "" {
		return 0, fmt.Errorf("physical unit rate cannot price realtime tokens")
	}
	for _, n := range []int64{t.TextInput, t.AudioInput, t.TextOutput, t.AudioOutput} {
		if n < 0 || n > 100_000_000 {
			return 0, fmt.Errorf("token count outside quota profile")
		}
	}
	input := t.TextInput + t.AudioInput
	if t.AudioInput > 0 || t.AudioOutput > 0 {
		if rate.LongContext != nil && input > rate.LongContext.ThresholdTokens {
			return 0, fmt.Errorf("long-context audio tokens require approved long-context audio rates")
		}
		if !QuotaRateHasAudio(rate) {
			return 0, fmt.Errorf("audio tokens require approved audio rates")
		}
	}
	tier := rate.tierFor(input)
	total := new(big.Int)
	for _, part := range []struct {
		price  string
		tokens int64
	}{{tier.input, t.TextInput}, {tier.output, t.TextOutput}, {rate.AudioInputUSDPerMillion, t.AudioInput}, {rate.AudioOutputUSDPerMillion, t.AudioOutput}} {
		if part.tokens == 0 {
			continue
		}
		units, err := QuotaDecimalUnits(part.price)
		if err != nil {
			return 0, err
		}
		total.Add(total, new(big.Int).Mul(big.NewInt(units/1_000_000), big.NewInt(part.tokens)))
	}
	if !total.IsInt64() {
		return 0, fmt.Errorf("cost overflow")
	}
	return total.Int64(), nil
}

// QuotaRealtimeReserveCost prices a realtime reservation before the split
// is known: every input token at the higher of the text and audio input
// prices, including the long-context text prices when the input bound
// crosses the threshold. It takes the maximum separately by direction.
func QuotaRealtimeReserveCost(rate QuotaRate, input, output int64) (int64, error) {
	highest := rate
	highest.LongContext = nil
	tier := rate.tierFor(input)
	audioApproved := QuotaRateHasAudio(rate)
	for _, direction := range []struct {
		target      *string
		long, audio string
	}{
		{&highest.InputUSDPerMillion, tier.input, rate.AudioInputUSDPerMillion},
		{&highest.OutputUSDPerMillion, tier.output, rate.AudioOutputUSDPerMillion},
	} {
		best, err := QuotaDecimalUnits(*direction.target)
		if err != nil {
			return 0, err
		}
		candidates := []string{direction.long, direction.audio}
		if !audioApproved {
			candidates = candidates[:1]
		}
		for _, price := range candidates {
			if price == *direction.target {
				continue
			}
			units, err := QuotaDecimalUnits(price)
			if err != nil {
				return 0, err
			}
			if units > best {
				*direction.target, best = price, units
			}
		}
	}
	return QuotaCost(highest, input, output)
}
