package usagerepo

import (
	"math/big"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

const ValuationEstimated = "estimated"

// EstimateScope holds published base rates from one catalog relation.
type EstimateScope struct {
	Text       TokenPrices
	MediaUnits map[string]string
}

func (s *EstimateScope) AddRate(rate RateSnapshot) {
	if MediaUnits[rate.Unit] {
		if s.MediaUnits == nil {
			s.MediaUnits = make(map[string]string)
		}
		s.MediaUnits[rate.Unit] = MaxEstimatedRate(s.MediaUnits[rate.Unit], rate.UnitPrice)
		return
	}
	prices, _ := rate.longContextPrices(false)
	source := priceFields(&prices)
	for i, field := range priceFields(&s.Text) {
		*field = MaxEstimatedRate(*field, *source[i])
	}
}

var priceCategories = [...]string{"input", "output", "cache_read", "cache_write", "cache_write_1h", "image_input", "image_output", "audio_input", "audio_output", "video_input"}

func priceFields(p *TokenPrices) [len(priceCategories)]*string {
	return [len(priceCategories)]*string{&p.Input, &p.Output, &p.CacheRead, &p.CacheWrite, &p.CacheWrite1h, &p.ImageInput, &p.ImageOutput, &p.AudioInput, &p.AudioOutput, &p.VideoInput}
}

// EstimateEvidence is the immutable catalog evidence captured for this call.
// Scope slices hold at most one entry per eligible source.
type EstimateEvidence struct {
	SameModel, Family, Provider                                []*EstimateScope
	ProviderID, ModelID, MediaUnit                             string
	Connection, DiscountPercent, MarginPercent, MarginFixedUSD string
	Approved                                                   *RateSnapshot
	// MediaHint names unmeasured image input/output, audio input/output and video input.
	MediaHint [5]bool
}

func positivePrice(value string) *big.Rat {
	if !valuationDecimal.MatchString(value) {
		return nil
	}
	r, ok := new(big.Rat).SetString(value)
	if !ok || r.Sign() <= 0 {
		return nil
	}
	return r
}

func MaxEstimatedRate(a, b string) string {
	x, y := positivePrice(a), positivePrice(b)
	if y != nil && (x == nil || y.Cmp(x) > 0 || (y.Cmp(x) == 0 && b < a)) {
		return b
	}
	return a
}

func bestRate(scopes []*EstimateScope, field int, unit string) string {
	var best string
	for _, scope := range scopes {
		value := scope.MediaUnits[unit]
		if unit == "" {
			value = *priceFields(&scope.Text)[field]
		}
		best = MaxEstimatedRate(best, value)
	}
	return best
}

type estimateBasis struct {
	reason  string
	details []string
}

func (b *estimateBasis) add(reason, detail string) {
	if b.reason == "" {
		b.reason = reason
	}
	b.details = append(b.details, detail)
}

func (b estimateBasis) apply(v UsageValuation) UsageValuation {
	v.State, v.Reason, v.Basis = ValuationEstimated, b.reason, b.details
	return v
}

// fallbackRate checks catalog relations in order. Unit prices are only
// compared in the same unit, and base text prices only in the same direction.
func (e EstimateEvidence) fallbackRate(field int, unit string, b *estimateBasis) string {
	for _, step := range []struct {
		scopes   []*EstimateScope
		relation string
	}{{e.SameModel, "same_model"}, {e.Family, "same_family"}, {e.Provider, "same_provider"}} {
		if value := bestRate(step.scopes, field, unit); value != "" {
			category := unit
			if category == "" {
				category = priceCategories[field]
			}
			b.add(step.relation+"_price_estimate", category+" from "+step.relation+": "+value+" USD")
			return value
		}
	}
	return ""
}

func (e EstimateEvidence) estimateTokenPrices(rate *RateSnapshot, t config.QuotaTokens, missingModel bool, b *estimateBasis) (RateSnapshot, TokenPrices) {
	selected := RateSnapshot{ProviderID: e.ProviderID, ModelID: e.ModelID, Connection: e.Connection, Currency: "USD", Unit: "per_million_text_tokens", Source: "estimate", DiscountPercent: e.DiscountPercent, MarginPercent: e.MarginPercent, MarginFixedUSD: e.MarginFixedUSD}
	if rate != nil && rate.Currency == "USD" && (rate.Unit == selected.Unit || rate.Unit == ImageTokenUnit) && !missingModel {
		selected = *rate
	}
	base := TokenPrices{Input: selected.InputPerMillion, Output: selected.OutputPerMillion,
		CacheRead: selected.CacheReadPerMillion, CacheWrite: selected.CacheWritePerMillion, CacheWrite1h: selected.CacheWrite1hPerMillion,
		ImageInput: selected.ImageInputPerMillion, ImageOutput: selected.ImageOutputPerMillion,
		AudioInput: selected.AudioInputPerMillion, AudioOutput: selected.AudioOutputPerMillion, VideoInput: selected.VideoInputPerMillion}
	for i, field := range priceFields(&base) {
		if i < 2 && !valuationDecimal.MatchString(*field) {
			*field = e.fallbackRate(i, "", b)
		}
	}
	nearest := func(field, from string, price string) {
		b.add("nearest_field_estimate", field+" from "+from+": "+price+" USD/1M")
	}
	// A direction with no comparable publication can use the other direction
	// of the same token unit. Image-token directions first use their matching
	// image price when one is published.
	baseFields := priceFields(&base)
	for i, field := range baseFields[:2] {
		if *field != "" {
			continue
		}
		from := 1 - i
		if selected.Unit == ImageTokenUnit && *baseFields[5+i] != "" {
			from = 5 + i
		}
		if price := *baseFields[from]; valuationDecimal.MatchString(price) {
			*field = price
			nearest(priceCategories[i], priceCategories[from], price)
		}
	}
	if !config.StandardServiceTier(t.ServiceTier) && selected.ServiceTier != t.ServiceTier {
		var published TokenPrices
		tier, ok := selected.ServiceTiers[t.ServiceTier]
		if ok {
			base.ImageInput, base.ImageOutput, base.AudioInput, base.AudioOutput, base.VideoInput = "", "", "", "", ""
			published = TokenPrices{Input: tier.InputPerMillion, Output: tier.OutputPerMillion, CacheRead: tier.CacheReadPerMillion, CacheWrite: tier.CacheWritePerMillion, CacheWrite1h: tier.CacheWrite1hPerMillion}
			standardLong := selected.LongContext
			selected.LongContext = tier.LongContext
			if selected.LongContext == nil && standardLong != nil {
				selected.LongContext = &RateSnapshotLongTier{ThresholdTokens: standardLong.ThresholdTokens}
			}
		}
		for i, field := range baseFields[:5] {
			if value := *priceFields(&published)[i]; valuationDecimal.MatchString(value) {
				*field = value
			} else if *field != "" {
				nearest(t.ServiceTier+" "+priceCategories[i], "standard "+priceCategories[i], *field)
			}
		}
		selected.ServiceTier = t.ServiceTier
	}
	if long := selected.LongContext; long != nil && t.Input > long.ThresholdTokens {
		base.ImageInput, base.ImageOutput, base.AudioInput, base.AudioOutput, base.VideoInput = "", "", "", "", ""
		published := TokenPrices{Input: long.InputPerMillion, Output: long.OutputPerMillion, CacheRead: long.CacheReadPerMillion, CacheWrite: long.CacheWritePerMillion, CacheWrite1h: long.CacheWrite1hPerMillion}
		for i, field := range baseFields[:5] {
			if value := *priceFields(&published)[i]; valuationDecimal.MatchString(value) {
				*field = value
			} else if *field != "" {
				nearest("long_context "+priceCategories[i], "base "+priceCategories[i], *field)
			}
		}
	}
	m := t.Media
	counts := [...]int64{t.CacheRead, t.CacheWrite, t.CacheWrite1h, m.InputImage, m.OutputImage, m.InputAudio, m.OutputAudio, m.InputVideo}
	directions := [...]int{0, 0, 0, 0, 1, 0, 1, 0}
	fields := priceFields(&base)
	for i, count := range counts {
		if count > 0 && !valuationDecimal.MatchString(*fields[i+2]) {
			from := directions[i]
			*fields[i+2] = *fields[from]
			nearest(priceCategories[i+2], priceCategories[from], *fields[from])
		}
	}
	return selected, base
}

const DurableOutcomeIndeterminate = "durable_outcome_indeterminate"

func IndeterminateValuationReason(cause string) string {
	if cause == "" {
		return DurableOutcomeIndeterminate
	}
	return DurableOutcomeIndeterminate + ": " + cause
}

func IsIndeterminateValuation(reason string) bool {
	return reason == DurableOutcomeIndeterminate || strings.HasPrefix(reason, DurableOutcomeIndeterminate+": ")
}

// EvaluateUsageWithEvidence attempts the ordinary exact valuation first.
// Only an unresolved rate or measurement uses the catalog fallback ladder.
func EvaluateUsageWithEvidence(event UsageEvent, rate *RateSnapshot, reason string, evidence EstimateEvidence) UsageValuation {
	if reason == "" && rate != nil && rate.Unit == "per_million_text_tokens" && event.Tokens == nil &&
		event.CachedInputTokens != nil && *event.CachedInputTokens > 0 && rate.CacheReadPerMillion == "" {
		reason = "cache_price_unavailable"
	}
	uncertain := IsIndeterminateValuation(reason)
	v := evaluateUsage(event, rate, reason)
	if evidence.Approved != nil && (rate == nil || rate.ModelID == evidence.Approved.ModelID) && v.AmountUSD == nil {
		switch v.Reason {
		case "rate_unavailable", "unsupported_rate", "cache_price_unavailable", "service_tier_unpriced", "service_tier_long_context_unpriced", "media_token_unpriced":
			if approved := evaluateUsage(event, evidence.Approved, ""); approved.AmountUSD != nil && approved.Reason != "provisioned_estimated" {
				v = approved
			}
		}
	}
	switch {
	case v.AmountUSD != nil && v.Reason != "provisioned_estimated":
	case !uncertain && event.Status >= 300 && (RefusedBeforeWork(event.Status) || reason == "attempt_unobserved") && event.Tokens == nil && event.InputTokens == nil && event.OutputTokens == nil && event.MediaUnits == nil:
		zero := "0"
		v = UsageValuation{State: "known", Reason: "provider_error_not_billed", AmountUSD: &zero}
	default:
		if uncertain && evidence.Approved != nil && (rate == nil || !rate.Manual && rate.ModelID == evidence.Approved.ModelID) {
			rate = evidence.Approved
		}
		v = estimateUsage(event, rate, v.Reason, evidence)
	}
	v = composeModelParts(event, rate, v, evidence)
	v.FillNative()
	return v
}

func estimateUsage(event UsageEvent, rate *RateSnapshot, cause string, evidence EstimateEvidence) UsageValuation {
	basis := estimateBasis{}
	uncertain := IsIndeterminateValuation(cause) || cause == "attempt_outcome_unknown" ||
		cause == "provider_error_unproven" || cause == "answer_not_measured"
	if cause != "" {
		basis.details = append(basis.details, "Pricing or measurement evidence: "+cause)
		cause = strings.TrimPrefix(cause, DurableOutcomeIndeterminate+": ")
	}
	unit := evidence.MediaUnit
	if rate != nil && (MediaUnits[rate.Unit] || rate.Unit == ImageTokenUnit) {
		unit = rate.Unit
	}
	// A priced send may have run even when the gateway observed no countable
	// text or usage. Estimate the smallest input quantum and record the
	// assumption. Provider-reported zero counts remain evidence.
	if uncertain && event.InputTokens == nil && event.OutputTokens == nil && event.Tokens == nil &&
		event.ImageTokens == nil && event.EstimatedInput == 0 && event.EstimatedOutput == 0 && !MediaUnits[unit] {
		event.EstimatedInput = 1
		basis.add("token_count_estimate", "One input token assumed for the indeterminate send without observable text or usage")
	}
	if rate != nil && rate.Unit == ImageTokenUnit {
		if event.ImageTokens == nil {
			event.ImageTokens = &ImageTokens{TextInput: max(event.EstimatedInput, 0), TextOutput: max(event.EstimatedOutput, 0)}
			basis.add("token_count_estimate", "Text-token counts used for an image response without a usage report")
		}
		return estimateImageTokens(event, rate, evidence, basis)
	}
	if MediaUnits[unit] {
		return estimateMedia(event, rate, unit, evidence, basis, uncertain)
	}

	counts, measured := estimatedTokenCounts(event)
	if uncertain && !config.StandardServiceTier(event.EstimatedServiceTier) && counts.ServiceTier == event.EstimatedServiceTier {
		basis.details = append(basis.details, "Estimated service tier: "+counts.ServiceTier)
	}
	if !measured && event.InputTokens == nil && event.OutputTokens == nil && event.Tokens == nil && event.EstimatedInput == 0 && event.EstimatedOutput == 0 {
		return UsageValuation{State: "unknown", Reason: "usage_unreported", Rate: rate}
	}
	missingModel := rate == nil
	selected, prices := evidence.estimateTokenPrices(rate, counts, missingModel, &basis)
	if prices.Input == "" || prices.Output == "" {
		return UsageValuation{State: "unknown", Reason: "rate_unavailable"}
	}
	if !measured {
		basis.add("token_count_estimate", "token_count_estimate: counts used: "+strconv.FormatInt(counts.Input, 10)+" input, "+strconv.FormatInt(counts.Output, 10)+" output")
	}
	if cause == "media_usage_unreported" || event.Tokens == nil || !measured {
		m := evidence.MediaHint
		probe := counts
		probe.Media = config.QuotaMediaTokens{}
		hint := []*int64{&probe.Media.InputImage, &probe.Media.OutputImage, &probe.Media.InputAudio, &probe.Media.OutputAudio, &probe.Media.InputVideo}
		for i, asked := range m {
			if asked {
				*hint[i] = 1
			}
		}
		if probe.Media.Any() {
			_, media := evidence.estimateTokenPrices(rate, probe, missingModel, &basis)
			fields := priceFields(&media)
			for i, asked := range m {
				if !asked {
					continue
				}
				target := &prices.Input
				if i == 1 || i == 3 {
					target = &prices.Output
				}
				*target = MaxEstimatedRate(*target, *fields[i+5])
			}
			counts.Media = config.QuotaMediaTokens{}
			basis.add("media_token_estimate", "Unsplit totals priced at the highest applicable modality rate")
		}
	}
	if cause == "cache_usage_unreported" {
		// The split is unknown. Bill every eligible input token at the
		// most expensive possible cache rate or the plain input price.
		eligible := counts.Input - counts.Media.InputAudio - counts.Media.InputImage - counts.Media.InputVideo
		probe := counts
		probe.CacheRead, probe.CacheWrite, probe.CacheWrite1h = eligible, eligible, eligible
		_, all := evidence.estimateTokenPrices(rate, probe, missingModel, &basis)
		prices.Input = MaxEstimatedRate(prices.Input, MaxEstimatedRate(all.CacheRead, MaxEstimatedRate(all.CacheWrite, all.CacheWrite1h)))
		counts.CacheRead, counts.CacheWrite, counts.CacheWrite1h = 0, 0, 0
	}
	input, output, failure := prices.amounts(TokenCounts{Input: counts.Input, Output: counts.Output, CacheRead: counts.CacheRead, CacheWrite: counts.CacheWrite, CacheWrite1h: counts.CacheWrite1h, Media: counts.Media})
	if failure != "" {
		// Keep the bounded totals if a malformed category cannot be split.
		// Charge each direction at its highest possible category rate.
		inRate := MaxEstimatedRate(prices.Input, MaxEstimatedRate(prices.CacheRead, MaxEstimatedRate(prices.CacheWrite, prices.CacheWrite1h)))
		outRate := prices.Output
		for _, rate := range []string{prices.ImageInput, prices.AudioInput, prices.VideoInput} {
			inRate = MaxEstimatedRate(inRate, rate)
		}
		for _, rate := range []string{prices.ImageOutput, prices.AudioOutput} {
			outRate = MaxEstimatedRate(outRate, rate)
		}
		in, out := rateAmount(inRate, &counts.Input), rateAmount(outRate, &counts.Output)
		if in != nil && out != nil {
			input, _ = new(big.Rat).SetString(*in)
			output, _ = new(big.Rat).SetString(*out)
		}
		basis.add("token_count_estimate", "Unsplit token totals valued at the highest category rate")
	}
	// The repaired counts and prices have the same bounds as a measured
	// valuation. They also identify what was used in the estimate.
	selected.InputPerMillion, selected.OutputPerMillion = prices.Input, prices.Output
	selected.CacheReadPerMillion, selected.CacheWritePerMillion, selected.CacheWrite1hPerMillion = prices.CacheRead, prices.CacheWrite, prices.CacheWrite1h
	selected.ImageInputPerMillion, selected.ImageOutputPerMillion = prices.ImageInput, prices.ImageOutput
	selected.AudioInputPerMillion, selected.AudioOutputPerMillion, selected.VideoInputPerMillion = prices.AudioInput, prices.AudioOutput, prices.VideoInput
	selected.ServiceTiers, selected.LongContext = nil, nil
	if basis.reason == "" {
		basis.add("pricing_profile_estimate", "Available published rates applied to reported totals")
	}
	return basis.apply(estimatedAmount(&selected, input, output))
}

func estimatedTokenCounts(event UsageEvent) (config.QuotaTokens, bool) {
	if t := event.Tokens; t != nil && t.Valid() {
		res := *t
		if res.ServiceTier == "" && config.ValidServiceTier(event.ServiceTier) {
			res.ServiceTier = event.ServiceTier
		}
		if (res.ServiceTier == "" || config.StandardServiceTier(res.ServiceTier) && event.EstimatedServiceTier == config.BatchServiceTier) &&
			config.ValidServiceTier(event.EstimatedServiceTier) {
			res.ServiceTier = event.EstimatedServiceTier
		}
		return res, true
	}
	count := func(reported *int64, bound int64) (int64, bool) {
		if reported != nil && *reported >= 0 && *reported <= 100_000_000 {
			return *reported, true
		}
		return min(max(bound, 0), 100_000_000), false
	}
	in, hasIn := count(event.InputTokens, event.EstimatedInput)
	out, hasOut := count(event.OutputTokens, event.EstimatedOutput)
	if t := event.Tokens; t != nil {
		in = min(max(in, t.Input, event.EstimatedInput), 100_000_000)
		out = min(max(out, t.Output, event.EstimatedOutput), 100_000_000)
	}
	tier := event.ServiceTier
	if !config.ValidServiceTier(tier) || config.StandardServiceTier(tier) && event.EstimatedServiceTier != "" {
		tier = event.EstimatedServiceTier
	}
	if !config.ValidServiceTier(tier) {
		tier = ""
	}
	result := config.QuotaTokens{Input: in, Output: out, ServiceTier: tier}
	if n := event.CachedInputTokens; n != nil && *n >= 0 && *n <= in {
		result.CacheRead = *n
	}
	if t := event.Tokens; t != nil {
		bounded := func(n int64) int64 { return min(max(n, 0), 100_000_000) }
		m := t.Media
		candidate := config.QuotaTokens{ServiceTier: tier,
			CacheRead: max(result.CacheRead, bounded(t.CacheRead)), CacheWrite: bounded(t.CacheWrite), CacheWrite1h: bounded(t.CacheWrite1h),
			Media: config.QuotaMediaTokens{InputAudio: bounded(m.InputAudio), InputImage: bounded(m.InputImage), InputVideo: bounded(m.InputVideo), OutputImage: bounded(m.OutputImage), OutputAudio: bounded(m.OutputAudio)}}
		candidate.Input = max(in, candidate.CacheRead+candidate.CacheWrite+candidate.CacheWrite1h+candidate.Media.InputAudio+candidate.Media.InputImage+candidate.Media.InputVideo)
		candidate.Output = max(out, candidate.Media.OutputImage+candidate.Media.OutputAudio)
		if candidate.Valid() {
			result = candidate
		}
	}
	return result, hasIn && hasOut && event.Tokens == nil
}

func estimateMedia(event UsageEvent, rate *RateSnapshot, unit string, evidence EstimateEvidence, basis estimateBasis, uncertain bool) UsageValuation {
	selected := RateSnapshot{ProviderID: evidence.ProviderID, ModelID: evidence.ModelID, Connection: evidence.Connection, Unit: unit, Currency: "USD", Source: "estimate", DiscountPercent: evidence.DiscountPercent, MarginPercent: evidence.MarginPercent, MarginFixedUSD: evidence.MarginFixedUSD}
	if rate != nil && rate.Currency == "USD" && rate.Unit == unit && valuationDecimal.MatchString(rate.UnitPrice) {
		selected = *rate
	} else {
		selected.UnitPrice = evidence.fallbackRate(0, unit, &basis)
		if selected.UnitPrice == "" {
			return UsageValuation{State: "unknown", Reason: "rate_unavailable"}
		}
	}
	units := big.NewRat(1, 1)
	if event.MediaUnits != nil && valuationDecimal.MatchString(*event.MediaUnits) {
		units, _ = new(big.Rat).SetString(*event.MediaUnits)
	} else {
		if event.EstimatedMediaUnits != nil && valuationDecimal.MatchString(*event.EstimatedMediaUnits) {
			units, _ = new(big.Rat).SetString(*event.EstimatedMediaUnits)
		} else if unit == "per_character" && (event.EstimatedInput > 0 || !uncertain) {
			units.SetInt64(max(event.EstimatedInput, 0))
		}
		basis.add("media_units_estimate", "Inferred "+unit+" quantity: "+units.RatString())
	}
	if basis.reason == "" {
		basis.add("media_units_estimate", "Reported "+unit+" quantity: "+units.RatString())
	}
	price, _ := new(big.Rat).SetString(selected.UnitPrice)
	amount := price.Mul(price, units)
	if unit == "per_image" || unit == "per_video_second" {
		return basis.apply(estimatedAmount(&selected, nil, amount))
	}
	return basis.apply(estimatedAmount(&selected, amount, nil))
}

func estimateImageTokens(event UsageEvent, rate *RateSnapshot, evidence EstimateEvidence, basis estimateBasis) UsageValuation {
	selected := *rate
	_, prices := evidence.estimateTokenPrices(rate, config.QuotaTokens{Media: config.QuotaMediaTokens{InputImage: 1, OutputImage: 1}}, false, &basis)
	selected.InputPerMillion, selected.OutputPerMillion = prices.Input, prices.Output
	selected.ImageInputPerMillion, selected.ImageOutputPerMillion = prices.ImageInput, prices.ImageOutput
	if prices.Input == "" || prices.Output == "" {
		return UsageValuation{State: "unknown", Reason: "rate_unavailable"}
	}
	t := *event.ImageTokens
	if t.ImageInput < 0 {
		t.ImageInput = 0
	}
	if t.ImageOutput < 0 {
		t.ImageOutput = 0
	}
	if !t.OutputSplit {
		selected.ImageOutputPerMillion = MaxEstimatedRate(selected.ImageOutputPerMillion, selected.OutputPerMillion)
	}
	part := func(price string, tokens int64) *big.Rat {
		a, _ := new(big.Rat).SetString(price)
		return a.Mul(a, big.NewRat(max(tokens, 0), 1_000_000))
	}
	if t.TextInput < 0 {
		t.TextInput = max(event.EstimatedInput, 0)
	}
	if t.TextOutput < 0 {
		t.TextOutput = max(event.EstimatedOutput, 0)
	}
	input := part(selected.InputPerMillion, t.TextInput)
	input.Add(input, part(selected.ImageInputPerMillion, t.ImageInput))
	output := part(selected.OutputPerMillion, t.TextOutput)
	output.Add(output, part(selected.ImageOutputPerMillion, t.ImageOutput))
	if basis.reason == "" {
		basis.add("media_token_estimate", "Image-token unit rates and the highest rate for unsplit output")
	}
	return basis.apply(estimatedAmount(&selected, input, output))
}

func estimatedAmount(rate *RateSnapshot, input, output *big.Rat) UsageValuation {
	v := UsageValuation{Rate: rate}
	total := new(big.Rat)
	if input != nil {
		value := input.FloatString(24)
		v.InputAmountUSD = &value
		total.Add(total, input)
	}
	if output != nil {
		value := output.FloatString(24)
		v.OutputAmountUSD = &value
		total.Add(total, output)
	}
	amount := adjustCost(total, rate)
	value := amount.FloatString(24)
	v.AmountUSD = &value
	if amount.Cmp(total) != 0 {
		base := total.FloatString(24)
		v.BaseAmountUSD = &base
	}
	return v
}

// BudgetRate freezes catalog-rate estimates for an admission that has no
// approved rate. The quota ledger still measures and settles actual usage.
func (e EstimateEvidence) BudgetRate(rate *RateSnapshot, input int64, unit, tier string, realtime bool) config.QuotaRate {
	basis := estimateBasis{}
	result := config.QuotaRate{ProviderID: e.ProviderID, Model: e.ModelID, Unit: unit, Revision: "catalog_estimate", Estimated: true}
	if unit != "" {
		if rate != nil && rate.Unit == e.MediaUnit && valuationDecimal.MatchString(rate.UnitPrice) {
			result.UnitUSD = quotaPriceCeil(rate.UnitPrice)
		} else {
			result.UnitUSD = quotaPriceCeil(e.fallbackRate(0, e.MediaUnit, &basis))
		}
		return result
	}
	counts := config.QuotaTokens{Input: input, CacheRead: 1, CacheWrite: 1, CacheWrite1h: 1}
	if realtime {
		counts.Media.InputAudio, counts.Media.OutputAudio = 1, 1
	}
	forTier := func(tier string) TokenPrices {
		counts.Input, counts.ServiceTier = input, tier
		_, prices := e.estimateTokenPrices(rate, counts, false, &basis)
		if rate != nil {
			peak := input
			if rate.LongContext != nil {
				peak = max(peak, rate.LongContext.ThresholdTokens+1)
			}
			for _, candidate := range rate.ServiceTiers {
				if candidate.LongContext != nil {
					peak = max(peak, candidate.LongContext.ThresholdTokens+1)
				}
			}
			counts.Input = 0
			_, standard := e.estimateTokenPrices(rate, counts, false, &basis)
			counts.Input = peak
			_, longer := e.estimateTokenPrices(rate, counts, false, &basis)
			fields, base, high := priceFields(&prices), priceFields(&standard), priceFields(&longer)
			for i, field := range fields {
				*field = MaxEstimatedRate(MaxEstimatedRate(*field, *base[i]), *high[i])
			}
		}
		return prices
	}
	p := forTier("")
	result.InputUSDPerMillion, result.OutputUSDPerMillion = quotaPriceCeil(p.Input), quotaPriceCeil(p.Output)
	result.CacheReadUSDPerMillion = quotaPriceCeil(p.CacheRead)
	result.CacheWriteUSDPerMillion, result.CacheWrite1hUSDPerMillion = quotaPriceCeil(p.CacheWrite), quotaPriceCeil(p.CacheWrite1h)
	result.AudioInputUSDPerMillion, result.AudioOutputUSDPerMillion = quotaPriceCeil(p.AudioInput), quotaPriceCeil(p.AudioOutput)
	if !realtime {
		result.ServiceTiers = make(map[string]config.QuotaTierRate)
		tiers := config.PricedServiceTiers
		if !config.StandardServiceTier(tier) {
			tiers = []string{tier}
		}
		for _, name := range tiers {
			p := forTier(name)
			result.ServiceTiers[name] = config.QuotaTierRate{
				InputUSDPerMillion: quotaPriceCeil(p.Input), OutputUSDPerMillion: quotaPriceCeil(p.Output),
				CacheReadUSDPerMillion: quotaPriceCeil(p.CacheRead), CacheWriteUSDPerMillion: quotaPriceCeil(p.CacheWrite), CacheWrite1hUSDPerMillion: quotaPriceCeil(p.CacheWrite1h),
			}
		}
	}
	return result
}

func quotaPriceCeil(price string) string {
	rate := positivePrice(price)
	if rate == nil {
		return price
	}
	scale := big.NewInt(1_000_000)
	scaled := new(big.Int).Mul(rate.Num(), scale)
	units, remainder := new(big.Int), new(big.Int)
	units.QuoRem(scaled, rate.Denom(), remainder)
	if remainder.Sign() > 0 {
		units.Add(units, big.NewInt(1))
	}
	return new(big.Rat).SetFrac(units, scale).FloatString(6)
}

// QuoteRates prices the quantity profile of a calculator quote. The quote
// multiplies these rates using its own decimal quantity grammar.
func (e EstimateEvidence) QuoteRates(rate *RateSnapshot, tier string, input int64, unit string) (TokenPrices, string, string, []string) {
	basis := estimateBasis{}
	if MediaUnits[unit] {
		if rate != nil && rate.Unit == unit && valuationDecimal.MatchString(rate.UnitPrice) {
			return TokenPrices{}, rate.UnitPrice, "", nil
		}
		price := e.fallbackRate(0, unit, &basis)
		return TokenPrices{}, price, basis.reason, basis.details
	}
	_, prices := e.estimateTokenPrices(rate, config.QuotaTokens{Input: input, ServiceTier: tier}, false, &basis)
	if basis.reason == "" {
		basis.add("catalog_rate_estimate", "The available text rate was used as the quote basis")
	}
	return prices, "", basis.reason, basis.details
}
