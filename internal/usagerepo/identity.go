package usagerepo

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"unicode"
	"unicode/utf8"
)

func ValidDurableIdentity(id string, e UsageEvent) bool {
	if config.ValidateUsageTags(e.Tags, config.MaxUsageTagPairs) != nil {
		return false
	}
	if !valuationEventID.MatchString(id) || e.KeyID == "" || e.Operation == "" || e.Model == "" {
		return false
	}
	if !config.ValidAttributionCapture(e.AttributionGroup, e.AttributionRule, e.AttributionVersion, e.AttributionSource) {
		return false
	}
	if e.CustomerOrg == "" && (e.CustomerTeam != "" || e.CustomerMember != "") || e.CustomerOrg != "" && !config.ValidCustomerID(e.CustomerOrg) || e.CustomerTeam != "" && !config.ValidCustomerID(e.CustomerTeam) || e.CustomerMember != "" && !config.ValidCustomerID(e.CustomerMember) {
		return false
	}
	if (e.OwnerKind == "") != (e.OwnerID == "") || (e.OwnerKind != "" && config.ValidateOwnerShape(&config.KeyOwner{Kind: e.OwnerKind, ID: e.OwnerID}) != nil) {
		return false
	}
	for _, v := range []string{e.RequestID, e.TraceID, e.Principal, e.KeyID, e.Team, e.Operation, e.Model, e.Provider} {
		if len(v) > 256 || !utf8.ValidString(v) {
			return false
		}
		for _, c := range v {
			if unicode.IsControl(c) {
				return false
			}
		}
	}
	return true
}

func TagsJSON(tags map[string]string) (string, error) {
	if err := config.ValidateUsageTags(tags, config.MaxUsageTagPairs); err != nil {
		return "", err
	}
	if len(tags) == 0 {
		return "{}", nil
	}
	raw, err := json.Marshal(tags)
	return string(raw), err
}
func TagsEqual(a, b map[string]string) bool {
	left, e1 := TagsJSON(a)
	right, e2 := TagsJSON(b)
	return e1 == nil && e2 == nil && left == right
}
