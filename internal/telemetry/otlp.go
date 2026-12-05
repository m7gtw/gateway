package telemetry

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Handler preserves JSON logs on stdout and exports bounded OTLP/HTTP batches,
// binary protobuf or JSON.
// It never blocks the request path waiting for a collector.
type Handler struct {
	base   slog.Handler
	export *Exporter
	attrs  []attribute
	prefix string
}

func NewHandler(base slog.Handler, endpoint, protocol string, diagnostics ...*slog.Logger) (*Handler, *Exporter, error) {
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		return nil, nil, errors.New("OTLP logs endpoint must be HTTP(S)")
	}
	if protocol != ProtocolProtobuf && protocol != ProtocolJSON {
		return nil, nil, errors.New("OTLP protocol must be http/protobuf or http/json")
	}
	e := &Exporter{endpoint: endpoint, protobuf: protocol == ProtocolProtobuf, queue: make(chan logRecord, 1024), stop: make(chan struct{}), done: make(chan struct{}), client: &http.Client{Timeout: 5 * time.Second}, diagnostic: slog.New(base)}
	if len(diagnostics) > 0 && diagnostics[0] != nil {
		e.diagnostic = diagnostics[0]
	}
	go e.run()
	return &Handler{base: base, export: e}, e, nil
}

// WithBase is h writing its local records to base instead, with the same
// exporter, bound attributes and group: the direct twin of a queued handler
// (LogQueue).
func (h *Handler) WithBase(base slog.Handler) *Handler {
	return &Handler{base: base, export: h.export, attrs: h.attrs, prefix: h.prefix}
}

func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.base.Enabled(ctx, level)
}
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	copyAttrs := append([]attribute(nil), h.attrs...)
	for _, a := range attrs {
		if a.Equal(slog.Attr{}) { // slog drops an empty attribute; so does the export
			continue
		}
		copyAttrs = append(copyAttrs, attribute{Key: otlpLogAttributeKey(h.prefix, a.Key), Value: encodeValue(a.Value)})
	}
	return &Handler{base: h.base.WithAttrs(attrs), export: h.export, attrs: copyAttrs, prefix: h.prefix}
}
func (h *Handler) WithGroup(name string) slog.Handler {
	prefix := h.prefix
	if name != "" {
		prefix += name + "."
	}
	return &Handler{base: h.base.WithGroup(name), export: h.export, attrs: h.attrs, prefix: prefix}
}

func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	if err := h.base.Handle(ctx, r); err != nil {
		return err
	}
	attrs := append([]attribute(nil), h.attrs...)
	var traceID string
	var spanID string
	r.Attrs(func(a slog.Attr) bool {
		if a.Equal(slog.Attr{}) { // slog drops an empty attribute; so does the export
			return true
		}
		if a.Key == "trace_id" {
			traceID = a.Value.String()
			if traceID == "" {
				return true
			}
		}
		if a.Key == "span_id" {
			spanID = a.Value.String()
		}
		attrs = append(attrs, attribute{Key: otlpLogAttributeKey(h.prefix, a.Key), Value: encodeValue(a.Value)})
		return true
	})
	rec := logRecord{TimeUnixNano: strconv.FormatInt(r.Time.UnixNano(), 10), SeverityNumber: severity(r.Level), SeverityText: r.Level.String(), Body: anyValue{StringValue: r.Message}, Attributes: attrs}
	if b, err := hex.DecodeString(traceID); err == nil && len(b) == 16 {
		rec.TraceID = traceID
	}
	if b, err := hex.DecodeString(spanID); err == nil && len(b) == 8 {
		rec.SpanID = spanID
	}
	select {
	case h.export.queue <- rec:
	default:
		h.export.dropped.Add(1)
	}
	return nil
}

func otlpLogAttributeKey(prefix, key string) string {
	if prefix == "" && key == "client_ip" {
		return "client.address"
	}
	return prefix + key
}

func severity(level slog.Level) int {
	if level >= slog.LevelError {
		return 17
	}
	if level >= slog.LevelWarn {
		return 13
	}
	if level >= slog.LevelInfo {
		return 9
	}
	return 5
}

