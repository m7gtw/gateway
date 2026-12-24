package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// SpanContext carries W3C trace context across the gateway's HTTP boundary.
type SpanContext struct {
	TraceID   string
	SpanID    string
	ParentID  string
	Flags     string
	RequestID string
	// Identity is the request's resolved identity, shared by every span
	// derived from its root (Child copies the pointer): log records and
	// exported spans carry the whole hierarchy from it. Nil outside a
	// request; filled as authentication resolves it.
	Identity *Identity
}

// Identity is the identity hierarchy of a request: key, principal (a user
// or a service account), team and the team's organization (the tenant in
// organization_admins mode). Values are identifiers, never secrets.
type Identity struct {
	KeyID, Principal, Team, Organization        string
	ProjectID, KeyCreatedBy, OwnerKind, OwnerID string
}

type contextKey struct{}

func FromContext(ctx context.Context) SpanContext {
	v, _ := ctx.Value(contextKey{}).(SpanContext)
	return v
}

func ContextWithSpan(ctx context.Context, span SpanContext) context.Context {
	return context.WithValue(ctx, contextKey{}, span)
}

func NewRoot(incoming string) SpanContext {
	traceID, parentID, flags, ok := ParseTraceparent(incoming)
	if !ok {
		traceID, flags = randomHex(16), "01"
	}
	return SpanContext{TraceID: traceID, SpanID: randomHex(8), ParentID: parentID, Flags: flags}
}

func (s SpanContext) Child() SpanContext {
	return SpanContext{TraceID: s.TraceID, SpanID: randomHex(8), ParentID: s.SpanID, Flags: s.Flags, RequestID: s.RequestID, Identity: s.Identity}
}

func (s SpanContext) Traceparent() string {
	return "00-" + s.TraceID + "-" + s.SpanID + "-" + s.Flags
}

func ValidTraceID(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id || id == strings.Repeat("0", 32) {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func ParseTraceparent(v string) (traceID, parentID, flags string, ok bool) {
	p := strings.Split(v, "-")
	if len(p) != 4 || p[0] != "00" || len(p[1]) != 32 || len(p[2]) != 16 || len(p[3]) != 2 {
		return "", "", "", false
	}
	for _, part := range p[1:] {
		if strings.ToLower(part) != part {
			return "", "", "", false
		}
		if _, err := hex.DecodeString(part); err != nil {
			return "", "", "", false
		}
	}
	// Any trace-flags byte is accepted: W3C Trace Context has receivers
	// ignore the bits they do not know, and level 2 defines 0x02 (random),
	// which the OpenTelemetry SDKs set (03). Refusing it started a new
	// trace for every such caller (found by running a proxy and
	// an agent framework in front of the gateway). The flags are kept as
	// received, the trace ID being the caller's.
	if p[1] == strings.Repeat("0", 32) || p[2] == strings.Repeat("0", 16) {
		return "", "", "", false
	}
	return p[1], p[2], p[3], true
}

func randomHex(size int) string {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		panic(err) // CSPRNG failure is fatal for trace and request identity.
	}
	return hex.EncodeToString(b)
}

type Span struct {
	ClientAddress string
	TimeoutKind   string
	Context       SpanContext
	Name          string
	Kind          int
	Started       time.Time
	Ended         time.Time
	StatusCode    int
	// ExpectedStatus marks a 5xx that is not a failure of the request (the
	// 504 of a cache-only miss): the span keeps its status code and is not
	// an error.
	ExpectedStatus bool
	// StreamCut is how an answer that had started ended early (provider,
	// client or gateway), exported as gateway.stream_cut; the span is then
	// an error whatever its HTTP status.
	StreamCut string
	RequestID string
	Provider  string
	Model     string
	// WireAPI is the OpenAI API an attempt used (chat_completions or
	// responses), exported as openai.api.type; empty elsewhere.
	WireAPI string
	// GenAI, when set, carries the GenAI semantic-convention attributes of
	// a model call and replaces Provider and Model.
	GenAI *GenAI
	// Links point at related spans of other traces. The gateway sets one
	// when it starts its own trace for a request that arrived with a
	// caller's traceparent (span store link mode), so the caller's trace and
	// the gateway's stay joined in any OpenTelemetry backend.
	Links []SpanLink
	// Attributes are extra attributes (string, bool, int, int64 or
	// float64 values), and Events span events; both are set only by
	// spans recorded after the fact, such as evaluation results, and by
	// the MCP Apps resource operations (mcp_apps), never on the model
	// request path.
	Attributes map[string]any
	Events     []SpanEvent
	// identity is the request's identity as it was when the span was
	// recorded, copied on the recording goroutine so the exporter never
	// reads the request's live identity.
	identity Identity
}

// SpanLink is an OTLP span link: the trace and span IDs of a related span.
// Relation, when set, says how the two relate (evaluates, evaluated_by:
// a judge run and what it judged) and is exported as the link
// attribute gateway.link.relation.
type SpanLink struct {
	TraceID, SpanID string
	Relation        string
}

// linkAttributes are a link's exported attributes.
func linkAttributes(l SpanLink) []attribute {
	if l.Relation == "" {
		return nil
	}
	return []attribute{{Key: "gateway.link.relation", Value: anyValue{StringValue: l.Relation}}}
}

// SpanEvent is an OTLP span event.
type SpanEvent struct {
	Name       string
	Time       time.Time
	Attributes map[string]any
}

// extraAttributes encodes a map of attributes in key order (deterministic
// payloads); unsupported value types are skipped.
func extraAttributes(m map[string]any) []attribute {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]attribute, 0, len(keys))
	for _, k := range keys {
		var v anyValue
		switch x := m[k].(type) {
		case string:
			v.StringValue = x
		case bool:
			b := x
			v.BoolValue = &b
		case int:
			v.IntValue = strconv.Itoa(x)
		case int64:
			v.IntValue = strconv.FormatInt(x, 10)
		case float64:
			f := x
			v.DoubleValue = &f
		default:
			continue
		}
		out = append(out, attribute{Key: k, Value: v})
	}
	return out
}

