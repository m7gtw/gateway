package store

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"strings"
)

// A legacy row is eligible for retention only when its auth metadata is
// unambiguous. json.Unmarshal alone treats null strings and unknown fields as
// unset, which must not turn a malformed identity row back into bearer auth.
func storedProviderUsesStaticSecret(body []byte, provider config.Provider) bool {
	if !provider.UsesStaticSecret() || config.ValidateProviderAuthOptions(provider) != nil {
		return false
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil || object == nil {
		return false
	}
	for key := range object {
		if key != "auth" && strings.EqualFold(key, "auth") {
			return false
		}
	}
	raw, present := object["auth"]
	if !present {
		return true
	}
	var auth map[string]json.RawMessage
	if json.Unmarshal(raw, &auth) != nil || auth == nil {
		return false
	}
	for key, raw := range auth {
		switch key {
		case "type", "header", "credential", "scope", "region", "service", "profile", "compartment":
		default:
			return false
		}
		var value any
		if json.Unmarshal(raw, &value) != nil {
			return false
		}
		if _, ok := value.(string); !ok {
			return false
		}
	}
	return true
}