type anyValue struct {
	StringValue string   `json:"stringValue,omitempty"`
	IntValue    string   `json:"intValue,omitempty"`
	DoubleValue *float64 `json:"doubleValue,omitempty"`
	BoolValue   *bool    `json:"boolValue,omitempty"`
	// ArrayValue carries string arrays such as gen_ai.response.finish_reasons.
	ArrayValue *arrayValue `json:"arrayValue,omitempty"`
}

type arrayValue struct {
	Values []anyValue `json:"values"`
}

func encodeValue(v slog.Value) anyValue {
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindBool:
		b := v.Bool()
		return anyValue{BoolValue: &b}
	case slog.KindInt64:
		return anyValue{IntValue: strconv.FormatInt(v.Int64(), 10)}
	case slog.KindUint64:
		return anyValue{IntValue: strconv.FormatUint(v.Uint64(), 10)}
	case slog.KindFloat64:
		f := v.Float64()
		return anyValue{DoubleValue: &f}
	default:
		return anyValue{StringValue: v.String()}
	}
}

type attribute struct {
	Key   string   `json:"key"`
	Value anyValue `json:"value"`
}
type logRecord struct {
	TimeUnixNano   string      `json:"timeUnixNano"`
	SeverityNumber int         `json:"severityNumber"`
	SeverityText   string      `json:"severityText"`
	Body           anyValue    `json:"body"`
	Attributes     []attribute `json:"attributes,omitempty"`
	TraceID        string      `json:"traceId,omitempty"`
	SpanID         string      `json:"spanId,omitempty"`
}

// The two OTLP/HTTP encodings, as config names them.
const (
	ProtocolProtobuf = "http/protobuf"
	ProtocolJSON     = "http/json"
)

type Exporter struct {
	endpoint   string
	protobuf   bool
	queue      chan logRecord
	stop       chan struct{}
	done       chan struct{}
	client     *http.Client
	diagnostic *slog.Logger
	dropped    atomic.Uint64
	once       sync.Once
}

func (e *Exporter) Dropped() uint64 { return e.dropped.Load() }

func (e *Exporter) Shutdown(ctx context.Context) error {
	e.once.Do(func() { close(e.stop) })
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Exporter) run() {
	defer close(e.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	batch := make([]logRecord, 0, 100)
	flush := func() {
		if len(batch) > 0 {
			e.send(batch)
			batch = batch[:0]
		}
	}
	for {
		select {
		case record := <-e.queue:
			batch = append(batch, record)
			if len(batch) >= 100 {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-e.stop:
			for {
				select {
				case record := <-e.queue:
					batch = append(batch, record)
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

func (e *Exporter) send(records []logRecord) {
	b, contentType := encodeLogsProtobuf(records), "application/x-protobuf"
	if !e.protobuf {
		payload := map[string]any{"resourceLogs": []any{map[string]any{
			"resource":  map[string]any{"attributes": resourceAttributes()},
			"scopeLogs": []any{map[string]any{"scope": map[string]string{"name": "m7gtw"}, "logRecords": records}},
		}}}
		var err error
		if b, err = json.Marshal(payload); err != nil {
			e.exportFailed("encode", 0, len(records))
			return
		}
		contentType = "application/json"
	}
	req, err := http.NewRequest(http.MethodPost, e.endpoint, bytes.NewReader(b))
	if err != nil {
		e.exportFailed("request", 0, len(records))
		return
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := e.client.Do(req)
	if err != nil {
		e.exportFailed("transport", 0, len(records))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		e.exportFailed("http_status", resp.StatusCode, len(records))
	}
}

// Export failures use the existing base JSON handler, bypassing this
// exporter's queue. Sending the diagnostic to the failed exporter would
// recursively generate more failures. Endpoints and upstream text are private.
func (e *Exporter) exportFailed(reason string, status, records int) {
	e.dropped.Add(uint64(records)) // #nosec G115 -- a batch length, never negative
	if e.diagnostic != nil {
		e.diagnostic.ErrorContext(context.Background(), "otlp_logs_export_failed",
			"reason", reason, "status", status, "dropped_records", records,
			"error", "OTLP log batch could not be delivered")
	}
}
