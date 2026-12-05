package gateway

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
)

type providerWriteInput struct {
	NetworkProvided bool `json:"-"`
	// BatchProvided says the write names providers[].batch:
	// omitted keeps the stored storage, null clears it.
	BatchProvided bool  `json:"-"`
	Version       int64 `json:"version"`
	Provider      struct {
		Network     *config.ProviderNetwork      `json:"network"`
		Batch       *config.ProviderBatchStorage `json:"batch"`
		ID          string                       `json:"id"`
		Protocol    string                       `json:"protocol"`
		BaseURL     string                       `json:"base_url"`
		APIVersion  string                       `json:"api_version"`
		Preset      string                       `json:"preset"`
		Auth        *config.ProviderAuth         `json:"auth"`
		Headers     map[string]string            `json:"headers"`
		Forward     []string                     `json:"forward_client_headers"`
		HTTP        string                       `json:"http_version"`
		MetricsPath string                       `json:"metrics_path"`
		MetricsAuth bool                         `json:"metrics_credential"`
		Labels      map[string]string            `json:"request_labels"`
		Priority    string                       `json:"priority_paygo"`
		Credentials *[]config.ProviderCredential `json:"credentials"`
		Primary     string                       `json:"primary_credential_id"`
		Statuses    *[]int                       `json:"credential_cooldown_statuses"`
		MaxBody     int                          `json:"credential_selection_max_body_bytes"`
	} `json:"provider"`
	Secret            string            `json:"secret"`
	CredentialSecrets map[string]string `json:"credential_secrets"`
}

func exactProviderFields(raw []byte, allowed []string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, errors.New("provider object required")
	}
	valid := map[string]bool{}
	for _, name := range allowed {
		valid[name] = true
	}
	for name := range fields {
		if !valid[name] {
			return nil, errors.New("unknown provider field")
		}
	}
	return fields, nil
}
func decodeProviderWriteInput(w http.ResponseWriter, r *http.Request) (providerWriteInput, bool) {
	var out providerWriteInput
	raw, ok := readAdminJSONObject(w, r, 64<<10)
	if !ok {
		return out, false
	}
	bad := func() (providerWriteInput, bool) {
		problem(w, 400, "invalid_request", "Provider credential fields require exact typed non-null values")
		return out, false
	}
	fields, e := exactProviderFields(raw, []string{"version", "provider", "secret", "credential_secrets"})
	if e != nil || fields["version"] == nil || string(fields["version"]) == "null" || fields["provider"] == nil {
		return bad()
	}
	p, e := exactProviderFields(fields["provider"], []string{"id", "protocol", "base_url", "api_version", "preset", "auth", "headers", "forward_client_headers", "http_version", "metrics_path", "metrics_credential", "request_labels", "priority_paygo", "network", "credentials", "primary_credential_id", "credential_cooldown_statuses", "credential_selection_max_body_bytes", "batch"})
	if e != nil {
		return bad()
	}
	if value, provided := p["batch"]; provided {
		out.BatchProvided = true
		if string(value) != "null" {
			if _, e := exactProviderFields(value, []string{"input_uri", "output_uri", "role_arn", "storage_url", "control_url"}); e != nil {
				return bad()
			}
		}
	}
	if value, provided := p["network"]; provided {
		out.NetworkProvided = true
		if string(value) != "null" {
			fields, e := exactProviderFields(value, []string{"ca_file_env", "client_cert_file_env", "client_key_file_env", "proxy_url_env", "no_proxy"})
			if e != nil {
				return bad()
			}
			for _, v := range fields {
				if string(v) == "null" {
					return bad()
				}
			}
		}
	}
	for _, k := range []string{"credentials", "primary_credential_id", "credential_cooldown_statuses", "credential_selection_max_body_bytes"} {
		if v, yes := p[k]; yes && string(v) == "null" {
			return bad()
		}
	}
	if entries, yes := p["credentials"]; yes {
		var rows []json.RawMessage
		if json.Unmarshal(entries, &rows) != nil || rows == nil || len(rows) > config.MaxProviderCredentials {
			return bad()
		}
		for _, v := range rows {
			f, e := exactProviderFields(v, []string{"id", "weight", "cooldown", "disabled"})
			if e != nil {
				return bad()
			}
			for _, raw := range f {
				if string(raw) == "null" {
					return bad()
				}
			}
			if f["id"] == nil {
				return bad()
			}
		}
	} else {
		for _, k := range []string{"primary_credential_id", "credential_cooldown_statuses", "credential_selection_max_body_bytes"} {
			if _, yes := p[k]; yes {
				return bad()
			}
		}
	}
	if v, yes := fields["credential_secrets"]; yes {
		m, e := strictManagedCacheFields(v)
		if e != nil || len(m) > config.MaxProviderCredentials {
			return bad()
		}
		for id, raw := range m {
			var value string
			if !config.ValidProviderCredentialID(id) || string(raw) == "null" || json.Unmarshal(raw, &value) != nil || (value != "" && !config.ValidProviderCredentialSecret(value)) {
				return bad()
			}
		}
	}
	if !decodeAdminJSONBytes(w, raw, &out) {
		return out, false
	}
	if out.Version < 0 {
		return bad()
	}
	return out, true
}
