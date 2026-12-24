package usagerepo

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"math/big"
)

var valuationDecimal = lazyregexp.New(`^[0-9]{1,24}(?:\.[0-9]{1,18})?$`)
var valuationEventID = lazyregexp.New(`^[a-f0-9]{32}$`)

func rateAmount(rate string, tokens *int64) *string {
	if tokens == nil || *tokens < 0 || !valuationDecimal.MatchString(rate) {
		return nil
	}
	r, ok := new(big.Rat).SetString(rate)
	if !ok {
		return nil
	}
	r.Mul(r, new(big.Rat).SetInt64(*tokens)).Quo(r, big.NewRat(1000000, 1))
	// Rates have <=18 decimals. Division by 1M needs <=24 exact decimals.
	value := r.FloatString(24)
	return &value
}

// EvaluateUsage values usage with exact evidence and the compiled fallback.
func EvaluateUsage(e UsageEvent, rate *RateSnapshot, ineligible string) UsageValuation {
	return EvaluateUsageWithEvidence(e, rate, ineligible, EstimateEvidence{ProviderID: e.Provider, ModelID: e.Model})
}

// FillNative sets the amount in the provider's own currency from the USD
// amount and the rate the snapshot froze, when its prices were converted.
// The USD prices were rounded at 18 decimals from the native ones,
// so 12 decimals of the native amount are exact.
func (v *UsageValuation) FillNative() {
	if v.AmountUSD == nil || v.Rate == nil || v.Rate.NativeCurrency == "" || !valuationDecimal.MatchString(v.Rate.NativePerUSD) {
		return
	}
	amount, ok1 := new(big.Rat).SetString(*v.AmountUSD)
	perUSD, ok2 := new(big.Rat).SetString(v.Rate.NativePerUSD)
	if ok1 && ok2 {
		native := amount.Mul(amount, perUSD).FloatString(12)
		v.NativeCurrency, v.NativeAmount = v.Rate.NativeCurrency, &native
	}
}

func evaluateUsage(e UsageEvent, rate *RateSnapshot, ineligible string) UsageValuation {
	v := UsageValuation{State: "unknown", Reason: ineligible, Rate: rate}
	if v.Reason != "" {
		return v
	}
	if e.Status < 200 || e.Status >= 300 {
		v.Reason = "non_success_response"
		return v
	}
	if rate == nil {
		v.Reason = "rate_unavailable"
		return v
	}
	if MediaUnits[rate.Unit] {
		return evaluateMedia(e, rate, v)
	}
	if rate.Unit == ImageTokenUnit {
		return evaluateImageTokens(e, rate, v)
	}
	if e.Tokens == nil && !config.StandardServiceTier(e.ServiceTier) && e.ServiceTier != rate.ServiceTier {
		// A reported tier needs the measurement that carries it or a
		// snapshot already selected for that tier by the serving path.
		v.Reason = "service_tier_unpriced"
		return v
	}
	estimated := false
	if e.Tokens != nil {
		// The tier the provider reported selects the price set.
		estimated = rate.ProvisionedEstimate(e.Tokens.ServiceTier)
		selected, reason := rate.ForServiceTier(e.Tokens.ServiceTier)
		if reason != "" {
			v.Reason = reason
			return v
		}
		rate = selected
		v.Rate = rate
	}
	if v.Reason = textRateReason(rate); v.Reason != "" {
		return v
	}
	if (e.InputTokens != nil && *e.InputTokens < 0) || (e.OutputTokens != nil && *e.OutputTokens < 0) {
		v.Reason = "invalid_counters"
		return v
	}
	if e.Tokens != nil {
		v = evaluateTokens(*e.Tokens, rate, v)
		if estimated && v.State == "known" {
			// Provisioned throughput at the standard price.
			v.Reason = "provisioned_estimated"
		}
		return v
	}
	if rate.LongContext != nil && e.InputTokens == nil && e.OutputTokens != nil {
		// The output price depends on the input count.
		v.State, v.Reason = "partial", "partial_counters"
		return v
	}
	var input int64
	if e.InputTokens != nil {
		input = *e.InputTokens
	}
	prices, reason := rate.TokenPricesForInput(input)
	if reason != "" {
		v.Reason = reason
		return v
	}
	v.InputAmountUSD = rateAmount(prices.Input, e.InputTokens)
	v.OutputAmountUSD = rateAmount(prices.Output, e.OutputTokens)
	if v.InputAmountUSD == nil && v.OutputAmountUSD == nil {
		v.Reason = "usage_unreported"
		return v
	}
	if v.InputAmountUSD == nil || v.OutputAmountUSD == nil {
		v.State = "partial"
		v.Reason = "partial_counters"
		return v
	}
	a, _ := new(big.Rat).SetString(*v.InputAmountUSD)
	b, _ := new(big.Rat).SetString(*v.OutputAmountUSD)
	total := a.Add(a, b)
	adjusted := adjustCost(total, rate)
	amount := adjusted.FloatString(24)
	v.State, v.Reason, v.AmountUSD = "known", "text_token_estimate", &amount
	if adjusted.Cmp(total) != 0 {
		base := total.FloatString(24)
		v.BaseAmountUSD = &base
	}
	return v
}

