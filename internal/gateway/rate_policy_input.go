package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
)

type ratePolicyInput struct {
	Version                  *int64            `json:"version"`
	Policy                   config.RatePolicy `json:"policy"`
	explicitLegacyConversion bool
}

// Old policy payloads keep their established scalar decoding. New profiles
// have exact field names, non-null scalars and unique bounded JSON members.
func decodeRatePolicyInput(w http.ResponseWriter, r *http.Request) (ratePolicyInput, bool) {
	var out ratePolicyInput
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if e != nil {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return out, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&out) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return out, false
	}
	var root map[string]json.RawMessage
	_ = json.Unmarshal(raw, &root)
	var fields map[string]json.RawMessage
	for k, v := range root {
		if strings.EqualFold(k, "policy") {
			_ = json.Unmarshal(v, &fields)
		}
	}
	extended := out.Policy.IsModelRatePolicy()
	for k := range fields {
		for _, name := range []string{"requests_per_window", "window", "model_id"} {
			if strings.EqualFold(k, name) {
				extended = true
			}
		}
	}
	if !extended {
		return out, true
	}
	bad := func() (ratePolicyInput, bool) {
		problem(w, 400, "invalid_rate_policy", "Model request policy fields require exact typed non-null values")
		return out, false
	}
	if !utf8.Valid(raw) {
		return bad()
	}
	root, e = exactProviderFields(raw, []string{"version", "policy"})
	if e != nil || root["version"] == nil || root["policy"] == nil {
		return bad()
	}
	fields, e = exactProviderFields(root["policy"], []string{"id", "subject", "subject_id", "rpm", "max_concurrent", "disabled", "model_id", "requests_per_window", "window", "mode"})
	if e != nil {
		return bad()
	}
	tokenReader := json.NewDecoder(bytes.NewReader(raw))
	tokenReader.UseNumber()
	remaining := 20000
	if checkAdminJSON(tokenReader, 0, &remaining) != nil {
		return bad()
	}
	for _, v := range root {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return bad()
		}
	}
	for _, v := range fields {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return bad()
		}
	}
	if out.Version == nil || *out.Version < 0 {
		return bad()
	}
	_, count := fields["requests_per_window"]
	_, window := fields["window"]
	_, model := fields["model_id"]
	out.explicitLegacyConversion = count && window && model && out.Policy.RequestsPerWindow == 0 && out.Policy.Window == "" && out.Policy.ModelID == ""
	return out, true
}
