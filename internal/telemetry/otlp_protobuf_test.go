package telemetry

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// field is one decoded protobuf field: a varint/fixed64 number or raw bytes.
type field struct {
	number uint64
	bytes  []byte
}

// decode is a generic wire-format reader, independent of the encoder: it
// returns the fields of one message by number, in order.
func decode(t *testing.T, b []byte) map[int][]field {
	t.Helper()
	out := map[int][]field{}
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			t.Fatal("bad tag")
		}
		b = b[n:]
		number, wire := int(key>>3), int(key&7)
		switch wire {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				t.Fatal("bad varint")
			}
			b = b[n:]
			out[number] = append(out[number], field{number: v})
		case 1:
			if len(b) < 8 {
				t.Fatal("short fixed64")
			}
			out[number] = append(out[number], field{number: binary.LittleEndian.Uint64(b)})
			b = b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || uint64(len(b)-n) < l {
				t.Fatal("bad length")
			}
			out[number] = append(out[number], field{bytes: b[n : n+int(l)]})
			b = b[n+int(l):]
		default:
			t.Fatalf("unexpected wire type %d", wire)
		}
	}
	return out
}

func one(t *testing.T, m map[int][]field, number int) field {
	t.Helper()
	if len(m[number]) != 1 {
		t.Fatalf("field %d occurs %d times", number, len(m[number]))
	}
	return m[number][0]
}

// attrs decodes repeated KeyValue (key 1, value 2: AnyValue string 1, bool 2, int 3, double 4).
func attrs(t *testing.T, kvs []field) map[string]any {
	out := map[string]any{}
	for _, kv := range kvs {
		m := decode(t, kv.bytes)
		value := decode(t, one(t, m, 2).bytes)
		switch {
		case len(value[1]) == 1:
			out[string(one(t, m, 1).bytes)] = string(value[1][0].bytes)
		case len(value[2]) == 1:
			out[string(one(t, m, 1).bytes)] = value[2][0].number == 1
		case len(value[3]) == 1:
			out[string(one(t, m, 1).bytes)] = int64(value[3][0].number)
		case len(value[4]) == 1:
			out[string(one(t, m, 1).bytes)] = math.Float64frombits(value[4][0].number)
		}
	}
	return out
}

func TestLogsProtobufFollowsOTLP(t *testing.T) {
	f := 2.5
	yes := true
	records := []logRecord{{TimeUnixNano: "1762500000123456789", SeverityNumber: 17, SeverityText: "ERROR", Body: anyValue{StringValue: "request_failed"},
		Attributes: []attribute{{Key: "request_id", Value: anyValue{StringValue: "req-1"}}, {Key: "status", Value: anyValue{IntValue: "503"}}, {Key: "ratio", Value: anyValue{DoubleValue: &f}}, {Key: "retried", Value: anyValue{BoolValue: &yes}}},
		TraceID:    "0af7651916cd43dd8448eb211c80319c", SpanID: "b7ad6b7169203331"}}
	request := decode(t, encodeLogsProtobuf(records))
	resourceLogs := decode(t, one(t, request, 1).bytes)
	resource := decode(t, one(t, resourceLogs, 1).bytes)
	if attrs(t, resource[1])["service.name"] != "m7gtw" {
		t.Fatal("resource service.name")
	}
	scopeLogs := decode(t, one(t, resourceLogs, 2).bytes)
	if string(one(t, decode(t, one(t, scopeLogs, 1).bytes), 1).bytes) != "m7gtw" {
		t.Fatal("scope name")
	}
	record := decode(t, one(t, scopeLogs, 2).bytes)
	if one(t, record, 1).number != 1762500000123456789 || one(t, record, 2).number != 17 || string(one(t, record, 3).bytes) != "ERROR" {
		t.Fatal("time/severity", record)
	}
	if string(one(t, decode(t, one(t, record, 5).bytes), 1).bytes) != "request_failed" {
		t.Fatal("body")
	}
	got := attrs(t, record[6])
	if got["request_id"] != "req-1" || got["status"] != int64(503) || got["ratio"] != 2.5 || got["retried"] != true {
		t.Fatal("attributes", got)
	}
	if hex.EncodeToString(one(t, record, 9).bytes) != records[0].TraceID || hex.EncodeToString(one(t, record, 10).bytes) != records[0].SpanID {
		t.Fatal("trace/span IDs")
	}
	// A record without valid IDs carries none, rather than empty bytes.
	bare := decode(t, one(t, decode(t, one(t, decode(t, one(t, decode(t, encodeLogsProtobuf([]logRecord{{TimeUnixNano: "1", Body: anyValue{StringValue: "x"}}})), 1).bytes), 2).bytes), 2).bytes)
	if len(bare[9]) != 0 || len(bare[10]) != 0 {
		t.Fatal("empty IDs encoded")
	}
}