// spanAttributes builds the exported attributes of one span. Without GenAI,
// Provider and Model are gateway identifiers (a connection ID, an alias or
// a configured tool), never gen_ai.* values they do not mean.
func spanAttributes(s Span) []attribute {
	attrs := []attribute{{Key: "request.id", Value: anyValue{StringValue: s.RequestID}}, {Key: "http.response.status_code", Value: anyValue{IntValue: intString(int64(s.StatusCode))}}}
	if s.ClientAddress != "" {
		attrs = append(attrs, attribute{Key: "client.address", Value: anyValue{StringValue: s.ClientAddress}})
	}
	if s.GenAI != nil {
		attrs = append(attrs, s.GenAI.attributes()...)
	} else {
		if s.Provider != "" {
			attrs = append(attrs, attribute{Key: "gateway.provider.id", Value: anyValue{StringValue: s.Provider}})
		}
		if s.Model != "" {
			attrs = append(attrs, attribute{Key: "gateway.model", Value: anyValue{StringValue: s.Model}})
		}
	}
	if s.TimeoutKind != "" {
		attrs = append(attrs, attribute{Key: "gateway.timeout_kind", Value: anyValue{StringValue: s.TimeoutKind}})
	}
	if s.WireAPI != "" {
		attrs = append(attrs, attribute{Key: "openai.api.type", Value: anyValue{StringValue: s.WireAPI}})
	}
	if s.StreamCut != "" {
		attrs = append(attrs, attribute{Key: "gateway.stream_cut", Value: anyValue{StringValue: s.StreamCut}})
	}
	attrs = append(attrs, extraAttributes(s.Attributes)...)
	if link := consoleLink(s.Context.TraceID, s.Context.SpanID); link != "" {
		attrs = append(attrs, attribute{Key: "gateway.console.url", Value: anyValue{StringValue: link}})
	}
	id := s.identity
	for _, a := range [...]struct{ key, value string }{{"gateway.key.id", id.KeyID}, {"gateway.principal", id.Principal}, {"gateway.team.id", id.Team}, {"gateway.organization.id", id.Organization}, {"gateway.project.id", id.ProjectID}, {"gateway.key.created_by", id.KeyCreatedBy}, {"gateway.owner.kind", id.OwnerKind}, {"gateway.owner.id", id.OwnerID}} {
		if a.value != "" {
			attrs = append(attrs, attribute{Key: a.key, Value: anyValue{StringValue: a.value}})
		}
	}
	return attrs
}

// spanFailed marks a span's status as an error: a 5xx, an answer cut after
// it started (its status is the 200 already sent), or a client span of a
// model call that ended in an error type (a provider 4xx included, as on
// HTTP client spans).
func spanFailed(s Span) bool {
	return s.StatusCode >= 500 && !s.ExpectedStatus || s.StreamCut != "" || s.GenAI != nil && s.GenAI.ErrorType != "" && s.Kind == 3
}

// Tracer exports bounded OTLP/HTTP batches, binary protobuf or JSON. Telemetry
// failure never blocks traffic.
type Tracer struct {
	endpoint   string
	protobuf   bool
	queue      chan Span
	stop       chan struct{}
	done       chan struct{}
	once       sync.Once
	dropped    atomic.Uint64
	client     *http.Client
	diagnostic *slog.Logger
}

