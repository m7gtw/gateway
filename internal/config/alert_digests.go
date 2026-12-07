package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"go.yaml.in/yaml/v3"
	"io"
	"strconv"
	"time"
)

// AlertDigestPolicy is additive: individual source alerts and their immediate
// delivery are never suppressed by a periodic summary. Zero fields use defaults.
type AlertDigestPolicy struct {
	Enabled   bool   `yaml:"enabled" json:"enabled"`
	Interval  string `yaml:"interval" json:"interval,omitempty"`
	MaxAlerts int    `yaml:"max_alerts" json:"max_alerts,omitempty"`
}

const DefaultAlertDigestInterval = 24 * time.Hour
const DefaultAlertDigestMaxAlerts = 100

func (p AlertDigestPolicy) Applied() (time.Duration, int) {
	interval := DefaultAlertDigestInterval
	if p.Interval != "" {
		interval, _ = time.ParseDuration(p.Interval)
	}
	maximum := p.MaxAlerts
	if maximum == 0 {
		maximum = DefaultAlertDigestMaxAlerts
	}
	return interval, maximum
}
func (p AlertDigestPolicy) Validate() error {
	interval, maximum := p.Applied()
	if interval < time.Minute || interval > 168*time.Hour || interval%time.Second != 0 {
		return errors.New("digest interval must be whole seconds from1m through168h")
	}
	if maximum < 1 || maximum > 500 {
		return errors.New("digest max_alerts must be from1 through500")
	}
	return nil
}

// The new nested policy has exact names/non-null values even though its
// parent channel uses the legacy administrative decoder.
func (p *AlertDigestPolicy) UnmarshalJSON(raw []byte) error {
	if len(raw) > 2048 {
		return errors.New("invalid digest policy")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return errors.New("digest must be an object")
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return errors.New("invalid digest policy")
		}
		name, ok := token.(string)
		if !ok {
			return errors.New("invalid digest policy")
		}
		if _, present := fields[name]; present {
			return errors.New("duplicate digest field")
		}
		if name != "enabled" && name != "interval" && name != "max_alerts" {
			return errors.New("unknown digest field")
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("digest fields must be non-null")
		}
		fields[name] = value
	}
	if _, err = decoder.Token(); err != nil {
		return errors.New("invalid digest policy")
	}
	if _, err = decoder.Token(); err != io.EOF {
		return errors.New("invalid digest policy")
	}
	type plain AlertDigestPolicy
	var value plain
	if json.Unmarshal(raw, &value) != nil {
		return errors.New("invalid digest fields")
	}
	*p = AlertDigestPolicy(value)
	return nil
}
func (p *AlertDigestPolicy) UnmarshalYAML(node *yaml.Node) error {
	var fields map[string]promptYAMLField
	if node.Decode(&fields) != nil || fields == nil {
		return errors.New("digest must be an object")
	}
	for name, value := range fields {
		if name != "enabled" && name != "interval" && name != "max_alerts" {
			return errors.New("unknown digest field")
		}
		if value.node == nil || value.node.Tag == "!!null" {
			return errors.New("digest fields must be non-null")
		}
		switch name {
		case "enabled":
			if value.node.Tag != "!!bool" {
				return errors.New("digest enabled must be boolean")
			}
		case "interval":
			if value.node.Tag != "!!str" {
				return errors.New("digest interval must be string")
			}
		case "max_alerts":
			if value.node.Tag != "!!int" {
				return errors.New("digest max_alerts must be integer")
			}
			if _, err := strconv.Atoi(value.node.Value); err != nil {
				return errors.New("digest max_alerts must be decimal integer")
			}
		}
	}
	type plain AlertDigestPolicy
	var value plain
	if node.Decode(&value) != nil {
		return errors.New("invalid digest fields")
	}
	*p = AlertDigestPolicy(value)
	return nil
}

// JSON null bypasses a pointer field's decoder; retain omission compatibility
// while rejecting an explicitly null new policy.
func (ch *AlertChannel) UnmarshalJSON(raw []byte) error {
	decoderFields := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoderFields.Token()
	if err != nil || token != json.Delim('{') {
		return errors.New("invalid alert channel")
	}
	fields := map[string]json.RawMessage{}
	for decoderFields.More() {
		token, err = decoderFields.Token()
		if err != nil {
			return errors.New("invalid alert channel")
		}
		name, ok := token.(string)
		if !ok {
			return errors.New("invalid alert channel")
		}
		if _, found := fields[name]; found {
			return errors.New("duplicate alert channel field")
		}
		switch name {
		// rule_organizations and rule_teams and headers are channel fields too: without them a channel that
		// names its rule owners could not be copied (cloneConfig) or
		// written from the console.
		case "id", "name", "kind", "url_env", "signing_secret_env", "previous_signing_secret_env", "events", "disabled", "source", "digest", "rule_organizations", "rule_teams", "headers":
		default:
			return errors.New("unknown alert channel field")
		}

		var value json.RawMessage
		if decoderFields.Decode(&value) != nil {
			return errors.New("invalid alert channel")
		}
		fields[name] = value
	}
	if _, err = decoderFields.Token(); err != nil {
		return errors.New("invalid alert channel")
	}
	if _, err = decoderFields.Token(); err != io.EOF {
		return errors.New("invalid alert channel")
	}
	if value, present := fields["digest"]; present && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return errors.New("digest must be an object")
	}
	// A null scalar would silently decode as its zero value; Go never writes
	// one, so a stored null is an ambiguous or injected value.
	for _, name := range []string{"id", "name", "kind", "url_env", "signing_secret_env", "previous_signing_secret_env", "disabled", "source"} {
		if value, present := fields[name]; present && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("alert channel field " + name + " must not be null")
		}
	}
	type plain AlertChannel
	var value plain
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&value) != nil {
		return errors.New("invalid alert channel")
	}
	*ch = AlertChannel(value)
	return nil
}
func validateAlertDigestYAMLPresence(doc *yaml.Node) error {
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return errors.New("invalid digest configuration")
	}
	a := root["alerting"].node
	if a == nil {
		return nil
	}
	var alerting map[string]promptYAMLField
	if a.Decode(&alerting) != nil {
		return errors.New("invalid digest configuration")
	}
	n := alerting["channels"].node
	if n == nil {
		return nil
	}
	var channels []map[string]promptYAMLField
	if n.Decode(&channels) != nil {
		return errors.New("invalid digest configuration")
	}
	for _, ch := range channels {
		if value, present := ch["digest"]; present && (value.node == nil || value.node.Tag == "!!null") {
			return errors.New("digest must be an object")
		}
	}
	return nil
}
