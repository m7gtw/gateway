package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The span store (flag span_store): the gateway keeps its own
// spans (request, routing decision, provider attempts, cache, guardrails,
// tools) next to the request log. The YAML block `spans` has two halves:
// the runtime policy (sampling, retention, bounds, trace id mode and console
// link templates), which an API or console override replaces as a whole
// and which applies from the next request, and the writer's capacity
// (queue, batch, flush, connections), which is read once at startup.

// Span store keep-always rules: a request matching one is stored even when
// head sampling dropped its trace.
const (
	SpanKeepError            = "error"
	SpanKeepFallback         = "fallback"
	SpanKeepGuardrailFlagged = "guardrail_flagged"
	SpanKeepEvaluated        = "evaluated"
)

// SpanKeepAlwaysValues lists the accepted keep_always values in order.
var SpanKeepAlwaysValues = []string{SpanKeepError, SpanKeepFallback, SpanKeepGuardrailFlagged, SpanKeepEvaluated}

// Span store engines: where the writer puts spans and every
// span read answers from. database is the transactional database (the
// default); analytics_store writes batches straight to the analytics store
// (ClickHouse today), and the database keeps only what other features join
// on: the request log, the ledger, keys and authorization. Read at startup.
const (
	SpanEngineDatabase       = "database"
	SpanEngineAnalyticsStore = "analytics_store"
)

// SpanEngines lists the accepted spans.engine values.
var SpanEngines = []string{SpanEngineDatabase, SpanEngineAnalyticsStore}

// Trace id modes: join continues the caller's W3C trace id (one tree with
// the caller's own spans); link mints a gateway trace id and keeps the
// caller's ids apart, so a client cannot attach its requests to a trace it
// does not own.
const (
	SpanCallerTraceJoin = "join"
	SpanCallerTraceLink = "link"
)

// Bounds and defaults of the span store settings.
const (
	SpanDefaultRetentionDays      = 14
	SpanMaxRetentionDays          = 3650
	SpanDefaultMaxSpansPerRequest = 64
	SpanMaxSpansPerRequest        = 1024
	SpanDefaultMaxSpansPerTrace   = 2000
	SpanMaxSpansPerTrace          = 100000
	SpanDefaultMaxAttributeBytes  = 2048
	SpanMinAttributeBytes         = 256
	SpanMaxAttributeBytes         = 16384
	SpanDefaultRetainedMaxTraces  = 10000
	SpanMaxRetainedTraces         = 1000000
	SpanMaxLinkTemplateBytes      = 1024
	SpanDefaultQueueSize          = 8192
	SpanMinQueueSize              = 64
	SpanMaxQueueSize              = 1 << 20
	SpanDefaultBatchSize          = 500
	// SpanDefaultAnalyticsBatchSize is the batch default of the analytics
	// store engine: ClickHouse wants few, large inserts (about one per
	// second per table), so at a few thousand spans per second a batch
	// fills about once per flush interval.
	SpanDefaultAnalyticsBatchSize = 5000
	SpanMaxBatchSize              = 10000
	SpanDefaultFlushInterval      = "1s"
	SpanDefaultMaxConnections     = 2
	SpanMaxConnections            = 16
)

// SpanStorePolicy is the runtime half of the span store settings: what the
// API and the console replace as a whole, applied from the next request.
type SpanStorePolicy struct {
	SampleRate         float64  `json:"sample_rate"`
	KeepAlways         []string `json:"keep_always"`
	RetentionDays      int      `json:"retention_days"`
	MaxSpansPerRequest int      `json:"max_spans_per_request"`
	MaxSpansPerTrace   int      `json:"max_spans_per_trace"`
	MaxAttributeBytes  int      `json:"max_attribute_bytes"`
	CallerTrace        string   `json:"caller_trace"`
	LogLinkTemplate    string   `json:"log_link_template"`
	APMLinkTemplate    string   `json:"apm_link_template"`
	RetainedMaxTraces  int      `json:"retained_max_traces"`
}

