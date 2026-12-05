package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
)

// The OTLP trace export as the ingest reads it, decoded from
// OTLP/HTTP protobuf or JSON into one model. Only what the mapping reads is
// kept; a value of an unknown shape is skipped, never guessed. Identifiers
// are lowercase hex, whatever the encoding carried: bytes in protobuf, hex
// (the OTLP JSON rule) or base64 (what a generic protobuf-to-JSON encoder
// writes) in JSON; an identifier of the wrong size reads as invalid.

// otlpAny is one OTLP AnyValue.
type otlpAny struct {
	kind  byte // 's' string, 'b' bool, 'i' int, 'd' double, 'a' array, 'k' kvlist, 'y' bytes, 0 empty
	str   string
	num   int64
	float float64
	flag  bool
	list  []otlpAny
	kvs   []otlpKV
}

type otlpKV struct {
	key   string
	value otlpAny
}

type otlpEvent struct {
	name  string
	time  uint64
	attrs []otlpKV
}

type otlpLink struct {
	traceID, spanID string
}

type otlpIngestSpan struct {
	traceID, spanID, parentID string
	// badID: an identifier was present but unusable.
	badID      bool
	name       string
	kind       int
	start, end uint64
	timed      bool
	attrs      []otlpKV
	events     []otlpEvent
	links      []otlpLink
	statusCode int
}

type otlpIngestScope struct {
	name, version string
	spans         []otlpIngestSpan
}

type otlpIngestResource struct {
	attrs  []otlpKV
	scopes []otlpIngestScope
}

var (
	errOTLPMalformed    = errors.New("malformed OTLP trace export")
	errOTLPTooManySpans = errors.New("too many spans")
	errOTLPTooComplex   = errors.New("too many values")
)

// Bounds of what one upload decodes to, applied while decoding so a small
// body cannot expand into a large heap: the spans (the policy's
// max_spans_per_request), the attributes, events and links of one span, the
// items of one array or map value, and a budget of values for the whole
// upload. Past the span bound or the budget the upload is refused (413);
// past a per-span cap the rest is skipped.
const (
	otlpMaxAttrs     = 128
	otlpMaxEvents    = 32
	otlpMaxLinks     = 16
	otlpMaxListItems = 64
	otlpValueBudget  = 256 // values per span the budget allows, beside a fixed allowance
)

// otlpDecoder carries the bounds of one upload.
type otlpDecoder struct {
	maxSpans, spans int
	budget          int
}

func newOTLPDecoder(maxSpans int) *otlpDecoder {
	return &otlpDecoder{maxSpans: maxSpans, budget: maxSpans*otlpValueBudget + 4096}
}

// spend takes n values from the budget.
func (d *otlpDecoder) spend(n int) error {
	d.budget -= n
	if d.budget < 0 {
		return errOTLPTooComplex
	}
	return nil
}

// span counts one span against the bound.
func (d *otlpDecoder) span() error {
	d.spans++
	if d.spans > d.maxSpans {
		return errOTLPTooManySpans
	}
	return d.spend(1)
}

// --- protobuf ---

// pbReader walks one protobuf message.
type pbReader struct {
	b   []byte
	err error
}

func (p *pbReader) varint() uint64 {
	v, n := binary.Uvarint(p.b)
	if n <= 0 {
		p.err = errOTLPMalformed
		p.b = nil
		return 0
	}
	p.b = p.b[n:]
	return v
}

// next reads a field header; ok false at the end or on an error.
func (p *pbReader) next() (field int, wire int, ok bool) {
	if p.err != nil || len(p.b) == 0 {
		return 0, 0, false
	}
	tag := p.varint()
	if p.err != nil {
		return 0, 0, false
	}
	if tag>>3 > 1<<29 {
		p.err = errOTLPMalformed
		return 0, 0, false
	}
	field, wire = int(tag>>3), int(tag&7)
	if field == 0 {
		p.err = errOTLPMalformed
		return 0, 0, false
	}
	return field, wire, true
}

func (p *pbReader) bytes() []byte {
	n := p.varint()
	if p.err != nil || n > uint64(len(p.b)) {
		p.err = errOTLPMalformed
		return nil
	}
	v := p.b[:n]
	p.b = p.b[n:]
	return v
}