// evaluateTokens prices a measurement split by category, in the tier its
// input falls in: cache reads and writes at their published prices, the
// rest of the input at the input price. A category without a published
// price leaves the event unknown, never priced as plain input.
func evaluateTokens(t config.QuotaTokens, rate *RateSnapshot, v UsageValuation) UsageValuation {
	if !t.Valid() {
		v.Reason = "invalid_counters"
		return v
	}
	prices, reason := rate.TokenPricesForInput(t.Input)
	if reason != "" {
		v.Reason = reason
		return v
	}
	inputTotal, out, reason := prices.amounts(TokenCounts{Input: t.Input, Output: t.Output, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite, CacheWrite1h: t.CacheWrite1h, Media: t.Media})
	if reason != "" {
		v.Reason = reason
		return v
	}
	in, outputAmount := inputTotal.FloatString(24), out.FloatString(24)
	v.InputAmountUSD, v.OutputAmountUSD = &in, &outputAmount
	total := new(big.Rat).Add(inputTotal, out)
	adjusted := adjustCost(total, rate)
	amount := adjusted.FloatString(24)
	v.State, v.Reason, v.AmountUSD = "known", "text_token_estimate", &amount
	if t.Media.Any() {
		// Media tokens priced by modality.
		v.Reason = "media_token_estimate"
	}
	if adjusted.Cmp(total) != 0 {
		base := total.FloatString(24)
		v.BaseAmountUSD = &base
	}
	return v
}

// TokenCounts is a token count split by the categories a rate prices
// apart. Input counts every input token, cache reads and writes included,
// as config.QuotaTokens does; unlike it, it is not bounded to one request,
// so it can hold the sums of requests billed at one price set.
type TokenCounts struct {
	Input, Output, CacheRead, CacheWrite, CacheWrite1h int64
	// Media is the part of Input and Output in another modality,
	// each at its own price.
	Media config.QuotaMediaTokens
}

// TokenPrices is the price set, in USD per million tokens, that bills a
// request: one service tier, on one side of the long-context threshold.
// The media prices are empty unless the standard text tier publishes them.
type TokenPrices struct {
	Input, Output, CacheRead, CacheWrite, CacheWrite1h           string
	ImageInput, ImageOutput, AudioInput, AudioOutput, VideoInput string
}

// PricesCacheWrites says the set publishes a price for cache writes, so a
// request whose write counters are unknown cannot be valued with it.
func (p TokenPrices) PricesCacheWrites() bool {
	return p.CacheWrite != "" || p.CacheWrite1h != ""
}

// AboveLongContext says a request with this many input tokens (cache
// reads and writes included) is billed at the long-context tier: strictly
// above the threshold, as every text valuation decides it.
func (r *RateSnapshot) AboveLongContext(input int64) bool {
	return r.LongContext != nil && input > r.LongContext.ThresholdTokens
}

// TokenPricesForInput selects prices for the whole input after the service
// tier has been selected.
func (r *RateSnapshot) TokenPricesForInput(input int64) (TokenPrices, string) {
	return r.longContextPrices(r.AboveLongContext(input))
}

