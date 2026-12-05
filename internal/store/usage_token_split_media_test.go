package store

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// A provisioned estimate is priced from a text split, which is recorded;
// a measurement with media tokens is not a text split.
func TestUsageTokenSplitProvisionedAndMedia(t *testing.T) {
	tokens := config.QuotaTokens{Input: 10, Output: 1, ServiceTier: "provisioned"}
	v := UsageValuation{State: "known", Reason: "provisioned_estimated"}
	if in, _, _, _ := usageTokenSplit(UsageEvent{Tokens: &tokens}, &v); in == nil || *in != 10 {
		t.Fatal("provisioned text split not recorded")
	}
	tokens.Media = config.QuotaMediaTokens{InputAudio: 4}
	if in, _, _, _ := usageTokenSplit(UsageEvent{Tokens: &tokens}, &v); in != nil {
		t.Fatal("media recorded as a text split")
	}
	v.Reason = "media_token_estimate"
	if in, _, _, _ := usageTokenSplit(UsageEvent{Tokens: &tokens}, &v); in != nil {
		t.Fatal("media estimate recorded as a text split")
	}
}
