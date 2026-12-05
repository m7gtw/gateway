package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// OTLP ingest (flag otlp_ingest, operator control): POST
// /v1/traces accepts an application's own OpenTelemetry spans, so the
// application's agent, tool and model spans and the gateway's spans form
// one trace. The YAML block `otlp_ingest` is the base of a runtime policy
// the API and the console replace as a whole; it applies from the next
// request.

// What an upload keeps: only the GenAI spans (genai), or also the spans
// without GenAI attributes that connect them to each other and to the
// gateway's spans (genai_and_ancestors, the default), kept with no
// attributes as sub-kind connector.
const (
	OTLPIngestKeepGenAI             = "genai"
	OTLPIngestKeepGenAIAndAncestors = "genai_and_ancestors"
)

// OTLPIngestKeepValues lists the accepted keep values.
var OTLPIngestKeepValues = []string{OTLPIngestKeepGenAI, OTLPIngestKeepGenAIAndAncestors}

// Bounds and defaults of the OTLP ingest settings.
const (
	OTLPIngestDefaultMaxRequestBytes = 4 << 20
	OTLPIngestMinMaxRequestBytes     = 1 << 10
	OTLPIngestMaxMaxRequestBytes     = 32 << 20
	OTLPIngestDefaultMaxSpans        = 1000
	OTLPIngestMaxMaxSpans            = 10000
	OTLPIngestDefaultMaxTraces       = 64
	OTLPIngestMaxMaxTraces           = 1000
	OTLPIngestDefaultMaxConcurrent   = 8
	OTLPIngestMaxMaxConcurrent       = 256
)

// OTLPIngestPolicy is the runtime half: what the API and the console
// replace as a whole.
type OTLPIngestPolicy struct {
	// MaxRequestBytes bounds one body, also after gzip is expanded.
	MaxRequestBytes int `json:"max_request_bytes"`
	// MaxSpansPerRequest bounds the spans one upload carries.
	MaxSpansPerRequest int `json:"max_spans_per_request"`
	// MaxTracesPerRequest bounds the traces one upload touches.
	MaxTracesPerRequest int `json:"max_traces_per_request"`
	// MaxConcurrentUploads bounds the uploads one replica stores at once;
	// past it an upload answers 503 with Retry-After (back-pressure).
	MaxConcurrentUploads int `json:"max_concurrent_uploads"`
	// Keep says which spans are stored.
	Keep string `json:"keep"`
}

var otlpIngestPolicyFields = []string{"max_request_bytes", "max_spans_per_request", "max_traces_per_request", "max_concurrent_uploads", "keep"}

// UnmarshalJSON accepts exactly the canonical members, each once: an
// override is a whole policy, never a partial patch.
func (p *OTLPIngestPolicy) UnmarshalJSON(raw []byte) error {
	fields, err := realtimeObject(raw)
	if err != nil {
		return errors.New("otlp ingest policy must be one JSON object")
	}
	for name := range fields {
		if !slices.Contains(otlpIngestPolicyFields, name) {
			return fmt.Errorf("unknown otlp ingest setting %q", name)
		}
	}
	if len(fields) != len(otlpIngestPolicyFields) {
		return errors.New("otlp ingest policy requires every setting")
	}
	type plain OTLPIngestPolicy
	var v plain
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return errors.New("otlp ingest settings have the wrong types")
	}
	*p = OTLPIngestPolicy(v)
	return nil
}

// Validate checks the bounds.
func (p OTLPIngestPolicy) Validate() error {
	switch {
	case p.MaxRequestBytes < OTLPIngestMinMaxRequestBytes || p.MaxRequestBytes > OTLPIngestMaxMaxRequestBytes:
		return fmt.Errorf("otlp_ingest.max_request_bytes must be %d to %d", OTLPIngestMinMaxRequestBytes, OTLPIngestMaxMaxRequestBytes)
	case p.MaxSpansPerRequest < 1 || p.MaxSpansPerRequest > OTLPIngestMaxMaxSpans:
		return fmt.Errorf("otlp_ingest.max_spans_per_request must be 1 to %d", OTLPIngestMaxMaxSpans)
	case p.MaxTracesPerRequest < 1 || p.MaxTracesPerRequest > OTLPIngestMaxMaxTraces:
		return fmt.Errorf("otlp_ingest.max_traces_per_request must be 1 to %d", OTLPIngestMaxMaxTraces)
	case p.MaxConcurrentUploads < 1 || p.MaxConcurrentUploads > OTLPIngestMaxMaxConcurrent:
		return fmt.Errorf("otlp_ingest.max_concurrent_uploads must be 1 to %d", OTLPIngestMaxMaxConcurrent)
	case !slices.Contains(OTLPIngestKeepValues, p.Keep):
		return errors.New("otlp_ingest.keep must be genai or genai_and_ancestors")
	}
	return nil
}