func (p *pbReader) fixed64() uint64 {
	if len(p.b) < 8 {
		p.err = errOTLPMalformed
		return 0
	}
	v := binary.LittleEndian.Uint64(p.b)
	p.b = p.b[8:]
	return v
}

func (p *pbReader) skip(wire int) {
	switch wire {
	case 0:
		p.varint()
	case 1:
		p.fixed64()
	case 2:
		p.bytes()
	case 5:
		if len(p.b) < 4 {
			p.err = errOTLPMalformed
			return
		}
		p.b = p.b[4:]
	default:
		p.err = errOTLPMalformed
	}
}

// sub reads a nested message and returns its reader; a nested reader's
// error is the parent's.
func (p *pbReader) sub() *pbReader { return &pbReader{b: p.bytes(), err: p.err} }

// pbID is a protobuf identifier as lowercase hex: empty when absent, bad
// when not of size n.
func pbID(b []byte, n int) (string, bool) {
	if len(b) == 0 {
		return "", true
	}
	if len(b) != n {
		return "", false
	}
	return hex.EncodeToString(b), true
}

// decodeOTLPProtobuf reads an ExportTraceServiceRequest within the bounds
// of d.
func decodeOTLPProtobuf(raw []byte, d *otlpDecoder) ([]otlpIngestResource, error) {
	var out []otlpIngestResource
	p := &pbReader{b: raw}
	for {
		f, w, ok := p.next()
		if !ok {
			break
		}
		if f == 1 && w == 2 {
			rs, err := d.pbResourceSpans(p.sub())
			if err != nil {
				return nil, err
			}
			out = append(out, rs)
			continue
		}
		p.skip(w)
	}
	return out, p.err
}

func (d *otlpDecoder) pbResourceSpans(p *pbReader) (otlpIngestResource, error) {
	var rs otlpIngestResource
	for {
		f, w, ok := p.next()
		if !ok {
			break
		}
		switch {
		case f == 1 && w == 2: // resource
			r := p.sub()
			for {
				rf, rw, ok := r.next()
				if !ok {
					break
				}
				if rf == 1 && rw == 2 && len(rs.attrs) < otlpMaxAttrs {
					kv, err := d.pbKeyValue(r.sub(), 0)
					if err != nil {
						return rs, err
					}
					rs.attrs = append(rs.attrs, kv)
					continue
				}
				r.skip(rw)
			}
			if r.err != nil {
				return rs, r.err
			}
		case f == 2 && w == 2: // scope_spans
			ss, err := d.pbScopeSpans(p.sub())
			if err != nil {
				return rs, err
			}
			rs.scopes = append(rs.scopes, ss)
		default:
			p.skip(w)
		}
	}
	return rs, p.err
}

func (d *otlpDecoder) pbScopeSpans(p *pbReader) (otlpIngestScope, error) {
	var ss otlpIngestScope
	for {
		f, w, ok := p.next()
		if !ok {
			break
		}
		switch {
		case f == 1 && w == 2: // scope
			r := p.sub()
			for {
				rf, rw, ok := r.next()
				if !ok {
					break
				}
				switch {
				case rf == 1 && rw == 2:
					ss.name = string(r.bytes())
				case rf == 2 && rw == 2:
					ss.version = string(r.bytes())
				default:
					r.skip(rw)
				}
			}
			if r.err != nil {
				return ss, r.err
			}
		case f == 2 && w == 2:
			if err := d.span(); err != nil {
				return ss, err
			}
			sp, err := d.pbSpan(p.sub())
			if err != nil {
				return ss, err
			}
			ss.spans = append(ss.spans, sp)
		default:
			p.skip(w)
		}
	}
	return ss, p.err
}

