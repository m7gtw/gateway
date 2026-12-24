package gateway

import (
	"math/big"
	"strings"
)

// All accepted rates and quantities are finite decimals. Count denominator
// factors rather than rounding a float or choosing a display precision.
func exactQuoteDecimal(value *big.Rat) string {
	denominator := new(big.Int).Set(value.Denom())
	two, five := big.NewInt(2), big.NewInt(5)
	remainder := new(big.Int)
	powers := []int{0, 0}
	for i, factor := range []*big.Int{two, five} {
		for {
			remainder.Mod(denominator, factor)
			if remainder.Sign() != 0 {
				break
			}
			denominator.Quo(denominator, factor)
			powers[i]++
		}
	}
	if denominator.Cmp(big.NewInt(1)) != 0 {
		return ""
	}
	result := value.FloatString(max(powers[0], powers[1]))
	if strings.Contains(result, ".") {
		result = strings.TrimRight(strings.TrimRight(result, "0"), ".")
	}
	return result
}

func calculateAdvisoryQuote(quote *advisoryCostQuote, input costEstimateRequest) {
	quote.RequestsPerDay = "1"
	if input.RequestsPerDay != nil {
		quote.RequestsPerDay = *input.RequestsPerDay
	}
	defer func() {
		subtotal := quote.KnownSubtotalUSD
		if quote.TotalUSD != nil {
			subtotal = quote.TotalUSD
		}
		if subtotal == nil {
			return
		}
		amount, _ := new(big.Rat).SetString(*subtotal)
		requests, _ := new(big.Rat).SetString(quote.RequestsPerDay)
		daily := new(big.Rat).Mul(amount, requests)
		dailyText := exactQuoteDecimal(daily)
		thirtyText := exactQuoteDecimal(new(big.Rat).Mul(daily, big.NewRat(30, 1)))
		if quote.KnownSubtotalUSD != nil {
			quote.KnownDailySubtotalUSD = &dailyText
			quote.KnownThirtyDaySubtotalUSD = &thirtyText
		}
		if quote.TotalUSD != nil {
			quote.DailyUSD = &dailyText
			quote.ThirtyDayUSD = &thirtyText
		}
	}()
	if input.Quantity != nil {
		q, _ := new(big.Rat).SetString(*input.Quantity)
		quote.Quantity = exactQuoteDecimal(q)
	} else {
		quote.InputTokens, quote.OutputTokens = "0", "0"
		if input.InputTokens != nil {
			quote.InputTokens = *input.InputTokens
		}
		if input.OutputTokens != nil {
			quote.OutputTokens = *input.OutputTokens
		}
	}
	if quote.Status == "unknown" || quote.Status == "conflict" {
		return
	}
	subtotal := new(big.Rat)
	missing, covered := false, false
	add := func(quantity, rate string, divisor int64) {
		q, ok := new(big.Rat).SetString(quantity)
		if !ok || q.Sign() < 0 {
			missing = true
			return
		}
		if q.Sign() == 0 {
			covered = true
			return
		}
		price, ok := new(big.Rat).SetString(rate)
		if !ok || price.Sign() < 0 {
			missing = true
			return
		}
		amount := new(big.Rat).Mul(q, price)
		amount.Quo(amount, new(big.Rat).SetInt64(divisor))
		subtotal.Add(subtotal, amount)
		covered = true
	}
	if input.Quantity != nil {
		add(quote.Quantity, quote.UnitPrice, 1)
	} else {
		add(quote.InputTokens, quote.InputPerMillion, 1000000)
		add(quote.OutputTokens, quote.OutputPerMillion, 1000000)
	}
	if covered && quote.Status != "estimated" {
		amount := exactQuoteDecimal(subtotal)
		quote.KnownSubtotalUSD = &amount
	}
	if missing {
		quote.Status = "partial"
		quote.Reason = "partial_published_rates"
		quote.Warnings = append(quote.Warnings, "unpriced_requested_quantities")
		return
	}
	if !covered {
		quote.Status = "unknown"
		quote.Reason = "requested_quantities_unpriced"
		return
	}
	if quote.Status == "estimated" {
		amount := exactQuoteDecimal(subtotal)
		quote.TotalUSD = &amount
		return
	}
	quote.Status = "available"
	quote.Reason = ""
	quote.TotalUSD = quote.KnownSubtotalUSD
}
