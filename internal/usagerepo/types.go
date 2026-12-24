package usagerepo

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/usagemodel"
	"time"
)

type UsageEvent = usagemodel.UsageEvent

// RevaluationProof preserves provider evidence independently of the price book.
type RevaluationProof struct {
	Model, Connection                     string
	Tokens                                config.QuotaTokens
	CacheReadReported, CacheWriteReported bool
}

// RateSnapshot records the exact consulted text rates. Content hash identity
// makes a later catalog/config refresh unable to rewrite an earlier estimate.
//
// Manual says the manual price book supplied the rates: a manual entry wins
// over every automatic price. Its JSON name predates
// that rule and is kept so stored snapshots keep their hash. Override says
// the manual entry replaced an automatic price that was available; omitted
// when false, so older snapshots keep their hash.
type RateSnapshot struct {
	ProviderID                string     `json:"provider_id"`
	ModelID                   string     `json:"model_id"`
	Connection                string     `json:"connection"`
	Currency                  string     `json:"currency"`
	Unit                      string     `json:"unit"`
	InputPerMillion           string     `json:"input_per_million"`
	OutputPerMillion          string     `json:"output_per_million"`
	Source                    string     `json:"source"`
	SourceURL                 string     `json:"source_url"`
	FetchedAt                 *time.Time `json:"fetched_at,omitempty"`
	EffectiveFrom             string     `json:"effective_from,omitempty"`
	Manual                    bool       `json:"manual_fallback"`
	Override                  bool       `json:"override,omitempty"`
	CacheReadCounterRequired  bool       `json:"cache_read_counter_required,omitempty"`
	CacheWriteCounterRequired bool       `json:"cache_write_counter_required,omitempty"`
	// Cost adjustments in force when the request was sent, as
	// decimal fractions and USD; empty when none applied.
	DiscountPercent string `json:"discount_percent,omitempty"`
	MarginPercent   string `json:"margin_percent,omitempty"`
	MarginFixedUSD  string `json:"margin_fixed_usd,omitempty"`
	// UnitPrice is the USD price of one media unit when Unit is per_image,
	// per_character, per_audio_second or per_video_second.
	UnitPrice string `json:"unit_price,omitempty"`
	// Image token prices, in USD per million, when Unit is
	// per_million_image_tokens: InputPerMillion then prices text input
	// tokens and OutputPerMillion text output tokens (empty when the
	// catalog publishes no text output price).
	//
	// On a text rate (per_million_text_tokens) the two image prices, and
	// the audio and video prices below, price the media tokens a Gemini
	// answer reports apart from its text, when the catalog
	// publishes them; a media category without its price leaves the event
	// unknown, never priced as text. Omitted when absent, so older
	// snapshots keep their hash.
	ImageInputPerMillion  string `json:"image_input_per_million,omitempty"`
	ImageOutputPerMillion string `json:"image_output_per_million,omitempty"`
	AudioInputPerMillion  string `json:"audio_input_per_million,omitempty"`
	AudioOutputPerMillion string `json:"audio_output_per_million,omitempty"`
	VideoInputPerMillion  string `json:"video_input_per_million,omitempty"`
	// Prompt-cache prices and the long-context tier the catalog publishes
	// beside the text prices; omitted when it publishes none, so older
	// snapshots keep their hash.
	CacheReadPerMillion    string                `json:"cache_read_per_million,omitempty"`
	CacheWritePerMillion   string                `json:"cache_write_per_million,omitempty"`
	CacheWrite1hPerMillion string                `json:"cache_write_1h_per_million,omitempty"`
	LongContext            *RateSnapshotLongTier `json:"long_context,omitempty"`
	// ServiceTier is the service tier whose prices the fields above hold,
	// set once the answer's reported tier selected them; empty is
	// the standard tier, so older snapshots keep their hash.
	ServiceTier string `json:"service_tier,omitempty"`
	// ServiceTiers are the other tiers' prices known when the request was
	// sent; the reported tier picks one, and a tier missing here leaves the
	// event unknown rather than valued at the standard price.
	ServiceTiers map[string]RateSnapshotServiceTier `json:"service_tiers,omitempty"`
	// PartRates price the other models a request reaches through a
	// provider tool that names a model: the advisor, the image
	// tool. Omitted when none, so older snapshots keep their hash.
	PartRates []PartRateSnapshot `json:"part_rates,omitempty"`
	// PriceWindow names the time-of-day prices in force when the request
	// was sent: "night" for Maritaca AI's night prices. Empty is
	// the provider's standard prices, so older snapshots keep their hash.
	PriceWindow string `json:"price_window,omitempty"`
	// NativeCurrency and NativePerUSD say the provider publishes and
	// bills in another currency: the USD prices above were converted from
	// it at NativePerUSD units per US dollar (fx.price_rates), and the
	// valuation also reports the amount in that currency. Omitted for USD
	// prices, so older snapshots keep their hash.
	NativeCurrency string `json:"native_currency,omitempty"`
	NativePerUSD   string `json:"native_per_usd,omitempty"`
	// Older pricing rules leave confidence empty to retain snapshot identity.
	Confidence string `json:"confidence,omitempty"`
}