// longContextPrices is the price set of a snapshot whose service tier is
// already selected: its long-context tier for a request above the
// threshold, which then bills the whole request, input, output, cache reads
// and writes alike.
func (r *RateSnapshot) longContextPrices(long bool) (TokenPrices, string) {
	if !long {
		return TokenPrices{Input: r.InputPerMillion, Output: r.OutputPerMillion, CacheRead: r.CacheReadPerMillion, CacheWrite: r.CacheWritePerMillion, CacheWrite1h: r.CacheWrite1hPerMillion, ImageInput: r.ImageInputPerMillion, ImageOutput: r.ImageOutputPerMillion, AudioInput: r.AudioInputPerMillion, AudioOutput: r.AudioOutputPerMillion, VideoInput: r.VideoInputPerMillion}, ""
	}
	l := r.LongContext
	if l == nil || l.InputPerMillion == "" || l.OutputPerMillion == "" {
		// A service tier without its own long-context price.
		return TokenPrices{}, "service_tier_long_context_unpriced"
	}
	// The long-context tier carries no media prices: media tokens above
	// the threshold stay unknown.
	return TokenPrices{Input: l.InputPerMillion, Output: l.OutputPerMillion, CacheRead: l.CacheReadPerMillion, CacheWrite: l.CacheWritePerMillion, CacheWrite1h: l.CacheWrite1hPerMillion}, ""
}

// amounts prices c category by category: the input that is neither a
// cache read nor a write at the input price, each cache category at its
// own price, the output at the output price. A category with tokens and no
// price is unknown, never priced as plain input.
func (p TokenPrices) amounts(c TokenCounts) (*big.Rat, *big.Rat, string) {
	m := c.Media
	for _, n := range []int64{c.Input, c.Output, c.CacheRead, c.CacheWrite, c.CacheWrite1h, m.InputAudio, m.InputImage, m.InputVideo, m.OutputImage, m.OutputAudio} {
		if n < 0 {
			return nil, nil, "invalid_counters"
		}
	}
	mediaInput, mediaOutput := m.InputAudio+m.InputImage+m.InputVideo, m.OutputImage+m.OutputAudio
	if c.CacheRead > c.Input || c.CacheWrite > c.Input-c.CacheRead || c.CacheWrite1h > c.Input-c.CacheRead-c.CacheWrite || mediaInput > c.Input-c.CacheRead-c.CacheWrite-c.CacheWrite1h || mediaOutput > c.Output {
		return nil, nil, "invalid_counters"
	}
	// unpriced is the reason a category with tokens and no price leaves
	// the cost unknown; it is never priced at another category's rate.
	type part struct {
		price    string
		tokens   int64
		unpriced string
	}
	sum := func(parts ...part) (*big.Rat, string) {
		total := new(big.Rat)
		for _, part := range parts {
			if part.tokens == 0 {
				continue
			}
			amount := rateAmount(part.price, &part.tokens)
			if amount == nil {
				return nil, part.unpriced
			}
			a, _ := new(big.Rat).SetString(*amount)
			total.Add(total, a)
		}
		return total, ""
	}
	inputTotal, reason := sum(part{p.Input, c.Input - c.CacheRead - c.CacheWrite - c.CacheWrite1h - mediaInput, "cache_price_unavailable"}, part{p.CacheRead, c.CacheRead, "cache_price_unavailable"}, part{p.CacheWrite, c.CacheWrite, "cache_price_unavailable"}, part{p.CacheWrite1h, c.CacheWrite1h, "cache_price_unavailable"},
		part{p.AudioInput, m.InputAudio, "media_token_unpriced"}, part{p.ImageInput, m.InputImage, "media_token_unpriced"}, part{p.VideoInput, m.InputVideo, "media_token_unpriced"})
	if reason != "" {
		return nil, nil, reason
	}
	// The output price is required even for zero output tokens, as before.
	if rateAmount(p.Output, &c.Output) == nil {
		return nil, nil, "unsupported_rate"
	}
	out, reason := sum(part{p.Output, c.Output - mediaOutput, "unsupported_rate"}, part{p.ImageOutput, m.OutputImage, "media_token_unpriced"}, part{p.AudioOutput, m.OutputAudio, "media_token_unpriced"})
	if reason != "" {
		return nil, nil, reason
	}
	return inputTotal, out, ""
}

// textRateReason is why a snapshot cannot price text tokens, empty when
// it can.
func textRateReason(rate *RateSnapshot) string {
	if rate.Currency != "USD" || rate.Unit != "per_million_text_tokens" || !valuationDecimal.MatchString(rate.InputPerMillion) || !valuationDecimal.MatchString(rate.OutputPerMillion) {
		return "unsupported_rate"
	}
	return ""
}

