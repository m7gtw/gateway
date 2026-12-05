package gateway

import (
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// geminiHeaderTier is the tier a JSON Gemini answer names in its
// x-gemini-service-tier response header. The API names a
// requested tier inside usageMetadata.serviceTier too, in JSON and in
// streams (measured 2026-11-15 on gemini-3.5-flash-lite), and sends the
// header only on JSON answers; the header is the fallback for an answer
// whose usage names no tier, never a second opinion that wins over it.
type geminiHeaderTier struct {
	tier       string
	set, valid bool
}

// geminiServiceTierHeader is the response header the Gemini API names
// the served tier in.
const geminiServiceTierHeader = "x-gemini-service-tier"

// noteGeminiHeaderTier records the header values of a JSON answer: no
// value records nothing, and values that disagree name no tier.
func (u *usageState) noteGeminiHeaderTier(values []string) {
	if u == nil || len(values) == 0 {
		return
	}
	h := geminiHeaderTier{set: true, valid: true}
	for i, value := range values {
		tier, known := geminiServiceTiers[strings.ToLower(strings.TrimSpace(value))]
		if !known || i > 0 && tier != h.tier {
			h.valid = false
		}
		h.tier = tier
	}
	u.geminiHeader = h
}

// apply sets the header's tier on a measurement whose usage names none,
// and returns why the measurement proves no price otherwise: a header
// tier this gateway cannot map (billing_tier_unresolved), or one that
// contradicts the usage's own tier (service_tier_conflict).
func (h geminiHeaderTier) apply(tokens *config.QuotaTokens, usage any) string {
	if !h.set {
		return ""
	}
	if !h.valid {
		return "billing_tier_unresolved"
	}
	tier, present, ok := geminiUsageTier(usage)
	switch {
	case !ok:
		// The usage parser refuses it anyway.
		return ""
	case !present:
		tokens.ServiceTier = h.tier
	case tier != h.tier:
		return "service_tier_conflict"
	}
	return ""
}