// PartRateSnapshot is the rate of one tool model, with the tool
// kind that calls it.
type PartRateSnapshot struct {
	Kind string       `json:"kind"`
	Rate RateSnapshot `json:"rate"`
}

// RateSnapshotServiceTier is one service tier's price set, with the
// source that published it. Manual and Override mean what they mean on
// RateSnapshot, for this tier.
type RateSnapshotServiceTier struct {
	InputPerMillion        string                `json:"input_per_million"`
	OutputPerMillion       string                `json:"output_per_million"`
	CacheReadPerMillion    string                `json:"cache_read_per_million,omitempty"`
	CacheWritePerMillion   string                `json:"cache_write_per_million,omitempty"`
	CacheWrite1hPerMillion string                `json:"cache_write_1h_per_million,omitempty"`
	LongContext            *RateSnapshotLongTier `json:"long_context,omitempty"`
	Source                 string                `json:"source"`
	Confidence             string                `json:"confidence,omitempty"`
	SourceURL              string                `json:"source_url,omitempty"`
	FetchedAt              *time.Time            `json:"fetched_at,omitempty"`
	EffectiveFrom          string                `json:"effective_from,omitempty"`
	Manual                 bool                  `json:"manual_fallback,omitempty"`
	Override               bool                  `json:"override,omitempty"`
	// Required by the tier's billing evidence when its rate was selected by disagreement.
	CacheReadCounterRequired  bool `json:"cache_read_counter_required,omitempty"`
	CacheWriteCounterRequired bool `json:"cache_write_counter_required,omitempty"`
}

// ForServiceTier is the snapshot that prices an answer served in tier: the
// snapshot itself for the standard tier, or a copy holding the tier's
// prices and source in its own fields. A tier without known prices yields
// the reason the event stays unknown. A long-context threshold the tier
// publishes no price for stays, without prices, so an input above it is
// unknown too.
//
// Provisioned throughput without a price of its own is the
// standard snapshot: ProvisionedEstimate says that price is an estimate.
func (r *RateSnapshot) ForServiceTier(tier string) (*RateSnapshot, string) {
	if config.StandardServiceTier(tier) || r.ProvisionedEstimate(tier) {
		return r, ""
	}
	priced, ok := r.ServiceTiers[tier]
	if !ok || !config.ValidServiceTier(tier) {
		return nil, "service_tier_unpriced"
	}
	selected := *r
	selected.ServiceTier, selected.ServiceTiers = tier, nil
	// A tier carries text prices only: its media tokens have no price.
	selected.ImageInputPerMillion, selected.ImageOutputPerMillion, selected.AudioInputPerMillion, selected.AudioOutputPerMillion, selected.VideoInputPerMillion = "", "", "", "", ""
	selected.InputPerMillion, selected.OutputPerMillion = priced.InputPerMillion, priced.OutputPerMillion
	selected.CacheReadPerMillion, selected.CacheWritePerMillion, selected.CacheWrite1hPerMillion = priced.CacheReadPerMillion, priced.CacheWritePerMillion, priced.CacheWrite1hPerMillion
	selected.Source, selected.SourceURL, selected.FetchedAt, selected.EffectiveFrom, selected.Manual, selected.Override = priced.Source, priced.SourceURL, priced.FetchedAt, priced.EffectiveFrom, priced.Manual, priced.Override
	selected.Confidence = priced.Confidence
	selected.CacheReadCounterRequired = selected.CacheReadCounterRequired || priced.CacheReadCounterRequired
	selected.CacheWriteCounterRequired = selected.CacheWriteCounterRequired || priced.CacheWriteCounterRequired
	selected.LongContext = nil
	if priced.LongContext != nil {
		long := *priced.LongContext
		selected.LongContext = &long
	} else if r.LongContext != nil {
		selected.LongContext = &RateSnapshotLongTier{ThresholdTokens: r.LongContext.ThresholdTokens}
	}
	return &selected, ""
}