var spanPolicyFields = []string{"sample_rate", "keep_always", "retention_days", "max_spans_per_request", "max_spans_per_trace", "max_attribute_bytes", "caller_trace", "log_link_template", "apm_link_template", "retained_max_traces"}

// UnmarshalJSON accepts exactly the ten canonical members, each once: an
// override is a whole policy, never a partial patch read with defaults.
func (p *SpanStorePolicy) UnmarshalJSON(raw []byte) error {
	fields, err := realtimeObject(raw)
	if err != nil {
		return errors.New("span store policy must be one JSON object")
	}
	for name := range fields {
		if !slices.Contains(spanPolicyFields, name) {
			return fmt.Errorf("unknown span store setting %q", name)
		}
	}
	if len(fields) != len(spanPolicyFields) {
		return errors.New("span store policy requires every setting")
	}
	type plain SpanStorePolicy
	var v plain
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return errors.New("span store settings have the wrong type")
	}
	for _, name := range []string{"keep_always", "caller_trace", "log_link_template", "apm_link_template"} {
		if string(fields[name]) == "null" {
			return fmt.Errorf("span store setting %q must not be null", name)
		}
	}
	*p = SpanStorePolicy(v)
	return p.Validate()
}

// Validate checks every bound; the same rules apply to YAML and overrides.
func (p SpanStorePolicy) Validate() error {
	if p.SampleRate < 0 || p.SampleRate > 1 || p.SampleRate != p.SampleRate {
		return errors.New("spans.sample_rate must be between 0 and 1")
	}
	seen := map[string]bool{}
	for _, v := range p.KeepAlways {
		if !slices.Contains(SpanKeepAlwaysValues, v) {
			return fmt.Errorf("spans.keep_always accepts %s", strings.Join(SpanKeepAlwaysValues, ", "))
		}
		if seen[v] {
			return errors.New("spans.keep_always lists a value twice")
		}
		seen[v] = true
	}
	switch {
	case p.RetentionDays < 1 || p.RetentionDays > SpanMaxRetentionDays:
		return fmt.Errorf("spans.retention_days must be between 1 and %d", SpanMaxRetentionDays)
	case p.MaxSpansPerRequest < 1 || p.MaxSpansPerRequest > SpanMaxSpansPerRequest:
		return fmt.Errorf("spans.max_spans_per_request must be between 1 and %d", SpanMaxSpansPerRequest)
	case p.MaxSpansPerTrace < 1 || p.MaxSpansPerTrace > SpanMaxSpansPerTrace:
		return fmt.Errorf("spans.max_spans_per_trace must be between 1 and %d", SpanMaxSpansPerTrace)
	case p.MaxAttributeBytes < SpanMinAttributeBytes || p.MaxAttributeBytes > SpanMaxAttributeBytes:
		return fmt.Errorf("spans.max_attribute_bytes must be between %d and %d", SpanMinAttributeBytes, SpanMaxAttributeBytes)
	case p.CallerTrace != SpanCallerTraceJoin && p.CallerTrace != SpanCallerTraceLink:
		return errors.New("spans.caller_trace must be join or link")
	case p.RetainedMaxTraces < 0 || p.RetainedMaxTraces > SpanMaxRetainedTraces:
		return fmt.Errorf("spans.retained_max_traces must be between 0 and %d", SpanMaxRetainedTraces)
	}
	for name, t := range map[string]string{"spans.log_link_template": p.LogLinkTemplate, "spans.apm_link_template": p.APMLinkTemplate} {
		if err := validSpanLinkTemplate(t); err != nil {
			return fmt.Errorf("%s %w", name, err)
		}
	}
	return nil
}

// SpanLinkPlaceholders are the values a link template may name; each is
// replaced with its URL-escaped value when the console builds a link.
var SpanLinkPlaceholders = []string{"{trace_id}", "{span_id}", "{request_id}", "{caller_trace_id}"}

