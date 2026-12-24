package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"net/http"
	"strings"
)

type modelWriteInput struct {
	PassthroughProvided bool         `json:"-"`
	Version             *int64       `json:"version"`
	Model               config.Model `json:"model"`
}

func decodeModelWriteInput(w http.ResponseWriter, r *http.Request) (modelWriteInput, bool) {
	var out modelWriteInput
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10+6*config.MaxCodexBaseInstructionsBytes)
	raw, e := io.ReadAll(r.Body)
	if e != nil {
		problem(w, 413, "request_too_large", "Model exceeds the request size limit")
		return out, false
	}
	if !decodeAdminJSONBytes(w, raw, &out) {
		return out, false
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil {
		problem(w, 400, "invalid_model", "One complete model JSON object is required")
		return out, false
	}
	var model map[string]json.RawMessage
	for key, value := range root {
		if strings.EqualFold(key, "model") {
			_ = json.Unmarshal(value, &model)
		}
	}
	var targets []map[string]json.RawMessage
	for key, value := range model {
		if strings.EqualFold(key, "targets") {
			_ = json.Unmarshal(value, &targets)
		}
	}
	scan := json.NewDecoder(bytes.NewReader(raw))
	conditional, scanErr := rawTargetWhenPresent(scan, 0)
	if scanErr != nil {
		problem(w, 400, "invalid_model", "Invalid model JSON structure")
		return out, false
	}
	if !conditional {
		return out, true
	}
	check := r.Clone(r.Context())
	check.Body = io.NopCloser(bytes.NewReader(raw))
	if _, ok := readAdminJSONObject(w, check, int64(len(raw))); !ok {
		return out, false
	}
	strictRoot, e := exactProviderFields(raw, []string{"version", "model"})
	if e != nil {
		problem(w, 400, "invalid_model", "Conditional model fields require exact names")
		return out, false
	}
	var strictModel map[string]json.RawMessage
	if json.Unmarshal(strictRoot["model"], &strictModel) != nil {
		problem(w, 400, "invalid_model", "Model object required")
		return out, false
	}
	for name, value := range strictModel {
		if strings.EqualFold(name, "passthrough") {
			if name != "passthrough" {
				problem(w, 400, "invalid_model", "Passthrough requires exact field names")
				return out, false
			}
			out.PassthroughProvided = true
			if strings.TrimSpace(string(value)) != "null" {
				fields, e := exactProviderFields(value, []string{"method", "upstream_path", "include_subpath", "usage_profile", "allowed_query_params", "client_keepalive"})
				if e != nil || fields["method"] == nil || fields["upstream_path"] == nil {
					problem(w, 400, "invalid_model", "Passthrough method and path are required")
					return out, false
				}
				for _, v := range fields {
					if strings.TrimSpace(string(v)) == "null" {
						problem(w, 400, "invalid_model", "Passthrough members cannot be null")
						return out, false
					}
				}
			}
		}
		if strings.EqualFold(name, "targets") && name != "targets" {
			problem(w, 400, "invalid_model", "Conditional targets require exact names")
			return out, false
		}
	}
	for name, value := range strictModel {
		if !strings.EqualFold(name, "system_prompt") {
			continue
		}
		fields, e := exactProviderFields(value, []string{"prompt_id", "owner_team", "revision", "position", "playground_mcp_servers"})
		if name != "system_prompt" || e != nil || fields["prompt_id"] == nil || fields["owner_team"] == nil || fields["revision"] == nil {
			problem(w, 400, "invalid_model", "System prompt reference requires exact non-null fields")
			return out, false
		}
		for _, v := range fields {
			if strings.TrimSpace(string(v)) == "null" {
				problem(w, 400, "invalid_model", "System prompt fields cannot be null")
				return out, false
			}
		}
	}
	for _, target := range targets {
		for name, value := range target {
			if strings.EqualFold(name, "health_check") {
				if name != "health_check" {
					problem(w, 400, "invalid_model", "Target health requires exact field names")
					return out, false
				}
				if strings.TrimSpace(string(value)) != "null" {
					fields, e := exactProviderFields(value, []string{"method", "path", "success_statuses"})
					if e != nil || fields["path"] == nil {
						problem(w, 400, "invalid_model", "Target health path is required")
						return out, false
					}
					for _, v := range fields {
						if strings.TrimSpace(string(v)) == "null" {
							problem(w, 400, "invalid_model", "Target health members cannot be null")
							return out, false
						}
					}
				}
			}
			if !(strings.EqualFold(name, "when") || strings.EqualFold(name, "system_prompt")) {
				continue
			}
			fields, e := exactProviderFields(value, []string{"key_ids", "team_ids", "tags", "request"})
			if name != "when" || e != nil || len(fields) == 0 {
				problem(w, 400, "invalid_model", "Target conditions require exact non-null typed fields")
				return out, false
			}
			for _, v := range fields {
				if strings.TrimSpace(string(v)) == "null" {
					problem(w, 400, "invalid_model", "Target condition collections cannot be null")
					return out, false
				}
			}
			if request, ok := fields["request"]; ok {
				// A null or misspelled member would decode to "no
				// condition" and leave the target wider than written.
				members, e := exactProviderFields(request, []string{"tools", "images", "stream", "max_tokens_above", "max_tokens_up_to"})
				if e != nil || len(members) == 0 {
					problem(w, 400, "invalid_model", "Target request conditions require exact typed fields")
					return out, false
				}
				for _, v := range members {
					if strings.TrimSpace(string(v)) == "null" {
						problem(w, 400, "invalid_model", "Target request condition members cannot be null")
						return out, false
					}
				}
			}
		}
	}
	return out, true
}

// Inspect keys before maps can collapse duplicate or case-aliased branches.
func rawTargetWhenPresent(d *json.Decoder, depth int) (bool, error) {
	if depth > 32 {
		return false, errors.New("model JSON nesting")
	}
	token, e := d.Token()
	if e != nil {
		return false, e
	}
	delimiter, container := token.(json.Delim)
	if !container {
		return false, nil
	}
	found := false
	switch delimiter {
	case '{':
		for d.More() {
			key, e := d.Token()
			if e != nil {
				return false, e
			}
			name, ok := key.(string)
			if !ok {
				return false, errors.New("model JSON key")
			}
			found = found || (strings.EqualFold(name, "when") || strings.EqualFold(name, "system_prompt") || strings.EqualFold(name, "passthrough") || strings.EqualFold(name, "health_check"))
			nested, e := rawTargetWhenPresent(d, depth+1)
			if e != nil {
				return false, e
			}
			found = found || nested
		}
	case '[':
		for d.More() {
			nested, e := rawTargetWhenPresent(d, depth+1)
			if e != nil {
				return false, e
			}
			found = found || nested
		}
	default:
		return false, errors.New("model JSON delimiter")
	}
	_, e = d.Token()
	return found, e
}