func NewTracer(endpoint, protocol string, diagnostics ...*slog.Logger) (*Tracer, error) {
	if protocol != ProtocolProtobuf && protocol != ProtocolJSON {
		return nil, errors.New("OTLP protocol must be http/protobuf or http/json")
	}
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		return nil, errors.New("OTLP traces endpoint must be HTTP(S)")
	}
	t := &Tracer{endpoint: endpoint, protobuf: protocol == ProtocolProtobuf, queue: make(chan Span, 1024), stop: make(chan struct{}), done: make(chan struct{}), client: &http.Client{Timeout: 5 * time.Second}}
	if len(diagnostics) != 0 {
		t.diagnostic = diagnostics[0]
	} else {
		t.diagnostic = slog.Default()
	}
	go t.run()
	return t, nil
}

func (t *Tracer) Record(span Span) {
	if t == nil {
		return
	}
	if span.Context.Identity != nil {
		span.identity = *span.Context.Identity
	}
	select {
	case t.queue <- span:
	default:
		t.dropped.Add(1)
	}
}

func (t *Tracer) Dropped() uint64 { return t.dropped.Load() }

func (t *Tracer) Shutdown(ctx context.Context) error {
	t.once.Do(func() { close(t.stop) })
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *Tracer) run() {
	defer close(t.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	batch := make([]Span, 0, 100)
	flush := func() {
		if len(batch) > 0 {
			t.send(batch)
			batch = batch[:0]
		}
	}
	for {
		select {
		case span := <-t.queue:
			batch = append(batch, span)
			if len(batch) >= 100 {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-t.stop:
			for {
				select {
				case span := <-t.queue:
					batch = append(batch, span)
					if len(batch) >= 100 {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

func (t *Tracer) send(spans []Span) {
	items := make([]any, 0, len(spans))
	encoded := make([]protoSpan, 0, len(spans))
	for _, s := range spans {
		attrs := spanAttributes(s)
		item := map[string]any{"traceId": s.Context.TraceID, "spanId": s.Context.SpanID, "name": s.Name, "kind": s.Kind, "startTimeUnixNano": intString(s.Started.UnixNano()), "endTimeUnixNano": intString(s.Ended.UnixNano()), "attributes": attrs}
		if s.Context.ParentID != "" {
			item["parentSpanId"] = s.Context.ParentID
		}
		if spanFailed(s) {
			item["status"] = map[string]any{"code": 2}
		}
		if len(s.Links) > 0 {
			links := make([]map[string]any, 0, len(s.Links))
			for _, l := range s.Links {
				link := map[string]any{"traceId": l.TraceID, "spanId": l.SpanID}
				if la := linkAttributes(l); la != nil {
					link["attributes"] = la
				}
				links = append(links, link)
			}
			item["links"] = links
		}
		var events []protoEvent
		if len(s.Events) > 0 {
			jsonEvents := make([]map[string]any, 0, len(s.Events))
			for _, e := range s.Events {
				ea := extraAttributes(e.Attributes)
				jsonEvents = append(jsonEvents, map[string]any{"timeUnixNano": intString(e.Time.UnixNano()), "name": e.Name, "attributes": ea})
				events = append(events, protoEvent{time: uint64(e.Time.UnixNano()), name: e.Name, attributes: ea}) // #nosec G115 -- after 1970
			}
			item["events"] = jsonEvents
		}
		items = append(items, item)
		encoded = append(encoded, protoSpan{traceID: s.Context.TraceID, spanID: s.Context.SpanID, parentID: s.Context.ParentID, name: s.Name, kind: s.Kind,
			start: uint64(s.Started.UnixNano()), end: uint64(s.Ended.UnixNano()), attributes: attrs, errorStatus: spanFailed(s), links: s.Links, events: events})
	}
	b, contentType := encodeSpansProtobuf(encoded), "application/x-protobuf"
	if !t.protobuf {
		payload := map[string]any{"resourceSpans": []any{map[string]any{"resource": map[string]any{"attributes": resourceAttributes()}, "scopeSpans": []any{map[string]any{"scope": map[string]string{"name": "m7gtw"}, "spans": items}}}}}
		var err error
		if b, err = json.Marshal(payload); err != nil {
			t.exportFailed("encode", 0, len(spans))
			return
		}
		contentType = "application/json"
	}
	req, err := http.NewRequest(http.MethodPost, t.endpoint, bytes.NewReader(b))
	if err != nil {
		t.exportFailed("request", 0, len(spans))
		return
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := t.client.Do(req)
	if err != nil {
		t.exportFailed("transport", 0, len(spans))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.exportFailed("http_status", resp.StatusCode, len(spans))
	}
}

func (t *Tracer) exportFailed(reason string, status, spans int) {
	t.dropped.Add(uint64(spans)) // #nosec G115 -- a batch length, never negative
	if t.diagnostic != nil {
		t.diagnostic.ErrorContext(context.Background(), "otlp_traces_export_failed",
			"reason", reason, "status", status, "dropped_spans", spans,
			"error", "OTLP trace batch could not be delivered")
	}
}

func intString(v int64) string { return strconv.FormatInt(v, 10) }