// validSpanLinkTemplate accepts an empty template or an absolute https URL
// (http only for a loopback host) whose only braces are the placeholders,
// so a template can never turn a trace id into script or another scheme.
func validSpanLinkTemplate(t string) error {
	if t == "" {
		return nil
	}
	if len(t) > SpanMaxLinkTemplateBytes {
		return fmt.Errorf("must be at most %d bytes", SpanMaxLinkTemplateBytes)
	}
	probe := t
	for _, p := range SpanLinkPlaceholders {
		probe = strings.ReplaceAll(probe, p, "0")
	}
	if strings.ContainsAny(probe, "{}<>\"' \t\r\n") {
		return errors.New("may contain only the placeholders {trace_id}, {span_id}, {request_id} and {caller_trace_id}")
	}
	u, err := url.Parse(probe)
	if err != nil || u.Host == "" || u.User != nil {
		return errors.New("must be an absolute URL")
	}
	host := u.Hostname()
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return errors.New("must use https (http only for a loopback host)")
	}
	return nil
}

// SpansConfig is the YAML block `spans`. Unset numbers take their defaults;
// sample_rate is a pointer so that an explicit 0 (keep only the
// keep-always requests) is not read as "omitted".
type SpansConfig struct {
	SampleRate *float64 `yaml:"sample_rate" json:"sample_rate,omitempty"`
	// KeepAlways is a pointer so that an explicit empty list (keep nothing
	// beyond the sample) is not read as "omitted".
	KeepAlways         *[]string `yaml:"keep_always" json:"keep_always,omitempty"`
	RetentionDays      int       `yaml:"retention_days" json:"retention_days,omitempty"`
	MaxSpansPerRequest int       `yaml:"max_spans_per_request" json:"max_spans_per_request,omitempty"`
	MaxSpansPerTrace   int       `yaml:"max_spans_per_trace" json:"max_spans_per_trace,omitempty"`
	MaxAttributeBytes  int       `yaml:"max_attribute_bytes" json:"max_attribute_bytes,omitempty"`
	CallerTrace        string    `yaml:"caller_trace" json:"caller_trace,omitempty"`
	LogLinkTemplate    string    `yaml:"log_link_template" json:"log_link_template,omitempty"`
	APMLinkTemplate    string    `yaml:"apm_link_template" json:"apm_link_template,omitempty"`
	RetainedMaxTraces  *int      `yaml:"retained_max_traces" json:"retained_max_traces,omitempty"`
	// The writer's engine and capacity, read at startup.
	Engine         string `yaml:"engine" json:"engine,omitempty"`
	QueueSize      int    `yaml:"queue_size" json:"queue_size,omitempty"`
	BatchSize      int    `yaml:"batch_size" json:"batch_size,omitempty"`
	FlushInterval  string `yaml:"flush_interval" json:"flush_interval,omitempty"`
	MaxConnections int    `yaml:"max_connections" json:"max_connections,omitempty"`
	override       *SpanStorePolicy
	// engineDerived says Engine was chosen by DeriveSpanEngine, not by
	// the YAML.
	engineDerived bool
}

// SpanStoreWriter is the writer's engine and capacity, fixed for the
// process.
type SpanStoreWriter struct {
	Engine         string        `json:"engine"`
	QueueSize      int           `json:"queue_size"`
	BatchSize      int           `json:"batch_size"`
	FlushInterval  string        `json:"flush_interval"`
	MaxConnections int           `json:"max_connections"`
	Flush          time.Duration `json:"-"`
}

