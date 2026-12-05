// Package contentredaction is the Enterprise redaction of stored content
// (stored_content_redaction), under the m7gtw Enterprise License.
//
// A captured record's plaintext document is rewritten before it is
// encrypted: personal data in its bodies, streamed text and reasoning
// becomes a typed marker numbered per record, [BR_CPF_1], [PERSON_2], the
// same value always the same marker within the record. The provider has
// already received the request as sent; only what the gateway keeps
// changes. JSON bodies keep their shape: keys, numbers and order are
// untouched, and a string that holds JSON (a tool call's arguments) is
// redacted inside.
package contentredaction

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

func init() {
	eehooks.RedactStoredContent = Redact
}

// The parts of a record that hold content.
var contentSides = []string{"request", "request_sent", "response", "reasoning"}

// Redact rewrites one record document. It fails only on a document it
// cannot read, and then nothing must be stored.
func Redact(ctx context.Context, svc config.ContentRedactionService, policy config.ContentRedaction, doc []byte) ([]byte, eehooks.RedactionReport, error) {
	level := policy.EffectiveLevel()
	report := eehooks.RedactionReport{Level: level, Counts: map[string]int{}}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(doc, &record); err != nil {
		return nil, report, errors.New("captured record is not a JSON object")
	}
	if level == config.ContentRedactionOff {
		return doc, report, nil
	}
	allow := make([]*regexp.Regexp, 0, len(policy.Allow))
	for _, a := range policy.Allow {
		re, err := regexp.Compile(`^(?:` + a + `)$`)
		if err != nil {
			return nil, report, err
		}
		allow = append(allow, re)
	}
	wanted := func(entity string) bool {
		return len(policy.Entities) == 0 || slices.Contains(policy.Entities, entity)
	}
	r := &run{wanted: wanted, allow: allow, markers: map[string]string{}, next: map[string]int{}, report: &report}

	// Pass 1: collect every text leaf in document order.
	type side struct {
		name   string
		fields map[string]json.RawMessage
		body   string
		isJSON bool
	}
	var sides []side
	for _, name := range contentSides {
		raw, ok := record[name]
		if !ok || string(raw) == "null" {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, report, errors.New("captured record part " + name + " is not an object")
		}
		var encoding, body string
		_ = json.Unmarshal(fields["encoding"], &encoding)
		if err := json.Unmarshal(fields["body"], &body); err != nil {
			continue
		}
		if body == "" {
			continue
		}
		if encoding != "utf8" {
			// Bytes that are not text (an audio upload, say) cannot be read
			// for personal data; the record says so.
			report.Incomplete, report.Reason = true, "a binary body was stored as it is"
			continue
		}
		s := side{name: name, fields: fields, body: body, isJSON: json.Valid([]byte(body))}
		if s.isJSON {
			var found []string
			if _, err := walkJSON([]byte(body), func(v string) string { found = append(found, v); return v }); err != nil {
				s.isJSON = false
			} else {
				r.leaves = append(r.leaves, found...)
			}
		}
		if !s.isJSON {
			r.collect(body)
		}
		sides = append(sides, s)
	}

	// Find: the local detectors, then the service for the strict level.
	r.findings = make([][]finding, len(r.leaves))
	for i, leaf := range r.leaves {
		r.findings[i] = findEssential(leaf, wanted)
	}
	if level == config.ContentRedactionStrict && len(r.leaves) > 0 {
		if err := r.callService(ctx, svc.Effective()); err != nil {
			report.Incomplete, report.Reason = true, "the detection service failed, so only the essential level was applied: "+err.Error()
		}
	}

	// Pass 2: replace each leaf, in the same order.
	r.pos = 0
	for _, s := range sides {
		var out string
		if s.isJSON {
			rewritten, err := walkJSON([]byte(s.body), r.replace)
			if err != nil {
				return nil, report, err
			}
			out = string(rewritten)
		} else {
			out = r.replace(s.body)
		}
		b, err := marshalString(out)
		if err != nil {
			return nil, report, err
		}
		s.fields["body"] = b
		fb, err := json.Marshal(s.fields)
		if err != nil {
			return nil, report, err
		}
		record[s.name] = fb
	}
	if len(report.Counts) == 0 {
		report.Counts = nil
	}
	rb, err := json.Marshal(report)
	if err != nil {
		return nil, report, err
	}
	record["redaction"] = rb
	out, err := json.Marshal(record)
	return out, report, err
}