// OTLPIngestConfig is the YAML block. Zero fields take the defaults.
type OTLPIngestConfig struct {
	MaxRequestBytes      int    `yaml:"max_request_bytes" json:"max_request_bytes,omitempty"`
	MaxSpansPerRequest   int    `yaml:"max_spans_per_request" json:"max_spans_per_request,omitempty"`
	MaxTracesPerRequest  int    `yaml:"max_traces_per_request" json:"max_traces_per_request,omitempty"`
	MaxConcurrentUploads int    `yaml:"max_concurrent_uploads" json:"max_concurrent_uploads,omitempty"`
	Keep                 string `yaml:"keep" json:"keep,omitempty"`
	// override is the runtime policy, nil while the YAML is in force. It
	// is not serialized: the configuration copy carries it over by hand.
	override *OTLPIngestPolicy
}

// Base is the YAML policy with defaults filled.
func (c OTLPIngestConfig) Base() OTLPIngestPolicy {
	return OTLPIngestPolicy{MaxRequestBytes: orDefault(c.MaxRequestBytes, OTLPIngestDefaultMaxRequestBytes), MaxSpansPerRequest: orDefault(c.MaxSpansPerRequest, OTLPIngestDefaultMaxSpans),
		MaxTracesPerRequest: orDefault(c.MaxTracesPerRequest, OTLPIngestDefaultMaxTraces), MaxConcurrentUploads: orDefault(c.MaxConcurrentUploads, OTLPIngestDefaultMaxConcurrent), Keep: orText(c.Keep, OTLPIngestKeepGenAIAndAncestors)}
}

func orText(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// Effective is the policy in force.
func (c OTLPIngestConfig) Effective() OTLPIngestPolicy {
	if c.override != nil {
		return *c.override
	}
	return c.Base()
}

// Override is the runtime policy, nil while the YAML is in force.
func (c OTLPIngestConfig) Override() *OTLPIngestPolicy {
	if c.override == nil {
		return nil
	}
	v := *c.override
	return &v
}

// Sources names where each setting comes from: console, yaml or default.
func (c OTLPIngestConfig) Sources() map[string]string {
	declared := map[string]bool{"max_request_bytes": c.MaxRequestBytes != 0, "max_spans_per_request": c.MaxSpansPerRequest != 0, "max_traces_per_request": c.MaxTracesPerRequest != 0, "max_concurrent_uploads": c.MaxConcurrentUploads != 0, "keep": c.Keep != ""}
	out := map[string]string{}
	for _, name := range otlpIngestPolicyFields {
		switch {
		case c.override != nil:
			out[name] = "console"
		case declared[name]:
			out[name] = "yaml"
		default:
			out[name] = "default"
		}
	}
	return out
}

// WithPolicy returns the block with p as its override, or none for nil.
func (c OTLPIngestConfig) WithPolicy(p *OTLPIngestPolicy) (OTLPIngestConfig, error) {
	c.override = nil
	if p != nil {
		if err := p.Validate(); err != nil {
			return c, err
		}
		v := *p
		c.override = &v
	}
	return c, nil
}

// Validate checks the YAML block, with the flag on or off.
func (c OTLPIngestConfig) Validate() error {
	for _, v := range []struct {
		name     string
		value    int
		min, max int
	}{{"max_request_bytes", c.MaxRequestBytes, OTLPIngestMinMaxRequestBytes, OTLPIngestMaxMaxRequestBytes}, {"max_spans_per_request", c.MaxSpansPerRequest, 1, OTLPIngestMaxMaxSpans}, {"max_traces_per_request", c.MaxTracesPerRequest, 1, OTLPIngestMaxMaxTraces}, {"max_concurrent_uploads", c.MaxConcurrentUploads, 1, OTLPIngestMaxMaxConcurrent}} {
		if v.value != 0 && (v.value < v.min || v.value > v.max) {
			return fmt.Errorf("otlp_ingest.%s must be %d to %d", v.name, v.min, v.max)
		}
	}
	if c.Keep != "" && !slices.Contains(OTLPIngestKeepValues, c.Keep) {
		return errors.New("otlp_ingest.keep must be genai or genai_and_ancestors")
	}
	return nil
}