// SelectTokenPrices is the price set that bills an answer the provider
// reported serving in tier, on the given side of the long-context
// threshold: the same selection EvaluateUsage makes for one request. A tier
// the rate does not price, or prices without a long-context price above
// the threshold, yields the reason the cost stays unknown; it is never
// valued at the standard price.
func SelectTokenPrices(rate *RateSnapshot, tier string, long bool) (TokenPrices, string) {
	if rate == nil {
		return TokenPrices{}, "rate_unavailable"
	}
	// Unpriced provisioned throughput selects the standard price, as
	// EvaluateUsage values it (an estimate).
	selected, reason := rate.ForServiceTier(tier)
	if reason != "" {
		return TokenPrices{}, reason
	}
	if reason = textRateReason(selected); reason != "" {
		return TokenPrices{}, reason
	}
	return selected.longContextPrices(long)
}

// Value is the exact cost of c at these prices, before any discount or
// margin, with the reason it is unknown otherwise. Because the price set
// is fixed, the cost of summed counts is the sum of their costs.
func (p TokenPrices) Value(c TokenCounts) (*big.Rat, string) {
	in, out, reason := p.amounts(c)
	if reason != "" {
		return nil, reason
	}
	return in.Add(in, out), ""
}

// ApprovedRateSnapshot translates an approved quota rate into request
// valuation units. Its service tiers carry no long-context price of their
// own, so an unpriced long-context tier remains subject to the estimate ladder.
func ApprovedRateSnapshot(r config.QuotaRate) *RateSnapshot {
	s := &RateSnapshot{ProviderID: r.ProviderID, ModelID: r.Model, Connection: r.Connection, Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: r.InputUSDPerMillion, OutputPerMillion: r.OutputUSDPerMillion, Source: "approved_rate", CacheReadPerMillion: r.CacheReadUSDPerMillion, CacheWritePerMillion: r.CacheWriteUSDPerMillion, CacheWrite1hPerMillion: r.CacheWrite1hUSDPerMillion, AudioInputPerMillion: r.AudioInputUSDPerMillion, AudioOutputPerMillion: r.AudioOutputUSDPerMillion}
	switch r.Unit {
	case "image", "audio_second", "video_second":
		s.Unit, s.UnitPrice = "per_"+r.Unit, r.UnitUSD
	case "":
		if config.QuotaRateHasImageTokens(r) {
			s.Unit = ImageTokenUnit
			s.ImageInputPerMillion, s.ImageOutputPerMillion = r.ImageInputUSDPerMillion, r.ImageOutputUSDPerMillion
		}
	default:
		s.Unit, s.UnitPrice = r.Unit, r.UnitUSD
	}
	if l := r.LongContext; l != nil {
		s.LongContext = &RateSnapshotLongTier{ThresholdTokens: l.ThresholdTokens, InputPerMillion: l.InputUSDPerMillion, OutputPerMillion: l.OutputUSDPerMillion, CacheReadPerMillion: l.CacheReadUSDPerMillion, CacheWritePerMillion: l.CacheWriteUSDPerMillion, CacheWrite1hPerMillion: l.CacheWrite1hUSDPerMillion}
	}
	if len(r.ServiceTiers) > 0 {
		s.ServiceTiers = map[string]RateSnapshotServiceTier{}
		for name, t := range r.ServiceTiers {
			s.ServiceTiers[name] = RateSnapshotServiceTier{InputPerMillion: t.InputUSDPerMillion, OutputPerMillion: t.OutputUSDPerMillion, CacheReadPerMillion: t.CacheReadUSDPerMillion, CacheWritePerMillion: t.CacheWriteUSDPerMillion, CacheWrite1hPerMillion: t.CacheWrite1hUSDPerMillion, Source: "approved_rate"}
		}
	}
	return s
}