func (d *otlpDecoder) pbSpan(p *pbReader) (otlpIngestSpan, error) {
	var sp otlpIngestSpan
	var started, ended bool
	for {
		f, w, ok := p.next()
		if !ok {
			break
		}
		switch {
		case f == 1 && w == 2:
			id, good := pbID(p.bytes(), 16)
			sp.traceID, sp.badID = id, sp.badID || !good || id == ""
		case f == 2 && w == 2:
			id, good := pbID(p.bytes(), 8)
			sp.spanID, sp.badID = id, sp.badID || !good || id == ""
		case f == 4 && w == 2:
			id, good := pbID(p.bytes(), 8)
			sp.parentID, sp.badID = id, sp.badID || !good
		case f == 5 && w == 2:
			sp.name = string(p.bytes())
		case f == 6 && w == 0:
			sp.kind = int(p.varint() & 0xff)
		case f == 7 && w == 1:
			sp.start, started = p.fixed64(), true
		case f == 8 && w == 1:
			sp.end, ended = p.fixed64(), true
		case f == 9 && w == 2 && len(sp.attrs) < otlpMaxAttrs:
			kv, err := d.pbKeyValue(p.sub(), 0)
			if err != nil {
				return sp, err
			}
			sp.attrs = append(sp.attrs, kv)
		case f == 11 && w == 2 && len(sp.events) < otlpMaxEvents:
			ev, err := d.pbEvent(p.sub())
			if err != nil {
				return sp, err
			}
			sp.events = append(sp.events, ev)
		case f == 13 && w == 2 && len(sp.links) < otlpMaxLinks:
			r := p.sub()
			var l otlpLink
			for {
				rf, rw, ok := r.next()
				if !ok {
					break
				}
				switch {
				case rf == 1 && rw == 2:
					l.traceID, _ = pbID(r.bytes(), 16)
				case rf == 2 && rw == 2:
					l.spanID, _ = pbID(r.bytes(), 8)
				default:
					r.skip(rw)
				}
			}
			if r.err != nil {
				return sp, r.err
			}
			if l.traceID != "" && l.spanID != "" {
				sp.links = append(sp.links, l)
			}
		case f == 15 && w == 2:
			r := p.sub()
			for {
				rf, rw, ok := r.next()
				if !ok {
					break
				}
				if rf == 3 && rw == 0 {
					sp.statusCode = int(r.varint() & 0xff)
					continue
				}
				r.skip(rw)
			}
			if r.err != nil {
				return sp, r.err
			}
		default:
			p.skip(w)
		}
	}
	sp.timed = started && ended
	return sp, p.err
}

func (d *otlpDecoder) pbEvent(p *pbReader) (otlpEvent, error) {
	var e otlpEvent
	for {
		f, w, ok := p.next()
		if !ok {
			break
		}
		switch {
		case f == 1 && w == 1:
			e.time = p.fixed64()
		case f == 2 && w == 2:
			e.name = string(p.bytes())
		case f == 3 && w == 2 && len(e.attrs) < 8:
			kv, err := d.pbKeyValue(p.sub(), otlpMaxDepth)
			if err != nil {
				return e, err
			}
			e.attrs = append(e.attrs, kv)
		default:
			p.skip(w)
		}
	}
	return e, p.err
}

// otlpMaxDepth bounds nested arrays and maps: a value nested deeper is
// read as empty.
const otlpMaxDepth = 4

func (d *otlpDecoder) pbKeyValue(p *pbReader, depth int) (otlpKV, error) {
	var kv otlpKV
	if err := d.spend(1); err != nil {
		return kv, err
	}
	for {
		f, w, ok := p.next()
		if !ok {
			break
		}
		switch {
		case f == 1 && w == 2:
			kv.key = string(p.bytes())
		case f == 2 && w == 2:
			v, err := d.pbAnyValue(p.sub(), depth)
			if err != nil {
				return kv, err
			}
			kv.value = v
		default:
			p.skip(w)
		}
	}
	return kv, p.err
}