// Base is the YAML policy with defaults filled, ignoring any override.
func (c SpansConfig) Base() SpanStorePolicy {
	p := SpanStorePolicy{SampleRate: 1, KeepAlways: slices.Clone(SpanKeepAlwaysValues), RetentionDays: SpanDefaultRetentionDays, MaxSpansPerRequest: SpanDefaultMaxSpansPerRequest, MaxSpansPerTrace: SpanDefaultMaxSpansPerTrace,
		MaxAttributeBytes: SpanDefaultMaxAttributeBytes, CallerTrace: SpanCallerTraceJoin, LogLinkTemplate: c.LogLinkTemplate, APMLinkTemplate: c.APMLinkTemplate, RetainedMaxTraces: SpanDefaultRetainedMaxTraces}
	if c.SampleRate != nil {
		p.SampleRate = *c.SampleRate
	}
	if c.KeepAlways != nil {
		p.KeepAlways = append([]string{}, (*c.KeepAlways)...)
	}
	if c.RetentionDays != 0 {
		p.RetentionDays = c.RetentionDays
	}
	if c.MaxSpansPerRequest != 0 {
		p.MaxSpansPerRequest = c.MaxSpansPerRequest
	}
	if c.MaxSpansPerTrace != 0 {
		p.MaxSpansPerTrace = c.MaxSpansPerTrace
	}
	if c.MaxAttributeBytes != 0 {
		p.MaxAttributeBytes = c.MaxAttributeBytes
	}
	if c.CallerTrace != "" {
		p.CallerTrace = c.CallerTrace
	}
	if c.RetainedMaxTraces != nil {
		p.RetainedMaxTraces = *c.RetainedMaxTraces
	}
	return p
}

// Effective is the policy in force: the override when one is stored, the
// YAML with defaults otherwise.
func (c SpansConfig) Effective() SpanStorePolicy {
	if c.override != nil {
		return c.override.clone()
	}
	return c.Base()
}

func (p SpanStorePolicy) clone() SpanStorePolicy {
	p.KeepAlways = append([]string{}, p.KeepAlways...)
	return p
}

// Keeps reports whether rule is one of the policy's keep-always rules.
func (p SpanStorePolicy) Keeps(rule string) bool { return slices.Contains(p.KeepAlways, rule) }

// Writer is the writer's capacity with defaults filled.
func (c SpansConfig) Writer() SpanStoreWriter {
	w := SpanStoreWriter{Engine: SpanEngineDatabase, QueueSize: SpanDefaultQueueSize, BatchSize: SpanDefaultBatchSize, FlushInterval: SpanDefaultFlushInterval, MaxConnections: SpanDefaultMaxConnections}
	if c.Engine != "" {
		w.Engine = c.Engine
	}
	if c.QueueSize != 0 {
		w.QueueSize = c.QueueSize
	}
	if c.BatchSize != 0 {
		w.BatchSize = c.BatchSize
	} else if w.Engine == SpanEngineAnalyticsStore {
		w.BatchSize = SpanDefaultAnalyticsBatchSize
	}
	if c.FlushInterval != "" {
		w.FlushInterval = c.FlushInterval
	}
	if c.MaxConnections != 0 {
		w.MaxConnections = c.MaxConnections
	}
	w.Flush, _ = time.ParseDuration(w.FlushInterval)
	return w
}

// Validate checks the YAML block (policy and writer) and any override.
func (c SpansConfig) Validate() error {
	if err := c.Base().Validate(); err != nil {
		return err
	}
	if c.override != nil {
		if err := c.override.Validate(); err != nil {
			return err
		}
	}
	w := c.Writer()
	switch {
	case !slices.Contains(SpanEngines, w.Engine):
		return fmt.Errorf("spans.engine must be %s", strings.Join(SpanEngines, " or "))
	case w.QueueSize < SpanMinQueueSize || w.QueueSize > SpanMaxQueueSize:
		return fmt.Errorf("spans.queue_size must be between %d and %d", SpanMinQueueSize, SpanMaxQueueSize)
	case w.BatchSize < 1 || w.BatchSize > SpanMaxBatchSize:
		return fmt.Errorf("spans.batch_size must be between 1 and %d", SpanMaxBatchSize)
	case w.MaxConnections < 1 || w.MaxConnections > SpanMaxConnections:
		return fmt.Errorf("spans.max_connections must be between 1 and %d", SpanMaxConnections)
	}
	d, err := time.ParseDuration(w.FlushInterval)
	if err != nil || d < 100*time.Millisecond || d > time.Minute {
		return errors.New("spans.flush_interval must be a duration from 100ms to 1m")
	}
	return nil
}