// evaluateMedia prices a media answer by its counted units: the
// images returned, the characters spoken or the seconds transcribed. With no
// count the cost stays unknown, never zero.
func evaluateMedia(e UsageEvent, rate *RateSnapshot, v UsageValuation) UsageValuation {
	if rate.Currency != "USD" || !valuationDecimal.MatchString(rate.UnitPrice) {
		v.Reason = "unsupported_rate"
		return v
	}
	if e.MediaUnits == nil {
		v.Reason = "usage_unreported"
		return v
	}
	units, ok := new(big.Rat).SetString(*e.MediaUnits)
	if !ok || units.Sign() < 0 || !valuationDecimal.MatchString(*e.MediaUnits) {
		v.Reason = "invalid_counters"
		return v
	}
	price, _ := new(big.Rat).SetString(rate.UnitPrice)
	total := new(big.Rat).Mul(price, units)
	base := total.FloatString(24)
	if rate.Unit == "per_image" || rate.Unit == "per_video_second" {
		v.OutputAmountUSD = &base
	} else {
		v.InputAmountUSD = &base
	}
	adjusted := adjustCost(total, rate)
	amount := adjusted.FloatString(24)
	v.State, v.Reason, v.AmountUSD = "known", "media_unit_estimate", &amount
	if adjusted.Cmp(total) != 0 {
		v.BaseAmountUSD = &base
	}
	return v
}

// evaluateImageTokens prices a GPT Image answer by its reported usage:
// text input at the text input price, image input at the image
// input price, image output at the image output price and text output at
// the text output price. A category with tokens and no published price, or
// an output the answer does not split while text output has its own price,
// leaves the cost unknown, never priced at another category's rate.
func evaluateImageTokens(e UsageEvent, rate *RateSnapshot, v UsageValuation) UsageValuation {
	if rate.Currency != "USD" || !valuationDecimal.MatchString(rate.InputPerMillion) || !valuationDecimal.MatchString(rate.ImageInputPerMillion) || !valuationDecimal.MatchString(rate.ImageOutputPerMillion) || rate.OutputPerMillion != "" && !valuationDecimal.MatchString(rate.OutputPerMillion) {
		v.Reason = "unsupported_rate"
		return v
	}
	t := e.ImageTokens
	if t == nil {
		v.Reason = "usage_unreported"
		return v
	}
	if t.TextInput < 0 || t.ImageInput < 0 || t.TextOutput < 0 || t.ImageOutput < 0 || !t.OutputSplit && t.TextOutput != 0 {
		v.Reason = "invalid_counters"
		return v
	}
	if !t.OutputSplit && rate.OutputPerMillion != "" {
		// Text output has its own price and the answer does not say how
		// much of its output was text.
		v.Reason = "image_output_split_unreported"
		return v
	}
	if t.TextOutput > 0 && rate.OutputPerMillion == "" {
		v.Reason = "text_output_unpriced"
		return v
	}
	type part struct {
		price  string
		tokens int64
	}
	sum := func(parts ...part) *big.Rat {
		total := new(big.Rat)
		for _, p := range parts {
			if p.tokens == 0 {
				continue
			}
			amount := rateAmount(p.price, &p.tokens)
			a, _ := new(big.Rat).SetString(*amount)
			total.Add(total, a)
		}
		return total
	}
	input := sum(part{rate.InputPerMillion, t.TextInput}, part{rate.ImageInputPerMillion, t.ImageInput})
	output := sum(part{rate.ImageOutputPerMillion, t.ImageOutput}, part{rate.OutputPerMillion, t.TextOutput})
	in, out := input.FloatString(24), output.FloatString(24)
	v.InputAmountUSD, v.OutputAmountUSD = &in, &out
	total := new(big.Rat).Add(input, output)
	adjusted := adjustCost(total, rate)
	amount := adjusted.FloatString(24)
	v.State, v.Reason, v.AmountUSD = "known", "image_token_estimate", &amount
	if adjusted.Cmp(total) != 0 {
		base := total.FloatString(24)
		v.BaseAmountUSD = &base
	}
	return v
}

// adjustCost applies the discount first and then the margin: $1.00 with 5% off and a 10% margin is $1.045; a fixed fee is added
// once per request.
func adjustCost(base *big.Rat, rate *RateSnapshot) *big.Rat {
	out := new(big.Rat).Set(base)
	rat := func(s string) *big.Rat {
		r, ok := new(big.Rat).SetString(s)
		if !ok {
			return new(big.Rat)
		}
		return r
	}
	if rate.DiscountPercent != "" {
		out.Mul(out, new(big.Rat).Sub(big.NewRat(1, 1), rat(rate.DiscountPercent)))
	}
	if rate.MarginPercent != "" {
		out.Mul(out, new(big.Rat).Add(big.NewRat(1, 1), rat(rate.MarginPercent)))
	}
	if rate.MarginFixedUSD != "" {
		out.Add(out, rat(rate.MarginFixedUSD))
	}
	return out
}