func (d *otlpDecoder) pbAnyValue(p *pbReader, depth int) (otlpAny, error) {
	var v otlpAny
	if err := d.spend(1); err != nil {
		return v, err
	}
	for {
		f, w, ok := p.next()
		if !ok {
			break
		}
		switch {
		case f == 1 && w == 2:
			v = otlpAny{kind: 's', str: string(p.bytes())}
		case f == 2 && w == 0:
			v = otlpAny{kind: 'b', flag: p.varint() != 0}
		case f == 3 && w == 0:
			v = otlpAny{kind: 'i', num: int64(p.varint())} // #nosec G115 -- protobuf int64 is the two's-complement varint: the reinterpretation is the wire format
		case f == 4 && w == 1:
			v = otlpAny{kind: 'd', float: math.Float64frombits(p.fixed64())}
		case (f == 5 || f == 6) && w == 2:
			r := p.sub()
			if depth >= otlpMaxDepth {
				v = otlpAny{}
				if r.err != nil {
					return v, r.err
				}
				continue
			}
			if f == 5 {
				v = otlpAny{kind: 'a'}
			} else {
				v = otlpAny{kind: 'k'}
			}
			for {
				rf, rw, ok := r.next()
				if !ok {
					break
				}
				if rf == 1 && rw == 2 && len(v.list)+len(v.kvs) < otlpMaxListItems {
					if f == 5 {
						item, err := d.pbAnyValue(r.sub(), depth+1)
						if err != nil {
							return v, err
						}
						v.list = append(v.list, item)
					} else {
						item, err := d.pbKeyValue(r.sub(), depth+1)
						if err != nil {
							return v, err
						}
						v.kvs = append(v.kvs, item)
					}
					continue
				}
				r.skip(rw)
			}
			if r.err != nil {
				return v, r.err
			}
		case f == 7 && w == 2:
			v = otlpAny{kind: 'y', str: string(p.bytes())}
		default:
			p.skip(w)
		}
	}
	return v, p.err
}

// --- JSON, streamed ---

// jdec reads OTLP/HTTP JSON token by token, so the bounds apply before a
// value is built: a document is never decoded whole into Go values.
type jdec struct {
	d   *json.Decoder
	lim *otlpDecoder
}

func (j *jdec) tok() (json.Token, error) {
	if err := j.lim.spend(1); err != nil {
		return nil, err
	}
	t, err := j.d.Token()
	if err != nil {
		return nil, errOTLPMalformed
	}
	return t, nil
}

func (j *jdec) delim(want json.Delim) error {
	t, err := j.tok()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != want {
		return errOTLPMalformed
	}
	return nil
}

// skip reads one whole value.
func (j *jdec) skip() error {
	t, err := j.tok()
	if err != nil {
		return err
	}
	d, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	if d == '}' || d == ']' {
		return errOTLPMalformed
	}
	for depth := 1; depth > 0; {
		t, err := j.tok()
		if err != nil {
			return err
		}
		if d, ok := t.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
			} else {
				depth--
			}
		}
	}
	return nil
}

// object calls fn with each key of an object; fn reads (or skips) the
// value. null reads as an empty object.
func (j *jdec) object(fn func(key string) error) error {
	t, err := j.tok()
	if err != nil {
		return err
	}
	if t == nil {
		return nil
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return errOTLPMalformed
	}
	for j.d.More() {
		k, err := j.tok()
		if err != nil {
			return err
		}
		key, ok := k.(string)
		if !ok {
			return errOTLPMalformed
		}
		if err := fn(key); err != nil {
			return err
		}
	}
	return j.delim('}')
}

// array calls fn for each item; null reads as an empty array.
func (j *jdec) array(fn func() error) error {
	t, err := j.tok()
	if err != nil {
		return err
	}
	if t == nil {
		return nil
	}
	if d, ok := t.(json.Delim); !ok || d != '[' {
		return errOTLPMalformed
	}
	for j.d.More() {
		if err := fn(); err != nil {
			return err
		}
	}
	return j.delim(']')
}

// scalar reads a scalar value as text (a string, or a number's literal);
// another value is skipped and reads as absent.
func (j *jdec) scalar() (string, bool, error) {
	if err := j.lim.spend(1); err != nil {
		return "", false, err
	}
	t, err := j.d.Token()
	if err != nil {
		return "", false, errOTLPMalformed
	}
	switch v := t.(type) {
	case string:
		return v, true, nil
	case json.Number:
		return v.String(), true, nil
	case bool:
		return strconv.FormatBool(v), true, nil
	case nil:
		return "", false, nil
	case json.Delim:
		if v == '}' || v == ']' {
			return "", false, errOTLPMalformed
		}
		for depth := 1; depth > 0; {
			t, err := j.tok()
			if err != nil {
				return "", false, err
			}
			if d, ok := t.(json.Delim); ok {
				if d == '{' || d == '[' {
					depth++
				} else {
					depth--
				}
			}
		}
	}
	return "", false, nil
}

