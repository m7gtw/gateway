package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"unicode/utf8"
)

// LogDestinationBinding may instantiate only an operator-declared YAML target.
// Trust, cloud identity and credential references are never mutable here.
type LogDestinationBinding struct {
	ID           string `json:"id"`
	TemplateID   string `json:"template_id"`
	FlushSeconds int    `json:"flush_seconds"`
	MaxBatch     int    `json:"max_batch"`
	Prefix       string `json:"prefix"`
	Service      string `json:"service"`
}
type LogDestinationPolicy []LogDestinationBinding

type logDestinationRuntime struct {
	policy LogDestinationPolicy
	boot   LogPolicySettings
}

func (p *LogDestinationPolicy) UnmarshalJSON(raw []byte) error {
	if !utf8.Valid(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("destination policy must be an array")
	}
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil || rows == nil || len(rows) > 10 {
		return errors.New("destination policy accepts at most ten entries")
	}
	out := make(LogDestinationPolicy, 0, len(rows))
	for _, row := range rows {
		fields, err := realtimeObject(row)
		if err != nil || len(fields) != 6 {
			return errors.New("destination row requires six canonical fields")
		}
		var d LogDestinationBinding
		for key, v := range fields {
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				return errors.New("destination fields cannot be null")
			}
			switch key {
			case "id":
				err = json.Unmarshal(v, &d.ID)
			case "template_id":
				err = json.Unmarshal(v, &d.TemplateID)
			case "flush_seconds":
				err = json.Unmarshal(v, &d.FlushSeconds)
			case "max_batch":
				err = json.Unmarshal(v, &d.MaxBatch)
			case "prefix":
				err = json.Unmarshal(v, &d.Prefix)
			case "service":
				err = json.Unmarshal(v, &d.Service)
			default:
				return errors.New("unknown destination field")
			}
			if err != nil {
				return errors.New("invalid destination field type")
			}
		}
		out = append(out, d)
	}
	if err := out.Validate(); err != nil {
		return err
	}
	*p = out
	return nil
}
func (p LogDestinationPolicy) Validate() error {
	if p == nil || len(p) > 10 {
		return errors.New("destination policy needs an array of at most ten entries")
	}
	seen := map[string]bool{}
	for _, d := range p {
		if !logDestinationID.MatchString(d.ID) || seen[d.ID] || !logDestinationID.MatchString(d.TemplateID) {
			return errors.New("destination IDs must be unique canonical identifiers")
		}
		seen[d.ID] = true
		test := LogDestination{ID: d.ID, Type: "http", Endpoint: "https://template.invalid", FlushSeconds: d.FlushSeconds, MaxBatch: d.MaxBatch, Prefix: d.Prefix}
		if !utf8.ValidString(d.Service) || len(d.Service) > 256 || (&Config{LogDestinations: []LogDestination{test}}).ValidateLogDestinations() != nil {
			return errors.New("invalid destination tuning")
		}
	}
	return nil
}
func CloneLogDestinationPolicy(p LogDestinationPolicy) LogDestinationPolicy {
	if p == nil {
		return nil
	}
	return append(LogDestinationPolicy{}, p...)
}
func cloneLogPolicySettings(p LogPolicySettings) LogPolicySettings {
	if p.ConfiguredCount != nil {
		v := *p.ConfiguredCount
		p.ConfiguredCount = &v
	}
	p.Entries = slices.Clone(p.Entries)
	for i := range p.Entries {
		if p.Entries[i].Type != nil {
			v := *p.Entries[i].Type
			p.Entries[i].Type = &v
		}
		p.Entries[i].Settings = slices.Clone(p.Entries[i].Settings)
		for j := range p.Entries[i].Settings {
			s := &p.Entries[i].Settings[j]
			if s.Value != nil {
				v := *s.Value
				s.Value = &v
			}
			if s.Source != nil {
				v := *s.Source
				s.Source = &v
			}
		}
	}
	return p
}
func CloneLogDestinationState(source, destination *Config) {
	destination.LogDestinations = slices.Clone(source.LogDestinations)
	destination.logDestinationRuntime = nil
	if source.logDestinationRuntime != nil {
		destination.logDestinationRuntime = &logDestinationRuntime{policy: CloneLogDestinationPolicy(source.logDestinationRuntime.policy), boot: cloneLogPolicySettings(source.logDestinationRuntime.boot)}
	}
}

// ApplyLogDestinationPolicy starts from immutable YAML anchors, never an old
// runtime generation. Missing templates are rejected before publishing.
func (c *Config) ApplyLogDestinationPolicy(base *Config, p *LogDestinationPolicy) error {
	c.LogDestinations = slices.Clone(base.LogDestinations)
	c.logDestinationRuntime = nil
	if p == nil {
		return nil
	}
	if err := p.Validate(); err != nil {
		return err
	}
	templates := map[string]LogDestination{}
	for _, d := range base.LogDestinations {
		templates[d.ID] = d
	}
	resolved := make([]LogDestination, 0, len(*p))
	for _, row := range *p {
		d, ok := templates[row.TemplateID]
		if !ok {
			return errors.New("unknown destination template")
		}
		d.ID, d.FlushSeconds, d.MaxBatch, d.Prefix, d.Service = row.ID, row.FlushSeconds, row.MaxBatch, row.Prefix, row.Service
		resolved = append(resolved, d)
	}
	boot := base.IntegrationPolicySettings().LogDestinations
	c.LogDestinations = resolved
	c.logDestinationRuntime = &logDestinationRuntime{policy: CloneLogDestinationPolicy(*p), boot: cloneLogPolicySettings(boot)}
	return c.ValidateLogDestinations()
}
func (c *Config) LogDestinationOverride() *LogDestinationPolicy {
	if c.logDestinationRuntime == nil {
		return nil
	}
	p := CloneLogDestinationPolicy(c.logDestinationRuntime.policy)
	return &p
}
func (c *Config) EffectiveLogDestinationPolicy() LogDestinationPolicy {
	out := make(LogDestinationPolicy, 0, len(c.LogDestinations))
	for i, d := range c.LogDestinations {
		template := d.ID
		if c.logDestinationRuntime != nil {
			template = c.logDestinationRuntime.policy[i].TemplateID
		}
		out = append(out, LogDestinationBinding{ID: d.ID, TemplateID: template, FlushSeconds: d.Flush(), MaxBatch: d.Batch(), Prefix: d.Prefix, Service: d.Service})
	}
	return out
}
func (c *Config) LogDestinationPolicySource() string {
	if c.logDestinationRuntime != nil {
		return "console"
	}
	return "yaml"
}
