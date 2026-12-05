package telemetry

import (
	"encoding/binary"
	"encoding/hex"
	"math"
	"strconv"
)

// OTLP/HTTP binary protobuf, the encoding every OTLP receiver must accept
// (some, such as Vector, accept no other). This is a minimal hand-written
// encoder for the messages the gateway sends, with the field numbers of
// opentelemetry-proto v1: collector/{logs,trace}/v1 Export*ServiceRequest,
// resource/v1 Resource, common/v1 KeyValue/AnyValue/InstrumentationScope,
// logs/v1 ResourceLogs/ScopeLogs/LogRecord and trace/v1 ResourceSpans/
// ScopeSpans/Span/Status. No dependency is added for it.

const (
	wireVarint  = 0
	wireFixed64 = 1
	wireBytes   = 2
)

type protoBuffer []byte

func (b *protoBuffer) tag(field, wire int) {
	*b = binary.AppendUvarint(*b, uint64(field)<<3|uint64(wire)) // #nosec G115 -- constant field numbers and wire types
}

func (b *protoBuffer) varint(field int, value uint64) {
	b.tag(field, wireVarint)
	*b = binary.AppendUvarint(*b, value)
}

func (b *protoBuffer) fixed64(field int, value uint64) {
	b.tag(field, wireFixed64)
	*b = binary.LittleEndian.AppendUint64(*b, value)
}

func (b *protoBuffer) bytes(field int, value []byte) {
	b.tag(field, wireBytes)
	*b = binary.AppendUvarint(*b, uint64(len(value)))
	*b = append(*b, value...)
}

func (b *protoBuffer) string(field int, value string) {
	b.bytes(field, []byte(value))
}

// message appends a nested message built by fill.
func (b *protoBuffer) message(field int, fill func(*protoBuffer)) {
	var inner protoBuffer
	fill(&inner)
	b.bytes(field, inner)
}

// common/v1 AnyValue: string_value 1, bool_value 2, int_value 3, double_value 4,
// array_value 5 (ArrayValue: repeated AnyValue values 1).
func (b *protoBuffer) anyValue(v anyValue) {
	switch {
	case v.ArrayValue != nil:
		b.message(5, func(array *protoBuffer) {
			for _, item := range v.ArrayValue.Values {
				array.message(1, func(value *protoBuffer) { value.anyValue(item) })
			}
		})
	case v.BoolValue != nil:
		value := uint64(0)
		if *v.BoolValue {
			value = 1
		}
		b.varint(2, value)
	case v.IntValue != "":
		n, err := strconv.ParseInt(v.IntValue, 10, 64)
		if err != nil {
			b.string(1, v.IntValue)
			return
		}
		b.varint(3, uint64(n)) // #nosec G115 -- protobuf int64 is encoded as its two's complement
	case v.DoubleValue != nil:
		b.fixed64(4, math.Float64bits(*v.DoubleValue))
	default:
		b.string(1, v.StringValue)
	}
}

// common/v1 KeyValue: key 1, value 2.
func (b *protoBuffer) attributes(field int, attrs []attribute) {
	for _, a := range attrs {
		b.message(field, func(kv *protoBuffer) {
			kv.string(1, a.Key)
			kv.message(2, func(value *protoBuffer) { value.anyValue(a.Value) })
		})
	}
}

// resource/v1 Resource (attributes 1) and common/v1 InstrumentationScope (name 1),
// fields 1 and 2 of ResourceLogs/ResourceSpans and of ScopeLogs/ScopeSpans.
func (b *protoBuffer) resourceAndScope(scopeField int, items func(*protoBuffer)) {
	b.message(1, func(resource *protoBuffer) {
		resource.attributes(1, resourceAttributes())
	})
	b.message(scopeField, func(scope *protoBuffer) {
		scope.message(1, func(s *protoBuffer) { s.string(1, "m7gtw") })
		items(scope)
	})
}

func hexBytes(value string) []byte {
	decoded, err := hex.DecodeString(value)
	if err != nil {
		return nil
	}
	return decoded
}

func unixNano(value string) uint64 {
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// encodeLogsProtobuf builds collector/logs/v1 ExportLogsServiceRequest.
func encodeLogsProtobuf(records []logRecord) []byte {
	var out protoBuffer
	out.message(1, func(resourceLogs *protoBuffer) { // resource_logs
		resourceLogs.resourceAndScope(2, func(scopeLogs *protoBuffer) { // scope_logs
			for _, r := range records {
				scopeLogs.message(2, func(record *protoBuffer) { // log_records
					record.fixed64(1, unixNano(r.TimeUnixNano)) // time_unix_nano
					record.varint(2, uint64(r.SeverityNumber))  // #nosec G115 -- severity_number, OTLP 1..24
					record.string(3, r.SeverityText)            // severity_text
					record.message(5, func(body *protoBuffer) { body.anyValue(r.Body) })
					record.attributes(6, r.Attributes)
					if id := hexBytes(r.TraceID); len(id) == 16 {
						record.bytes(9, id) // trace_id
					}
					if id := hexBytes(r.SpanID); len(id) == 8 {
						record.bytes(10, id) // span_id
					}
				})
			}
		})
	})
	return out
}

type protoSpan struct {
	traceID, spanID, parentID string
	name                      string
	kind                      int
	start, end                uint64
	attributes                []attribute
	errorStatus               bool
	links                     []SpanLink
	events                    []protoEvent
}

// protoEvent is a trace/v1 Span.Event.
type protoEvent struct {
	time       uint64
	name       string
	attributes []attribute
}

// encodeSpansProtobuf builds collector/trace/v1 ExportTraceServiceRequest.
func encodeSpansProtobuf(spans []protoSpan) []byte {
	var out protoBuffer
	out.message(1, func(resourceSpans *protoBuffer) { // resource_spans
		resourceSpans.resourceAndScope(2, func(scopeSpans *protoBuffer) { // scope_spans
			for _, s := range spans {
				scopeSpans.message(2, func(span *protoBuffer) { // spans
					span.bytes(1, hexBytes(s.traceID))
					span.bytes(2, hexBytes(s.spanID))
					if s.parentID != "" {
						span.bytes(4, hexBytes(s.parentID)) // parent_span_id
					}
					span.string(5, s.name)
					span.varint(6, uint64(s.kind)) // #nosec G115 -- OTLP span kind 0..5
					span.fixed64(7, s.start)       // start_time_unix_nano
					span.fixed64(8, s.end)         // end_time_unix_nano
					span.attributes(9, s.attributes)
					for _, e := range s.events {
						span.message(11, func(event *protoBuffer) { // events
							event.fixed64(1, e.time) // time_unix_nano
							event.string(2, e.name)
							event.attributes(3, e.attributes)
						})
					}
					for _, l := range s.links {
						span.message(13, func(link *protoBuffer) { // links
							link.bytes(1, hexBytes(l.TraceID))
							link.bytes(2, hexBytes(l.SpanID))
							link.attributes(4, linkAttributes(l))
						})
					}
					if s.errorStatus {
						span.message(15, func(status *protoBuffer) { status.varint(3, 2) }) // STATUS_CODE_ERROR
					}
				})
			}
		})
	})
	return out
}