// ProvisionedEstimate says an answer served in tier is valued at the
// standard price as an estimate: Gemini provisioned throughput, with no
// provisioned price approved on the rate.
func (r *RateSnapshot) ProvisionedEstimate(tier string) bool {
	if tier != config.ProvisionedServiceTier {
		return false
	}
	_, priced := r.ServiceTiers[tier]
	return !priced
}

// RateSnapshotLongTier is the catalog's price for a whole request whose
// input crosses ThresholdTokens.
type RateSnapshotLongTier struct {
	ThresholdTokens        int64  `json:"threshold_tokens"`
	InputPerMillion        string `json:"input_per_million"`
	OutputPerMillion       string `json:"output_per_million"`
	CacheReadPerMillion    string `json:"cache_read_per_million,omitempty"`
	CacheWritePerMillion   string `json:"cache_write_per_million,omitempty"`
	CacheWrite1hPerMillion string `json:"cache_write_1h_per_million,omitempty"`
}

// MediaUnits are the units a media rate prices, and which amount each one
// lands in: speech and transcription bill their input, images and video
// their output.
var MediaUnits = map[string]bool{"per_image": true, "per_character": true, "per_audio_second": true, "per_video_second": true}

// ImageTokenUnit prices a GPT Image answer by its reported tokens:
// text and image input, image (and text) output, each at its
// own price.
const ImageTokenUnit = "per_million_image_tokens"

// ImageTokens is the measurement a token-priced image answer reports.
type ImageTokens = usagemodel.ImageTokens

type UsageValuation struct {
	RevaluationProof *RevaluationProof `json:"-"`
	State            string            `json:"state"`
	Reason           string            `json:"reason"`
	Basis            []string          `json:"basis,omitempty"`
	AmountUSD        *string           `json:"amount_usd"`
	InputAmountUSD   *string           `json:"input_amount_usd"`
	OutputAmountUSD  *string           `json:"output_amount_usd"`
	// BaseAmountUSD is the cost before discount and margin, when they changed it.
	BaseAmountUSD *string `json:"base_amount_usd,omitempty"`
	// ListPriceUSD is what a covered request would have cost at the
	// rate in Rate, had it been billed per token: information only. It is
	// not an amount: no total, budget or spend report adds it. Absent when
	// no price applies or the usage does not prove one.
	ListPriceUSD *string `json:"list_price_usd,omitempty"`
	// NativeAmount is AmountUSD in the currency the provider bills in, at
	// the rate the snapshot froze; omitted for USD prices.
	NativeCurrency string        `json:"native_currency,omitempty"`
	NativeAmount   *string       `json:"native_amount,omitempty"`
	Rate           *RateSnapshot `json:"rate,omitempty"`
	// Lines are the request's provider sends when there was more than one
	// (attempt_charge_lines); omitted otherwise, so older
	// fingerprints stay stable.
	Lines []ChargeLine `json:"charge_lines,omitempty"`
	// ModelParts are the other models the request reached through a
	// provider tool, each valued at its own rate and included in
	// the amounts above; omitted when none.
	ModelParts []ModelPartValuation `json:"model_parts,omitempty"`
}

// ModelPartValuation is one tool model's usage and cost inside a request.
// AmountUSD is nil when the part is unknown, never zero.
type ModelPartValuation struct {
	Kind         string  `json:"kind"`
	Model        string  `json:"model"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CacheRead    int64   `json:"cache_read_tokens,omitempty"`
	CacheWrite   int64   `json:"cache_write_tokens,omitempty"`
	CacheWrite1h int64   `json:"cache_write_1h_tokens,omitempty"`
	ImageInput   int64   `json:"image_input_tokens,omitempty"`
	ImageOutput  int64   `json:"image_output_tokens,omitempty"`
	State        string  `json:"state"`
	Reason       string  `json:"reason,omitempty"`
	AmountUSD    *string `json:"amount_usd"`
}
