package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// Requests that reach more than one model. A provider tool that
// names a model (the Anthropic advisor, the OpenAI image_generation tool)
// makes the provider call that model inside the same request and bill it
// at that model's rate. The admission carries the worst case of every part
// (QuotaAdmission.Parts); the reservation holds each at its own approved
// rate and captures those rates, so the settlement prices each part the
// answer reports with the rate it was reserved at. A part whose model has
// no approved rate cannot be bounded in money and is refused; a measured
// part no captured rate prices leaves the reservation unknown, never zero.

type QuotaPart = quotarepo.QuotaPart
type QuotaPartRate = quotarepo.QuotaPartRate

// migrateQuotaParts adds the captured part rates of a reservation and the
// per-model parts of a request log row. Both are nullable, so adding them
// rewrites nothing. holds 355 to 359.
func migrateQuotaParts(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_quota_reservations ADD COLUMN IF NOT EXISTS part_rates JSONB CHECK(part_rates IS NULL OR (jsonb_typeof(part_rates)='array' AND octet_length(part_rates::text)<=262144));
ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS model_parts JSONB CHECK(model_parts IS NULL OR (jsonb_typeof(model_parts)='array' AND octet_length(model_parts::text)<=65536));
INSERT INTO gateway_schema_migrations(version) VALUES(355)`)
	return err
}

// quotaApprovedRate is the approved token rate of one exact connection and
// model, nil when the operator approved none.
func quotaApprovedRate(rates []config.QuotaRate, provider, model, connection string) *config.QuotaRate {
	for _, r := range rates {
		if r.ProviderID == provider && r.Model == model && r.Connection == connection && r.Unit == "" && r.Variant == "" {
			copy := config.CloneQuotaRates([]config.QuotaRate{r})[0]
			return &copy
		}
	}
	return nil
}

// quotaReserveParts bounds the parts of an admission: the tokens they add
// to every token ceiling, the money they add to every budget (budget only)
// and the rates they captured. A part without an approved rate is refused
// when its money or its image tokens must be bounded.
func quotaReserveParts(rates []config.QuotaRate, settings config.QuotaSettings, a QuotaAdmission, budget bool) (int64, int64, []QuotaPartRate, error) {
	var tokens, units int64
	var captured []QuotaPartRate
	if len(a.Parts) > 16 {
		return 0, 0, nil, &QuotaProfileLimit{Reason: "tool_limit"}
	}
	for _, p := range a.Parts {
		if p.Kind == "" || p.ProviderID == "" || p.UpstreamModel == "" || p.InputTokens < 0 || p.OutputTokens < 0 || p.Images < 0 || p.ImageOutputs < 0 {
			return 0, 0, nil, ErrQuotaProfile
		}
		rate := quotaApprovedRate(rates, p.ProviderID, p.UpstreamModel, p.Connection)
		in, out := p.InputTokens, p.OutputTokens
		if p.Images > 0 || p.ImageOutputs > 0 {
			// Only an approved rate bounds what an image bills, under a
			// token ceiling as under a budget.
			if rate == nil {
				return 0, 0, nil, &QuotaProfileLimit{Reason: "image_ceiling_not_approved_or_exceeded"}
			}
			if p.Images > 0 {
				ceiling, ok := config.QuotaImageInput(*rate, p.Images)
				if !ok {
					return 0, 0, nil, &QuotaProfileLimit{Reason: "image_ceiling_not_approved_or_exceeded"}
				}
				in += ceiling
			}
			if p.ImageOutputs > 0 {
				ceiling, ok := config.QuotaImageOutput(*rate, p.ImageOutputs)
				if !ok {
					return 0, 0, nil, &QuotaProfileLimit{Reason: "image_ceiling_not_approved_or_exceeded"}
				}
				out += ceiling
			}
		}
		if in > settings.MaxInputTokens {
			return 0, 0, nil, &QuotaProfileLimit{Reason: "input_limit"}
		}
		if out > settings.MaxOutputTokens {
			return 0, 0, nil, &QuotaProfileLimit{Reason: "output_limit"}
		}
		if tokens > math.MaxInt64/4-in-out {
			return 0, 0, nil, ErrQuotaProfile
		}
		tokens += in + out
		if budget {
			if rate == nil {
				// The model the tool names has no approved rate: its cost
				// could not be bounded.
				return 0, 0, nil, &QuotaProfileLimit{Reason: "tool_model_rate_required"}
			}
			cost, err := config.QuotaReserveTierCost(*rate, "", in, out)
			if err != nil {
				return 0, 0, nil, err
			}
			if units > math.MaxInt64/4-cost {
				return 0, 0, nil, ErrQuotaProfile
			}
			units += cost
		}
		if rate != nil {
			captured = append(captured, QuotaPartRate{Kind: p.Kind, ProviderID: p.ProviderID, Model: rate.Model, Rate: rate})
		}
	}
	return tokens, units, captured, nil
}

// quotaPartsCost prices the measured parts of a settlement with the rates
// the reservation captured: the tokens every part adds, and its money
// (when the reservation holds a budget). ok is false when a part no
// captured rate of its kind prices.
func quotaPartsCost(t *config.QuotaTokens, captured []QuotaPartRate, budget bool) (int64, int64, bool) {
	if t == nil {
		return 0, 0, true
	}
	var tokens, units int64
	for _, p := range t.ModelParts() {
		tokens += p.Tokens.Input + p.Tokens.Output
		if !budget {
			continue
		}
		var rate *config.QuotaRate
		for _, c := range captured {
			if c.Kind == p.Kind && c.Rate != nil && config.QuotaResponseModelAllowed(c.Rate.Model, p.Model, c.Rate) {
				rate = c.Rate
				break
			}
		}
		if rate == nil {
			return 0, 0, false
		}
		cost, err := config.QuotaTokenCost(*rate, p.Tokens)
		if err != nil {
			return 0, 0, false
		}
		units += cost
	}
	return tokens, units, true
}

// decodeQuotaPartRates reads a reservation's captured part rates.
func decodeQuotaPartRates(raw []byte) ([]QuotaPartRate, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var rates []QuotaPartRate
	if err := json.Unmarshal(raw, &rates); err != nil {
		return nil, fmt.Errorf("quota part rates: %w", err)
	}
	return rates, nil
}

// modelPartsJSON is the request log's record of the tool models a request
// reached, each with its usage and cost; nil when none.
func modelPartsJSON(parts []ModelPartValuation) []byte {
	if len(parts) == 0 {
		return nil
	}
	raw, err := json.Marshal(parts)
	if err != nil || len(raw) > 65536 {
		return nil
	}
	return raw
}

func durableModelParts(v *UsageValuation) []ModelPartValuation {
	if v == nil {
		return nil
	}
	return v.ModelParts
}