func TestSpansProtobufFollowsOTLP(t *testing.T) {
	spans := []protoSpan{{traceID: "0af7651916cd43dd8448eb211c80319c", spanID: "b7ad6b7169203331", parentID: "00f067aa0ba902b7", name: "POST /v1/chat/completions", kind: 2,
		start: 1762500000000000000, end: 1762500000250000000, attributes: []attribute{{Key: "http.response.status_code", Value: anyValue{IntValue: "502"}}}, errorStatus: true,
		links: []SpanLink{{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", SpanID: "00f067aa0ba902b7"}}},
		{traceID: "0af7651916cd43dd8448eb211c80319c", spanID: "c7ad6b7169203332", name: "ok", kind: 2, start: 1, end: 2}}
	request := decode(t, encodeSpansProtobuf(spans))
	resourceSpans := decode(t, one(t, request, 1).bytes)
	scopeSpans := decode(t, one(t, resourceSpans, 2).bytes)
	if len(scopeSpans[2]) != 2 {
		t.Fatal("span count")
	}
	span := decode(t, scopeSpans[2][0].bytes)
	if hex.EncodeToString(one(t, span, 1).bytes) != spans[0].traceID || hex.EncodeToString(one(t, span, 2).bytes) != spans[0].spanID || hex.EncodeToString(one(t, span, 4).bytes) != spans[0].parentID {
		t.Fatal("IDs")
	}
	if string(one(t, span, 5).bytes) != spans[0].name || one(t, span, 6).number != 2 || one(t, span, 7).number != spans[0].start || one(t, span, 8).number != spans[0].end {
		t.Fatal("name/kind/time")
	}
	if attrs(t, span[9])["http.response.status_code"] != int64(502) {
		t.Fatal("attributes")
	}
	if one(t, decode(t, one(t, span, 15).bytes), 3).number != 2 {
		t.Fatal("error status")
	}
	// A caller link (span store link mode) is Span.links, field 13.
	link := decode(t, one(t, span, 13).bytes)
	if hex.EncodeToString(one(t, link, 1).bytes) != "4bf92f3577b34da6a3ce929d0e0e4736" || hex.EncodeToString(one(t, link, 2).bytes) != "00f067aa0ba902b7" {
		t.Fatal("link IDs")
	}
	second := decode(t, scopeSpans[2][1].bytes)
	if len(second[13]) != 0 {
		t.Fatal("a span without links exports none")
	}
	if len(second[4]) != 0 || len(second[15]) != 0 {
		t.Fatal("a root span without error carries no parent or status")
	}
}

// End to end: the exporters send binary protobuf with its media type, and JSON on request.
func TestExportersSendTheConfiguredEncoding(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	bodies := map[string][]byte{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got[r.URL.Path] = r.Header.Get("Content-Type")
		bodies[r.URL.Path] = b
		mu.Unlock()
	}))
	defer collector.Close()
	h, exporter, err := NewHandler(slog.NewJSONHandler(io.Discard, nil), collector.URL+"/v1/logs", ProtocolProtobuf)
	if err != nil {
		t.Fatal(err)
	}
	slog.New(h).Info("hello", "request_id", "req-9")
	tracer, err := NewTracer(collector.URL+"/v1/traces", ProtocolProtobuf)
	if err != nil {
		t.Fatal(err)
	}
	root := NewRoot("")
	tracer.Record(Span{Context: root, Name: "GET /health", Kind: 2, Started: time.Now(), Ended: time.Now(), StatusCode: 200, RequestID: "req-9"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exporter.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tracer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got["/v1/logs"] != "application/x-protobuf" || got["/v1/traces"] != "application/x-protobuf" {
		t.Fatal("media types", got)
	}
	record := decode(t, one(t, decode(t, one(t, decode(t, one(t, decode(t, bodies["/v1/logs"]), 1).bytes), 2).bytes), 2).bytes)
	if string(one(t, decode(t, one(t, record, 5).bytes), 1).bytes) != "hello" || attrs(t, record[6])["request_id"] != "req-9" {
		t.Fatal("log record")
	}
	span := decode(t, one(t, decode(t, one(t, decode(t, one(t, decode(t, bodies["/v1/traces"]), 1).bytes), 2).bytes), 2).bytes)
	if hex.EncodeToString(one(t, span, 1).bytes) != root.TraceID {
		t.Fatal("span trace ID")
	}
	if _, _, err := NewHandler(slog.NewJSONHandler(io.Discard, nil), collector.URL, "grpc"); err == nil {
		t.Fatal("unknown protocol accepted")
	}
	if _, err := NewTracer(collector.URL, ""); err == nil {
		t.Fatal("empty protocol accepted")
	}
}

// An empty slog.Attr (an optional field left zero) is dropped by slog's own
// handlers; the OTLP export used to send it as an attribute with an empty key.
func TestEmptyAttributeIsNotExported(t *testing.T) {
	var mu sync.Mutex
	var body []byte
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body, _ = io.ReadAll(r.Body)
		mu.Unlock()
	}))
	defer collector.Close()
	h, exporter, err := NewHandler(slog.NewJSONHandler(io.Discard, nil), collector.URL, ProtocolProtobuf)
	if err != nil {
		t.Fatal(err)
	}
	slog.New(h).With(slog.Attr{}).LogAttrs(context.Background(), slog.LevelInfo, "request", slog.String("request_id", "r"), slog.Attr{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exporter.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	record := decode(t, one(t, decode(t, one(t, decode(t, one(t, decode(t, body), 1).bytes), 2).bytes), 2).bytes)
	got := attrs(t, record[6])
	if _, empty := got[""]; empty || len(got) != 1 || got["request_id"] != "r" {
		t.Fatal("attributes", got)
	}
}