// run is one record's redaction state.
type run struct {
	wanted   func(string) bool
	allow    []*regexp.Regexp
	leaves   []string
	findings [][]finding
	pos      int
	markers  map[string]string
	next     map[string]int
	report   *eehooks.RedactionReport
}

func (r *run) collect(s string) string {
	r.leaves = append(r.leaves, s)
	return s
}

// replace writes the markers of the next leaf.
func (r *run) replace(s string) string {
	i := r.pos
	r.pos++
	if i >= len(r.leaves) || r.leaves[i] != s {
		// The walks disagree; never store a leaf unredacted for it.
		return "[REDACTED]"
	}
	var b strings.Builder
	last := 0
	for _, f := range resolve(r.findings[i]) {
		value := s[f.start:f.end]
		if r.allowed(value) {
			continue
		}
		b.WriteString(s[last:f.start])
		b.WriteString(r.marker(f.entity, value))
		last = f.end
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func (r *run) allowed(value string) bool {
	for _, re := range r.allow {
		if re.MatchString(value) {
			return true
		}
	}
	return false
}

// marker numbers values per type within the record: the same value is
// always the same marker, so a reader can still follow who is who.
func (r *run) marker(entity, value string) string {
	key := entity + "\x00" + canonical(entity, value)
	if m, ok := r.markers[key]; ok {
		r.report.Counts[entity]++
		return m
	}
	r.next[entity]++
	m := "[" + entity + "_" + strconv.Itoa(r.next[entity]) + "]"
	r.markers[key] = m
	r.report.Counts[entity]++
	return m
}

// canonical is the identity of a value: a CPF with or without its dots,
// an e-mail in any case, is the same person's.
func canonical(entity, value string) string {
	switch entity {
	case "EMAIL_ADDRESS":
		return strings.ToLower(strings.TrimSpace(value))
	case "BR_CPF", "BR_CNPJ", "BR_CNS", "CREDIT_CARD", "IBAN_CODE", "PHONE_NUMBER", "ES_NIF", "US_SSN":
		var b strings.Builder
		for _, r := range strings.ToUpper(value) {
			if r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' {
				b.WriteRune(r)
			}
		}
		return b.String()
	}
	return strings.Join(strings.Fields(strings.ToLower(value)), " ")
}

// walkJSON rewrites every string value of a JSON document with f, keeping
// keys, numbers, literals and order. A string that holds a JSON object or
// array is rewritten inside instead.
func walkJSON(raw []byte, f func(string) string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var buf bytes.Buffer
	if err := walkValue(dec, &buf, f); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after the JSON value")
	}
	return buf.Bytes(), nil
}

func walkValue(dec *json.Decoder, buf *bytes.Buffer, f func(string) string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch v := tok.(type) {
	case json.Delim:
		open, close := byte('{'), byte('}')
		if v == '[' {
			open, close = '[', ']'
		}
		buf.WriteByte(open)
		for i := 0; dec.More(); i++ {
			if i > 0 {
				buf.WriteByte(',')
			}
			if open == '{' {
				k, err := dec.Token()
				if err != nil {
					return err
				}
				key, _ := k.(string)
				kb, err := marshalString(key)
				if err != nil {
					return err
				}
				buf.Write(kb)
				buf.WriteByte(':')
			}
			if err := walkValue(dec, buf, f); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
		buf.WriteByte(close)
	case string:
		sb, err := marshalString(leaf(v, f))
		if err != nil {
			return err
		}
		buf.Write(sb)
	case json.Number:
		buf.WriteString(v.String())
	case bool:
		buf.WriteString(strconv.FormatBool(v))
	case nil:
		buf.WriteString("null")
	}
	return nil
}

func leaf(s string, f func(string) string) string {
	t := strings.TrimSpace(s)
	if len(t) > 1 && ((t[0] == '{' && t[len(t)-1] == '}') || (t[0] == '[' && t[len(t)-1] == ']')) && json.Valid([]byte(t)) {
		if out, err := walkJSON([]byte(t), f); err == nil {
			return string(out)
		}
	}
	return f(s)
}

// marshalString encodes without HTML escaping, which would only change
// the text the reader sees.
func marshalString(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
