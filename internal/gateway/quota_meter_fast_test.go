package gateway

import (
	"reflect"
	"strings"
	"testing"
)

var meterMutations = []string{
	`"type":"message_start"`, `"type":"content_block_start"`, `"type":"message_delta"`, `"type":"message_stop"`, `"type":"error"`, `"type":"ping"`, `"type":5`, `"type":null`, `"type":"message_stop"`, `"TYPE":"message_stop"`,
	`"type":"response.created"`, `"type":"response.completed"`, `"type":"response.output_text.delta"`, `"type":"response.failed"`,
	`"modelVersion":"m"`, `"modelVersion":"other"`, `"modelVersion":""`, `"modelVersion":5`, `"modelVersion":"m"`, `"modelVersion":null`,
	`"candidates":[]`, `"candidates":null`, `"candidates":[{}]`, `"candidates":[{},{}]`, `"candidates":[5]`, `"candidates":[{"finishReason":"STOP"}]`, `"candidates":[{"finishReason":""}]`,
	`"candidates":[{"groundingMetadata":{}}]`, `"candidates":[{"urlContextMetadata":{"x":1}}]`, `"candidates":[{"FinishReason":"STOP"}]`,
	`"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}`, `"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}`, `"usageMetadata":null`, `"usageMetadata":{}`,
	`"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11,"serviceTier":"flex"}`, `"usageMetadata":{"promptTokenCount":1e2}`, `"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11,"serviceTier":"flex","promptTokensDetails":[{"modality":"TEXT","tokenCount":10}]}`, `"text":"a\nb\"\ud800"`, `"usageMetadata":{"promptTokenCount":10,"promptTokenCount":10}`,
	`"error":null`, `"error":{"code":1}`, `"promptFeedback":{}`, `"promptFeedback":{"blockReason":"SAFETY"}`,
	`"x":` + strings.Repeat("[", 62) + strings.Repeat("]", 62), `"x":` + strings.Repeat("[", 70) + strings.Repeat("]", 70), `"key":1`, `"id":"x"`, `"id":"x"`, `"é":1`, `"":1`,
}

func meterMutated(event string) []string {
	var out []string
	for _, at := range objectStarts(event) {
		empty := at < len(event) && event[at] == '}'
		for _, member := range meterMutations {
			if empty {
				out = append(out, event[:at]+member+event[at:])
			} else {
				out = append(out, event[:at]+member+","+event[at:])
			}
		}
	}
	return append(out, event+" ", event[:len(event)-1], event+"{}", "\xff"+event)
}

// meterPair runs the fast path on one copy of a meter state and, when it
// accepts the event, the full meter on another: both must end equal.
type meterPair struct {
	dialect   string
	anthropic anthropicStreamMeter
	gemini    geminiMeter
	responses responsesStreamMeter
}

func (m *meterPair) check(t *testing.T, event string) bool {
	t.Helper()
	data := []byte(event)
	switch m.dialect {
	case "anthropic":
		fast, full := m.anthropic, m.anthropic
		before := fast
		if fast.invalid || !fast.eventFast(data) {
			if !reflect.DeepEqual(fast, before) {
				t.Fatalf("declined event changed the meter: %q", event)
			}
			return false
		}
		full.eventFull(data)
		if !reflect.DeepEqual(fast, full) {
			t.Fatalf("anthropic: fast %+v full %+v for %q", fast, full, event)
		}
	case "gemini":
		fast, full := m.gemini, m.gemini
		before := fast
		if fast.invalid || !fast.chunkFast(data) {
			if !reflect.DeepEqual(fast, before) {
				t.Fatalf("declined chunk changed the meter: %q", event)
			}
			return false
		}
		full.chunkFull(data)
		if !reflect.DeepEqual(fast, full) {
			t.Fatalf("gemini: fast %+v full %+v for %q", fast, full, event)
		}
	case "responses":
		fast, full := m.responses, m.responses
		before := fast
		if fast.failed || !fast.eventFast(data) {
			if !reflect.DeepEqual(fast, before) {
				t.Fatalf("declined event changed the meter: %q", event)
			}
			return false
		}
		full.eventFull(data)
		if !reflect.DeepEqual(fast, full) {
			t.Fatalf("responses: fast %+v full %+v for %q", fast, full, event)
		}
	}
	return true
}

// advance moves the reference state with the full meter.
func (m *meterPair) advance(event string) {
	data := []byte(event)
	switch m.dialect {
	case "anthropic":
		if !m.anthropic.invalid {
			m.anthropic.eventFull(data)
		}
	case "gemini":
		if !m.gemini.invalid {
			m.gemini.chunkFull(data)
		}
	case "responses":
		if !m.responses.failed {
			m.responses.eventFull(data)
		}
	}
}

func TestProviderMeterFastPathMatchesFullMeter(t *testing.T) {
	accepted, total := 0, 0
	for _, tc := range goldenUpstreams() {
		for _, images := range []bool{false, true} {
			m := &meterPair{dialect: tc.dialect, gemini: geminiMeter{images: images}}
			for _, event := range goldenEventsOf(tc.stream) {
				for _, variant := range append([]string{event}, meterMutated(event)...) {
					total++
					if m.check(t, variant) {
						accepted++
					}
				}
				m.advance(event)
			}
		}
	}
	t.Logf("fast path accepted %d of %d checks", accepted, total)
}

// TestProviderMeterFastPathCoversDeltas keeps the fast path useful: the
// text events of the realistic answers are read from the bytes.
func TestProviderMeterFastPathCoversDeltas(t *testing.T) {
	for dialect, profile := range benchDialects {
		m := &meterPair{dialect: dialect}
		declined := 0
		for _, event := range goldenEventsOf(benchmarkStreams()[profile].stream) {
			if !m.check(t, event) {
				declined++
			}
			m.advance(event)
		}
		// Anthropic: message_start, content_block_start, message_delta and
		// message_stop; Responses: created, in_progress and completed;
		// Gemini: the finishing chunk.
		if limit := map[string]int{"anthropic": 4, "responses": 3, "gemini": 1}[dialect]; declined > limit {
			t.Errorf("%s: %d events declined", dialect, declined)
		}
	}
	// Escapes in a text value (newlines, quotes) keep the fast path.
	m := &meterPair{dialect: "anthropic"}
	if !m.check(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a\nb \"c\" é"}}`) {
		t.Error("an escaped text delta was declined")
	}
}

func FuzzProviderMeterFastPath(f *testing.F) {
	dialects := []string{"anthropic", "gemini", "responses"}
	for _, tc := range goldenUpstreams() {
		for i, d := range dialects {
			if d == tc.dialect {
				events := goldenEventsOf(tc.stream)
				for j, event := range events {
					f.Add(strings.Join(events[:j], "\n\x00\n"), event, uint8(i))
				}
			}
		}
	}
	f.Fuzz(func(t *testing.T, prior, event string, dialect uint8) {
		m := &meterPair{dialect: dialects[int(dialect)%3]}
		if prior != "" {
			for _, p := range strings.Split(prior, "\n\x00\n") {
				m.advance(p)
			}
		}
		m.check(t, event)
		m.gemini.images = true
		m.check(t, event)
	})
}
