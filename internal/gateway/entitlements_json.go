package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
)

// Old safe defaults are retained: absent disabled is false, and absent/null
// rights means no rights. Explicit null disabled must never enable an entity.
// Mutation-family fields are checked by presence, not by Go zero values.
func decodeEntitlementMutation(w http.ResponseWriter, r *http.Request, out *entitlementMutation, plan, revert bool) bool {
	member := "binding"
	if plan {
		member = "plan"
	}
	if revert {
		member = "team_id"
		if plan {
			member = "id"
		}
	}
	allowed := map[string]bool{"team_id": true, "plan_id": true, "disabled": true}
	if plan {
		allowed = map[string]bool{"id": true, "name": true, "rights": true, "disabled": true}
	}
	raw, ok := decodeEntitlementResource(w, r, member, allowed, revert)
	if !ok {
		return false
	}
	return decodeAdminJSONBytes(w, raw, out)
}

func decodeEntitlementResource(w http.ResponseWriter, r *http.Request, member string, allowed map[string]bool, revert bool) ([]byte, bool) {
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return nil, false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for key := range fields {
		if key != "version" && key != "base_fingerprint" && key != member {
			problem(w, 400, "invalid_entitlement", "Unexpected field for this entitlement mutation")
			return nil, false
		}
	}
	for _, key := range []string{"version", "base_fingerprint", member} {
		value, exists := fields[key]
		if !exists || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			problem(w, 400, "invalid_entitlement", "Version, base fingerprint and the mutation resource are required")
			return nil, false
		}
	}
	if !revert {
		var resource map[string]json.RawMessage
		if json.Unmarshal(fields[member], &resource) != nil || resource == nil {
			problem(w, 400, "invalid_entitlement", "Entitlement resource must be an object")
			return nil, false
		}
		// encoding/json matches struct fields case-insensitively, including
		// aliases which would bypass the original lowercase null check.
		for key := range resource {
			if !allowed[key] {
				problem(w, 400, "invalid_entitlement", "Entitlement resource fields must use exact canonical names")
				return nil, false
			}
		}
		if disabled, present := resource["disabled"]; present {
			value := bytes.TrimSpace(disabled)
			if !bytes.Equal(value, []byte("true")) && !bytes.Equal(value, []byte("false")) {
				problem(w, 400, "invalid_entitlement", "Explicit disabled must be a boolean")
				return nil, false
			}
		}
	}
	return raw, true
}
