package config

import (
	"fmt"
	"math/big"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// UnitCount is an integer number of millionths of a declared physical/billing
// unit. It is never a token count. Currency remains exact 1e-12 USD units.
var quotaVariant = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,127}$`)

func ValidQuotaUnit(unit string) bool {
	switch unit {
	case "image", "audio_second", "video_second", "rerank_search":
		return true
	}
	return false
}
func ValidateQuotaRateUnit(rate QuotaRate) error {
	if rate.Unit == "" {
		if rate.UnitUSD != "" || rate.Variant != "" {
			return fmt.Errorf("unit price/variant requires an explicit physical unit")
		}
		return nil
	}
	if !ValidQuotaUnit(rate.Unit) || !quotaVariant.MatchString(rate.Variant) {
		return fmt.Errorf("quota unit/variant must be explicit canonical billing profile")
	}
	if rate.InputUSDPerMillion != "" && rate.InputUSDPerMillion != "0" || rate.OutputUSDPerMillion != "" && rate.OutputUSDPerMillion != "0" || rate.AudioInputUSDPerMillion != "" || rate.AudioOutputUSDPerMillion != "" || rate.CacheReadUSDPerMillion != "" || rate.CacheWriteUSDPerMillion != "" || rate.CacheWrite1hUSDPerMillion != "" || rate.LongContext != nil || rate.ImageInputTokens != 0 || rate.MaxImages != 0 || rate.ImageURLs || rate.ImageFloor != "" || rate.Reasoning || rate.ImageInputUSDPerMillion != "" || rate.ImageOutputUSDPerMillion != "" || rate.ImageOutputTokens != 0 {
		return fmt.Errorf("physical units cannot also price text tokens")
	}
	units, err := QuotaDecimalUnits(rate.UnitUSD)
	if err != nil || units > 10_000_000_000_000_000 {
		return fmt.Errorf("unit_usd must be bounded decimal USD per physical unit")
	}
	return nil
}
func QuotaRateCost(rate QuotaRate, input, output int64, unit string, count int64) (int64, error) {
	return QuotaMeasuredCost(rate, QuotaTokens{Input: input, Output: output}, unit, count)
}

// QuotaMeasuredCost prices a measurement: tokens by category, or a count
// of physical units.
func QuotaMeasuredCost(rate QuotaRate, t QuotaTokens, unit string, count int64) (int64, error) {
	if rate.Unit == "" && unit == "" {
		return QuotaTokenCost(rate, t)
	}
	input, output := t.Input, t.Output
	if t.CacheRead != 0 || t.CacheWrite != 0 || t.CacheWrite1h != 0 {
		return 0, fmt.Errorf("physical measurement cannot carry token categories")
	}
	if err := ValidateQuotaRateUnit(rate); err != nil {
		return 0, err
	}
	if !ValidQuotaUnit(unit) || rate.Unit != unit || count < 0 || count > 1_000_000_000_000 || input != 0 || output != 0 {
		return 0, fmt.Errorf("physical measurement does not match approved quota rate")
	}
	price, err := QuotaDecimalUnits(rate.UnitUSD)
	if err != nil {
		return 0, err
	}
	// Prices have at most six fractional digits, so this division is exact even
	// for sub-second measurements; no float or silent rounding is involved.
	total := new(big.Int).Mul(big.NewInt(price/1_000_000), big.NewInt(count))
	if !total.IsInt64() {
		return 0, fmt.Errorf("physical measurement cost overflow")
	}
	return total.Int64(), nil
}