// Sources names where each runtime setting comes from: default, yaml or
// console (a stored override replaces the whole policy).
func (c SpansConfig) Sources() map[string]string {
	out := map[string]string{}
	declared := map[string]bool{"sample_rate": c.SampleRate != nil, "keep_always": c.KeepAlways != nil, "retention_days": c.RetentionDays != 0, "max_spans_per_request": c.MaxSpansPerRequest != 0,
		"max_spans_per_trace": c.MaxSpansPerTrace != 0, "max_attribute_bytes": c.MaxAttributeBytes != 0, "caller_trace": c.CallerTrace != "", "log_link_template": c.LogLinkTemplate != "", "apm_link_template": c.APMLinkTemplate != "", "retained_max_traces": c.RetainedMaxTraces != nil}
	for _, name := range spanPolicyFields {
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

// WriterSources names where each startup setting comes from.
func (c SpansConfig) WriterSources() map[string]string {
	src := func(set bool) string {
		if set {
			return "yaml"
		}
		return "default"
	}
	engine := src(c.Engine != "")
	if c.engineDerived {
		engine = "derived"
	}
	return map[string]string{"engine": engine, "queue_size": src(c.QueueSize != 0), "batch_size": src(c.BatchSize != 0), "flush_interval": src(c.FlushInterval != ""), "max_connections": src(c.MaxConnections != 0)}
}

// Override is a copy of the stored override, nil when the YAML is in force.
func (c SpansConfig) Override() *SpanStorePolicy {
	if c.override == nil {
		return nil
	}
	v := c.override.clone()
	return &v
}

// Clone deep-copies the block.
func (c SpansConfig) Clone() SpansConfig {
	if c.SampleRate != nil {
		v := *c.SampleRate
		c.SampleRate = &v
	}
	if c.RetainedMaxTraces != nil {
		v := *c.RetainedMaxTraces
		c.RetainedMaxTraces = &v
	}
	if c.KeepAlways != nil {
		v := append([]string{}, (*c.KeepAlways)...)
		c.KeepAlways = &v
	}
	c.override = c.Override()
	return c
}

// WithPolicy returns the block with p as its override, or with no override
// when p is nil (revert to the YAML).
func (c SpansConfig) WithPolicy(p *SpanStorePolicy) (SpansConfig, error) {
	c = c.Clone()
	c.override = nil
	if p != nil {
		if err := p.Validate(); err != nil {
			return c, err
		}
		v := p.clone()
		c.override = &v
	}
	return c, nil
}

// EngineDerived reports whether spans.engine was derived at startup.
func (c SpansConfig) EngineDerived() bool { return c.engineDerived }

// AnalyticsStoreEngine reports whether spans are written to and read from
// the analytics store (spans.engine: analytics_store).
func (c SpansConfig) AnalyticsStoreEngine() bool { return c.Engine == SpanEngineAnalyticsStore }

// PerRequest is what the request path reads, without copying the policy:
// the span bound and whether caller trace ids are kept apart (link).
func (c *SpansConfig) PerRequest() (maxSpans int, link bool) {
	if p := c.override; p != nil {
		return p.MaxSpansPerRequest, p.CallerTrace == SpanCallerTraceLink
	}
	maxSpans = c.MaxSpansPerRequest
	if maxSpans == 0 {
		maxSpans = SpanDefaultMaxSpansPerRequest
	}
	return maxSpans, c.CallerTrace == SpanCallerTraceLink
}
