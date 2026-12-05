package config

import (
	"fmt"
	"math/big"
)

// QuotaLongContext is the higher tier a provider bills when a request's
// input crosses a threshold: above it, every token of the request (input,
// output and cache) is billed at these prices. The cache prices are
// optional, like the base tier's.
type QuotaLongContext struct {
	ThresholdTokens           int64  `yaml:"threshold_tokens" json:"threshold_tokens"`
	InputUSDPerMillion        string `yaml:"input_usd_per_million" json:"input_usd_per_million"`
	OutputUSDPerMillion       string `yaml:"output_usd_per_million" json:"output_usd_per_million"`
	CacheReadUSDPerMillion    string `yaml:"cache_read_usd_per_million,omitempty" json:"cache_read_usd_per_million,omitempty"`
	CacheWriteUSDPerMillion   string `yaml:"cache_write_usd_per_million,omitempty" json:"cache_write_usd_per_million,omitempty"`
	CacheWrite1hUSDPerMillion string `yaml:"cache_write_1h_usd_per_million,omitempty" json:"cache_write_1h_usd_per_million,omitempty"`
}

// QuotaTokens is a token measurement split by the categories a rate prices
// apart. Input counts every input token, cache reads and writes included,
// so token ceilings see all of them; the cache categories only move part
// of that input to their own price.
type QuotaTokens struct {
	Input, Output, CacheRead, CacheWrite, CacheWrite1h int64
	// ServiceTier is the tier the provider reported serving the answer in,
	// empty when it reported none; it selects the price set.
	ServiceTier string
	// Media is the part of Input and Output a Gemini answer reports in
	// another modality, each billed at its own per-token price;
	// zero for every other dialect. Only the valuation reads it: a budget
	// measurement with media is refused (QuotaTokenCost), because the
	// stored measurement proof keeps no media split.
	Media QuotaMediaTokens
	// Parts are the usage of other models the same request reached through
	// a provider tool that names a model: the Anthropic advisor's
	// iterations, the OpenAI image_generation tool's usage. Each is billed
	// at its own model's rate; none is inside Input or Output. Nil when the
	// answer reported none (a pointer, so a measurement stays comparable).
	Parts *QuotaModelParts
}

// QuotaModelParts is the list of a measurement's other-model parts.
type QuotaModelParts struct {
	List []QuotaModelPart
}

// QuotaModelPart is one other model's usage inside a request. Kind
// is the tool that called it (advisor, image_generation) and Model the
// provider's own name for it, as the answer reported it.
type QuotaModelPart struct {
	Kind, Model string
	Tokens      QuotaTokens
}

// ModelParts is the parts of a measurement, nil-safe.
func (t QuotaTokens) ModelParts() []QuotaModelPart {
	if t.Parts == nil {
		return nil
	}
	return t.Parts.List
}

// PartTokens is the sum of the input and output tokens of every part.
func (t QuotaTokens) PartTokens() int64 {
	var n int64
	for _, p := range t.ModelParts() {
		n += p.Tokens.Input + p.Tokens.Output
	}
	return n
}

// QuotaMediaTokens are the media tokens inside a measurement: input audio,
// image and video tokens that are neither cache reads nor writes (they are
// part of Input), and output image and audio tokens (part of Output).
type QuotaMediaTokens struct {
	InputAudio, InputImage, InputVideo, OutputImage, OutputAudio int64
}

// Any reports a measurement with media tokens.
func (m QuotaMediaTokens) Any() bool {
	return m != QuotaMediaTokens{}
}

// Valid reports counts inside the profile, with the cache categories no
// larger than the input that contains them, and the media categories no
// larger than the input or output that contains them.
func (t QuotaTokens) Valid() bool {
	m := t.Media
	for _, n := range []int64{t.Input, t.Output, t.CacheRead, t.CacheWrite, t.CacheWrite1h, m.InputAudio, m.InputImage, m.InputVideo, m.OutputImage, m.OutputAudio} {
		if n < 0 || n > 100_000_000 {
			return false
		}
	}
	if len(t.ModelParts()) > 64 {
		return false
	}
	for _, p := range t.ModelParts() {
		if p.Kind == "" || p.Model == "" || p.Tokens.Parts != nil || !p.Tokens.Valid() {
			return false
		}
	}
	return t.CacheRead+t.CacheWrite+t.CacheWrite1h+m.InputAudio+m.InputImage+m.InputVideo <= t.Input && m.OutputImage+m.OutputAudio <= t.Output && ValidServiceTier(t.ServiceTier)
}

// quotaTier is the price set that applies to one request.
type quotaTier struct {
	input, output, cacheRead, cacheWrite, cacheWrite1h string
}

func (r QuotaRate) baseTier() quotaTier {
	return quotaTier{r.InputUSDPerMillion, r.OutputUSDPerMillion, r.CacheReadUSDPerMillion, r.CacheWriteUSDPerMillion, r.CacheWrite1hUSDPerMillion}
}