// jsonID reads an identifier of n bytes written as hex or as base64.
func jsonID(v string, n int) (string, bool) {
	if v == "" {
		return "", true
	}
	if len(v) == 2*n {
		if b, err := hex.DecodeString(v); err == nil {
			return hex.EncodeToString(b), true
		}
	}
	if b, err := base64.StdEncoding.DecodeString(v); err == nil && len(b) == n {
		return hex.EncodeToString(b), true
	}
	return "", false
}

// jsonEnum reads an enum written as its number or as its name.
func jsonEnum(text string, names []string) int {
	if n, err := strconv.Atoi(text); err == nil && n >= 0 && n < 256 {
		return n
	}
	for i, name := range names {
		if text == name {
			return i
		}
	}
	return 0
}

var spanKindNames = []string{"SPAN_KIND_UNSPECIFIED", "SPAN_KIND_INTERNAL", "SPAN_KIND_SERVER", "SPAN_KIND_CLIENT", "SPAN_KIND_PRODUCER", "SPAN_KIND_CONSUMER"}
var statusCodeNames = []string{"STATUS_CODE_UNSET", "STATUS_CODE_OK", "STATUS_CODE_ERROR"}

func (j *jdec) keyValues(max int, depth int) ([]otlpKV, error) {
	var out []otlpKV
	err := j.array(func() error {
		var kv otlpKV
		err := j.object(func(key string) error {
			switch key {
			case "key":
				s, _, err := j.scalar()
				kv.key = s
				return err
			case "value":
				v, err := j.anyValue(depth)
				kv.value = v
				return err
			}
			return j.skip()
		})
		if err == nil && len(out) < max {
			out = append(out, kv)
		}
		return err
	})
	return out, err
}

func (j *jdec) anyValue(depth int) (otlpAny, error) {
	var v otlpAny
	err := j.object(func(key string) error {
		switch key {
		case "stringValue":
			s, ok, err := j.scalar()
			if ok {
				v = otlpAny{kind: 's', str: s}
			}
			return err
		case "boolValue":
			s, ok, err := j.scalar()
			if ok {
				v = otlpAny{kind: 'b', flag: s == "true"}
			}
			return err
		case "intValue":
			s, ok, err := j.scalar()
			if ok {
				if n, perr := strconv.ParseInt(s, 10, 64); perr == nil {
					v = otlpAny{kind: 'i', num: n}
				} else {
					v = otlpAny{kind: 's', str: s}
				}
			}
			return err
		case "doubleValue":
			s, ok, err := j.scalar()
			if ok {
				if f, perr := strconv.ParseFloat(s, 64); perr == nil {
					v = otlpAny{kind: 'd', float: f}
				}
			}
			return err
		case "bytesValue":
			s, ok, err := j.scalar()
			if ok {
				v = otlpAny{kind: 'y', str: s}
			}
			return err
		case "arrayValue", "kvlistValue":
			if depth >= otlpMaxDepth {
				v = otlpAny{}
				return j.skip()
			}
			list := key == "arrayValue"
			if list {
				v = otlpAny{kind: 'a'}
			} else {
				v = otlpAny{kind: 'k'}
			}
			return j.object(func(inner string) error {
				if inner != "values" {
					return j.skip()
				}
				if !list {
					kvs, err := j.keyValues(otlpMaxListItems, depth+1)
					v.kvs = kvs
					return err
				}
				return j.array(func() error {
					item, err := j.anyValue(depth + 1)
					if err == nil && len(v.list) < otlpMaxListItems {
						v.list = append(v.list, item)
					}
					return err
				})
			})
		}
		return j.skip()
	})
	return v, err
}

