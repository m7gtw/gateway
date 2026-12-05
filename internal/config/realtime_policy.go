package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"unicode/utf8"
)

// RealtimePolicy is the complete nonsecret runtime replacement of four existing
// YAML controls. Zero/empty scalar values use their existing compiled defaults.
// KeySessionLimits is replaced as a whole; an empty object clears it.
type RealtimePolicy struct {
	MaxSession             string         `json:"max_session"`
	MaxSessionsPerKey      int            `json:"max_sessions_per_key"`
	KeySessionLimits       map[string]int `json:"key_session_limits"`
	DefaultMaxOutputTokens int64          `json:"default_max_output_tokens"`
}

func realtimeObject(raw []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("realtime policy must be valid UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	t, e := d.Token()
	if e != nil || t != json.Delim('{') {
		return nil, errors.New("realtime policy must be an object")
	}
	out := map[string]json.RawMessage{}
	for d.More() {
		t, e = d.Token()
		if e != nil {
			return nil, e
		}
		key, ok := t.(string)
		if !ok {
			return nil, errors.New("invalid realtime member")
		}
		if _, ok = out[key]; ok {
			return nil, errors.New("duplicate realtime member")
		}
		var v json.RawMessage
		if e = d.Decode(&v); e != nil {
			return nil, e
		}
		out[key] = v
	}
	if _, e = d.Token(); e != nil {
		return nil, e
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, errors.New("trailing realtime data")
	}
	return out, nil
}
func (p *RealtimePolicy) UnmarshalJSON(raw []byte) error {
	fields, err := realtimeObject(raw)
	if err != nil {
		return err
	}
	if len(fields) != 4 {
		return errors.New("realtime policy requires all four canonical fields")
	}
	var value RealtimePolicy
	for key, rawValue := range fields {
		if bytes.Equal(bytes.TrimSpace(rawValue), []byte("null")) {
			return errors.New("realtime policy fields cannot be null")
		}
		switch key {
		case "max_session":
			err = json.Unmarshal(rawValue, &value.MaxSession)
		case "max_sessions_per_key":
			err = json.Unmarshal(rawValue, &value.MaxSessionsPerKey)
		case "default_max_output_tokens":
			err = json.Unmarshal(rawValue, &value.DefaultMaxOutputTokens)
		case "key_session_limits":
			var entries map[string]json.RawMessage
			entries, err = realtimeObject(rawValue)
			if err == nil {
				value.KeySessionLimits = map[string]int{}
				for id, v := range entries {
					var n int
					if bytes.Equal(bytes.TrimSpace(v), []byte("null")) || json.Unmarshal(v, &n) != nil {
						return errors.New("realtime key limits must be integers")
					}
					value.KeySessionLimits[id] = n
				}
			}
		default:
			return errors.New("unknown realtime policy field")
		}
		if err != nil {
			return errors.New("invalid realtime policy field type")
		}
	}
	if err = value.Validate(); err != nil {
		return err
	}
	*p = value
	return nil
}
func (p RealtimePolicy) raw() RealtimeConfig {
	return RealtimeConfig{MaxSession: p.MaxSession, MaxSessionsPerKey: p.MaxSessionsPerKey, KeySessionLimits: p.KeySessionLimits, DefaultMaxOutputTokens: p.DefaultMaxOutputTokens}
}
func (p RealtimePolicy) Validate() error {
	if p.KeySessionLimits == nil {
		return errors.New("realtime key_session_limits must be an object")
	}
	return p.raw().Validate()
}
func CloneRealtimePolicy(p RealtimePolicy) RealtimePolicy {
	p.KeySessionLimits = maps.Clone(p.KeySessionLimits)
	return p
}
func CloneRealtimeConfig(r RealtimeConfig) RealtimeConfig {
	r.KeySessionLimits = maps.Clone(r.KeySessionLimits)
	if r.runtime != nil {
		p := CloneRealtimePolicy(*r.runtime)
		r.runtime = &p
	}
	return r
}
func (r RealtimeConfig) selected() RealtimeConfig {
	if r.runtime != nil {
		return r.runtime.raw()
	}
	return r
}
func (r RealtimeConfig) WithRuntimePolicy(p *RealtimePolicy) (RealtimeConfig, error) {
	r = CloneRealtimeConfig(r)
	r.runtime = nil
	if p != nil {
		if err := p.Validate(); err != nil {
			return RealtimeConfig{}, err
		}
		v := CloneRealtimePolicy(*p)
		r.runtime = &v
	}
	return r, nil
}
func (r RealtimeConfig) RuntimeOverride() *RealtimePolicy {
	if r.runtime == nil {
		return nil
	}
	v := CloneRealtimePolicy(*r.runtime)
	return &v
}
func (r RealtimeConfig) EffectivePolicy() RealtimePolicy {
	selected := r.selected()
	keys := maps.Clone(selected.KeySessionLimits)
	if keys == nil {
		keys = map[string]int{}
	}
	return RealtimePolicy{MaxSession: r.SessionCeiling().String(), MaxSessionsPerKey: int(applicationPositiveInteger(realtimeSessionsPolicy, int64(selected.MaxSessionsPerKey))), KeySessionLimits: keys, DefaultMaxOutputTokens: r.MaxOutputTokens()}
}
func (r RealtimeConfig) PolicySources() map[string]*string {
	out := map[string]*string{}
	for i, key := range []string{"max_session", "max_sessions_per_key", "key_session_limits", "default_max_output_tokens"} {
		var value *string
		if r.runtime != nil {
			s := "console"
			value = &s
		} else if r.metadata.known {
			s := "default"
			if r.metadata.explicit[i] {
				s = "yaml"
			}
			value = &s
		}
		out[key] = value
	}
	return out
}