// tierFor is the tier of a request with this many input tokens.
func (r QuotaRate) tierFor(input int64) quotaTier {
	if l := r.LongContext; l != nil && input > l.ThresholdTokens {
		return quotaTier{l.InputUSDPerMillion, l.OutputUSDPerMillion, l.CacheReadUSDPerMillion, l.CacheWriteUSDPerMillion, l.CacheWrite1hUSDPerMillion}
	}
	return r.baseTier()
}

// QuotaTokenCost prices a token measurement category by category, in the
// tier its input falls in. A category the tier does not price is an error:
// the caller keeps the reservation instead of charging those tokens as
// plain input.
func QuotaTokenCost(rate QuotaRate, t QuotaTokens) (int64, error) {
	if rate.Unit != "" {
		return 0, fmt.Errorf("physical unit rate requires a matching physical measurement")
	}
	if !t.Valid() {
		return 0, fmt.Errorf("token count outside quota profile")
	}
	m := t.Media
	if m.InputAudio != 0 || m.InputVideo != 0 || m.OutputAudio != 0 {
		// The measurement proof stores no audio or video split, so a later
		// reconciliation could only price these tokens as text.
		return 0, fmt.Errorf("media tokens have no approved budget price")
	}
	if (m.InputImage != 0 || m.OutputImage != 0) && (!QuotaRateHasImageTokens(rate) || t.ServiceTier != "") {
		// Image tokens are priced only by an approved image token rate,
		// whose proof keeps the image split, in its base tier.
		return 0, fmt.Errorf("image tokens have no approved budget price")
	}
	tier, err := rate.serviceTierPrices(t.ServiceTier, t.Input)
	if err != nil {
		return 0, err
	}
	total := new(big.Int)
	for _, part := range []struct {
		price  string
		tokens int64
	}{{tier.input, t.Input - t.CacheRead - t.CacheWrite - t.CacheWrite1h - m.InputImage}, {tier.output, t.Output - m.OutputImage}, {tier.cacheRead, t.CacheRead}, {tier.cacheWrite, t.CacheWrite}, {tier.cacheWrite1h, t.CacheWrite1h}, {rate.ImageInputUSDPerMillion, m.InputImage}, {rate.ImageOutputUSDPerMillion, m.OutputImage}} {
		if part.tokens == 0 {
			continue
		}
		if part.price == "" {
			return 0, fmt.Errorf("token category has no approved price in this tier")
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

// QuotaReserveTierCost prices a reservation before the split is known:
// every input token at the highest input-side price the rate approves (a
// cache write usually costs more than plain input) and every output token at
// the highest output price, over every tier the request can fall in. An
// input estimate above the long-context threshold may be met by a request on
// either side of it, so both tiers count; no answer then costs more than
// what was reserved.
//
// The service tier is the one the request asks for. The provider may serve the request in the standard tier
// or in the one asked for, so both price sets count: a priority request
// reserves at the priority price, a flex one never below the standard
// price. A request that names no tier, or auto, is served in the tier the
// provider's project is set to, which the gateway cannot see: every
// approved tier counts. Only an explicit default reserves at the standard
// price alone. A tier the rate does not approve is an error.
func QuotaReserveTierCost(rate QuotaRate, serviceTier string, input, output int64) (int64, error) {
	tiers := []quotaTier{rate.baseTier()}
	if rate.LongContext != nil && input > rate.LongContext.ThresholdTokens {
		tiers = append(tiers, rate.tierFor(input))
	}
	add := func(name string) {
		priced := rate.ServiceTiers[name]
		tiers = append(tiers, quotaTier{priced.InputUSDPerMillion, priced.OutputUSDPerMillion, priced.CacheReadUSDPerMillion, priced.CacheWriteUSDPerMillion, priced.CacheWrite1hUSDPerMillion})
	}
	switch {
	case serviceTier == "default":
	case serviceTier == "" || serviceTier == "auto":
		for _, name := range PricedServiceTiers {
			if _, ok := rate.ServiceTiers[name]; ok {
				add(name)
			}
		}
	default:
		if !QuotaServiceTierApproved(rate, serviceTier) {
			return 0, fmt.Errorf("service tier has no approved price")
		}
		add(serviceTier)
	}
	var highestIn, highestOut int64
	inPrice, outPrice := rate.InputUSDPerMillion, rate.OutputUSDPerMillion
	if QuotaRateHasImageTokens(rate) {
		// Image tokens are part of the input and output.
		tiers = append(tiers, quotaTier{input: rate.ImageInputUSDPerMillion, output: rate.ImageOutputUSDPerMillion})
	}
	for _, tier := range tiers {
		for i, price := range []string{tier.input, tier.cacheRead, tier.cacheWrite, tier.cacheWrite1h, tier.output} {
			if price == "" {
				continue
			}
			units, err := QuotaDecimalUnits(price)
			if err != nil {
				return 0, err
			}
			if i < 4 && units > highestIn {
				highestIn, inPrice = units, price
			}
			if i == 4 && units > highestOut {
				highestOut, outPrice = units, price
			}
		}
	}
	flat := QuotaRate{InputUSDPerMillion: inPrice, OutputUSDPerMillion: outPrice}
	return QuotaTokenCost(flat, QuotaTokens{Input: input, Output: output})
}

// validateQuotaTokenPricing checks the optional token prices of a text
// rate: cache prices, the long-context tier and the image ceiling.
func validateQuotaTokenPricing(r QuotaRate) error {
	price := func(s string, required bool) error {
		if s == "" && !required {
			return nil
		}
		v, e := QuotaDecimalUnits(s)
		if e != nil || v > 10_000_000_000_000_000 {
			return fmt.Errorf("quota token prices must be bounded decimal USD per million (max 10000)")
		}
		return nil
	}
	for _, s := range []string{r.CacheReadUSDPerMillion, r.CacheWriteUSDPerMillion, r.CacheWrite1hUSDPerMillion} {
		if err := price(s, false); err != nil {
			return err
		}
	}
	if err := validateQuotaTiers(r); err != nil {
		return err
	}
	if l := r.LongContext; l != nil {
		if l.ThresholdTokens < 1 || l.ThresholdTokens > 100_000_000 {
			return fmt.Errorf("long_context.threshold_tokens must be 1-100000000")
		}
		for i, s := range []string{l.InputUSDPerMillion, l.OutputUSDPerMillion, l.CacheReadUSDPerMillion, l.CacheWriteUSDPerMillion, l.CacheWrite1hUSDPerMillion} {
			if err := price(s, i < 2); err != nil {
				return fmt.Errorf("long_context requires input and output prices; %w", err)
			}
		}
	}
	if r.ImageInputTokens < 0 || r.ImageInputTokens > 1_000_000 || r.MaxImages < 0 || r.MaxImages > 1000 || (r.MaxImages > 0 || r.ImageURLs || r.ImageFloor != "") && r.ImageInputTokens == 0 {
		return fmt.Errorf("image_input_tokens must be 1-1000000 and max_images 1-1000, with max_images, image_urls and image_floor only beside image_input_tokens")
	}
	if r.ImageFloor != "" && r.ImageFloor != "ceiling" {
		return fmt.Errorf("image_floor must be empty or ceiling")
	}
	if (r.ImageInputUSDPerMillion == "") != (r.ImageOutputUSDPerMillion == "") {
		return fmt.Errorf("image token prices require both image_input_usd_per_million and image_output_usd_per_million")
	}
	for _, s := range []string{r.ImageInputUSDPerMillion, r.ImageOutputUSDPerMillion} {
		if err := price(s, false); err != nil {
			return err
		}
	}
	if r.MaxOutputTokens < 0 || r.MaxOutputTokens > QuotaMaxOutputTokensBound || r.MaxOutputTokens > 0 && r.Unit != "" {
		return fmt.Errorf("quota rate max_output_tokens must be 1-%d, on a token rate", QuotaMaxOutputTokensBound)
	}
	if r.ImageOutputTokens < 0 || r.ImageOutputTokens > 1_000_000 || r.ImageOutputTokens > 0 && r.ImageOutputUSDPerMillion == "" {
		return fmt.Errorf("image_output_tokens must be 1-1000000, beside the image token prices")
	}
	if r.ImageOutputUSDPerMillion != "" && (r.LongContext != nil || len(r.ServiceTiers) > 0) {
		// The Images API documents neither; no tier would price image tokens.
		return fmt.Errorf("image token prices cannot be combined with long_context or service_tiers")
	}
	return nil
}

// QuotaRateHasImageTokens says the approved rate prices image input and
// image output tokens apart from text.
func QuotaRateHasImageTokens(rate QuotaRate) bool {
	return rate.Unit == "" && rate.ImageInputUSDPerMillion != "" && rate.ImageOutputUSDPerMillion != ""
}

// QuotaImageOutput is the output ceiling of a request asking for images
// generated images: each at the rate's image_output_tokens. False when the
// rate approves no image token profile.
func QuotaImageOutput(rate QuotaRate, images int64) (int64, bool) {
	if images < 1 || images > 10 || !QuotaRateHasImageTokens(rate) || rate.ImageOutputTokens < 1 {
		return 0, false
	}
	return images * rate.ImageOutputTokens, true
}

// QuotaImageInput is the input ceiling of a request's images under a rate:
// each image at the larger of the rate's ceiling and its floor, the
// provider's documented tokens for it (floors may be fewer than images;
// the rest have none). False when the rate approves no image ceiling or
// the request has more images than it allows.
func QuotaImageInput(rate QuotaRate, images int64, floors ...int64) (int64, bool) {
	if images == 0 && len(floors) == 0 {
		return 0, true
	}
	if images < 0 || int64(len(floors)) > images || rate.Unit != "" || rate.ImageInputTokens <= 0 || rate.MaxImages > 0 && images > rate.MaxImages || images > 1000 {
		return 0, false
	}
	total := (images - int64(len(floors))) * rate.ImageInputTokens
	for _, floor := range floors {
		if floor < 0 || floor > 1_000_000 {
			return 0, false
		}
		total += max(floor, rate.ImageInputTokens)
	}
	return total, true
}