func (j *jdec) span() (otlpIngestSpan, error) {
	var sp otlpIngestSpan
	var okStart, okEnd bool
	trace, spanID, parent := "", "", ""
	err := j.object(func(key string) error {
		var err error
		switch key {
		case "traceId":
			trace, _, err = j.scalar()
		case "spanId":
			spanID, _, err = j.scalar()
		case "parentSpanId":
			parent, _, err = j.scalar()
		case "name":
			sp.name, _, err = j.scalar()
		case "kind":
			var s string
			s, _, err = j.scalar()
			sp.kind = jsonEnum(s, spanKindNames)
		case "startTimeUnixNano":
			var s string
			s, _, err = j.scalar()
			sp.start, okStart = parseUint(s)
		case "endTimeUnixNano":
			var s string
			s, _, err = j.scalar()
			sp.end, okEnd = parseUint(s)
		case "attributes":
			sp.attrs, err = j.keyValues(otlpMaxAttrs, 0)
		case "events":
			err = j.array(func() error {
				var e otlpEvent
				err := j.object(func(k string) error {
					var err error
					switch k {
					case "timeUnixNano":
						var s string
						s, _, err = j.scalar()
						e.time, _ = parseUint(s)
					case "name":
						e.name, _, err = j.scalar()
					case "attributes":
						e.attrs, err = j.keyValues(8, otlpMaxDepth)
					default:
						err = j.skip()
					}
					return err
				})
				if err == nil && len(sp.events) < otlpMaxEvents {
					sp.events = append(sp.events, e)
				}
				return err
			})
		case "links":
			err = j.array(func() error {
				var t, s string
				err := j.object(func(k string) error {
					var err error
					switch k {
					case "traceId":
						t, _, err = j.scalar()
					case "spanId":
						s, _, err = j.scalar()
					default:
						err = j.skip()
					}
					return err
				})
				tid, ok1 := jsonID(t, 16)
				sid, ok2 := jsonID(s, 8)
				if err == nil && ok1 && ok2 && tid != "" && sid != "" && len(sp.links) < otlpMaxLinks {
					sp.links = append(sp.links, otlpLink{traceID: tid, spanID: sid})
				}
				return err
			})
		case "status":
			err = j.object(func(k string) error {
				if k != "code" {
					return j.skip()
				}
				s, _, err := j.scalar()
				sp.statusCode = jsonEnum(s, statusCodeNames)
				return err
			})
		default:
			err = j.skip()
		}
		return err
	})
	var good bool
	sp.traceID, good = jsonID(trace, 16)
	sp.badID = !good || sp.traceID == ""
	sp.spanID, good = jsonID(spanID, 8)
	sp.badID = sp.badID || !good || sp.spanID == ""
	sp.parentID, good = jsonID(parent, 8)
	sp.badID = sp.badID || !good
	sp.timed = okStart && okEnd
	return sp, err
}

func parseUint(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

// decodeOTLPJSON reads an OTLP/HTTP JSON trace export within the bounds of
// d, token by token.
func decodeOTLPJSON(raw []byte, d *otlpDecoder) ([]otlpIngestResource, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	j := &jdec{d: dec, lim: d}
	var out []otlpIngestResource
	err := j.object(func(key string) error {
		if key != "resourceSpans" {
			return j.skip()
		}
		return j.array(func() error {
			var res otlpIngestResource
			err := j.object(func(k string) error {
				switch k {
				case "resource":
					return j.object(func(rk string) error {
						if rk != "attributes" {
							return j.skip()
						}
						attrs, err := j.keyValues(otlpMaxAttrs, 0)
						res.attrs = attrs
						return err
					})
				case "scopeSpans":
					return j.array(func() error {
						var scope otlpIngestScope
						err := j.object(func(sk string) error {
							switch sk {
							case "scope":
								return j.object(func(n string) error {
									var err error
									switch n {
									case "name":
										scope.name, _, err = j.scalar()
									case "version":
										scope.version, _, err = j.scalar()
									default:
										err = j.skip()
									}
									return err
								})
							case "spans":
								return j.array(func() error {
									if err := d.span(); err != nil {
										return err
									}
									sp, err := j.span()
									if err == nil {
										scope.spans = append(scope.spans, sp)
									}
									return err
								})
							}
							return j.skip()
						})
						if err == nil {
							res.scopes = append(res.scopes, scope)
						}
						return err
					})
				}
				return j.skip()
			})
			if err == nil {
				out = append(out, res)
			}
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	// Nothing may follow the document.
	if _, err := dec.Token(); err == nil {
		return nil, errOTLPMalformed
	}
	return out, nil
}
