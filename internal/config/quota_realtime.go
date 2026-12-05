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
	if (t.AudioInput > 0 || t.AudioOutput > 0) && !QuotaRateHasAudio(rate) {
		return 0, fmt.Errorf("audio tokens require approved audio rates")
	}
	total := new(big.Int)
	for _, part := range []struct {
		price  string
		tokens int64
	}{{rate.InputUSDPerMillion, t.TextInput}, {rate.OutputUSDPerMillion, t.TextOutput}, {rate.AudioInputUSDPerMillion, t.AudioInput}, {rate.AudioOutputUSDPerMillion, t.AudioOutput}} {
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
// prices, every output token at the higher of the output prices, so the
// reservation is never below what any mix of the two would cost.
func QuotaRealtimeReserveCost(rate QuotaRate, input, output int64) (int64, error) {
	highest := rate
	if QuotaRateHasAudio(rate) {
		for _, pair := range []struct {
			target *string
			audio  string
		}{{&highest.InputUSDPerMillion, rate.AudioInputUSDPerMillion}, {&highest.OutputUSDPerMillion, rate.AudioOutputUSDPerMillion}} {
			text, err := QuotaDecimalUnits(*pair.target)
			if err != nil {
				return 0, err
			}
			audio, err := QuotaDecimalUnits(pair.audio)
			if err != nil {
				return 0, err
			}
			if audio > text {
				*pair.target = pair.audio
			}
		}
	}
	return QuotaCost(highest, input, output)
}
