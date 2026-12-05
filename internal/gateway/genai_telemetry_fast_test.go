package gateway

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

var telemetryMutations = []string{
	`"finish_reason":"stop"`, `"finish_reason":null`, `"finish_reason":1`, `"finish_reason":"stop"`, `"FINISH_REASON":"stop"`, `"finish-reason":"stop"`, `"finishreason":"stop"`,
	`"finishReason":"STOP"`, `"finishReason":null`, `"finishReason":[]`, `"FinishReason":"STOP"`, `"finish_Reason":"x"`,
	`"index":0`, `"index":-3`, `"index":1.5`, `"index":"0"`, `"index":null`, `"index":1e3`, `"INDEX":0`, `"index":123456789012345678901`, `"in_dex":0`,
	`"id":"x"`, `"id":"x y"`, `"id":5`, `"id":null`, `"id":"x"`, `"model":"other"`, `"model":""`, `"model":"é"`, `"model":{"a":1}`,
	`"responseId":"r2"`, `"modelVersion":"g2"`, `"ResponseId":"r3"`, `"modelVersion":null`,
	`"choices":[]`, `"choices":null`, `"choices":{}`, `"choices":[null]`, `"choices":[1]`, `"choices":[{"finish_reason":"length"}]`,
	`"candidates":[]`, `"candidates":null`, `"candidates":[{"finishReason":"MAX_TOKENS"}]`, `"candidates":"x"`,
	`"x":"\"finish_reason\":\"stop\""`, `"finish_reason":"stop"`, `"finiſh_reason":"stop"`, `"ſ":1`, `"a_very_long_key_name_that_is_longer_than_thirty_two_bytes":1`, `"":1`,
	`"delta":{"content":"a\"b\\c"}`, `"logprobs":` + strings.Repeat("[", 30) + strings.Repeat("]", 30),
}

func telemetryMutated(event string) []string {
	var out []string
	for _, at := range objectStarts(event) {
		empty := at < len(event) && event[at] == '}'
		for _, member := range telemetryMutations {
			if empty {
				out = append(out, event[:at]+member+event[at:])
			} else {
				out = append(out, event[:at]+member+","+event[at:])
			}
		}
	}
	return out
}

// checkTelemetryEvent decodes one event as the observer does and, when the
// fast path accepts it, requires the full decode to leave the same state
// on an identical response; prior sets both up.
func checkTelemetryEvent(t *testing.T, profile string, prior genAIResponse, event string) (accepted bool) {
	t.Helper()
	var envelope map[string]json.RawMessage
	if json.Unmarshal([]byte(event), &envelope) != nil || envelope == nil {
		return false
	}
	kind := ""
	if raw, ok := envelope["type"]; ok && json.Unmarshal(raw, &kind) != nil {
		return false
	}
	fast := prior
	fast.reasons = append([]string(nil), prior.reasons...)
	full := prior
	full.reasons = append([]string(nil), prior.reasons...)
	before := fast
	before.reasons = append([]string(nil), fast.reasons...)
	if !fast.observeStreamEventFast(profile, envelope) {
		if !reflect.DeepEqual(fast, before) {
			t.Fatalf("%s: a declined event changed the state: %q", profile, event)
		}
		return false
	}
	full.observeStreamEventFull(profile, kind, envelope)
	if fast.model != full.model || fast.id != full.id || strings.Join(fast.reasons, "\x00") != strings.Join(full.reasons, "\x00") || len(fast.reasons) != len(full.reasons) {
		t.Fatalf("%s: fast %+v, full %+v for %q", profile, fast, full, event)
	}
	return true
}

func telemetryPriors() []genAIResponse {
	return []genAIResponse{{}, {model: "m", id: "c1"}, {model: "g", id: "r1", reasons: []string{"stop"}}, {reasons: strings.Split(strings.Repeat("stop,", 16)[:79], ",")}}
}

func TestGenAITelemetryFastPathMatchesFullDecode(t *testing.T) {
	cases := append(goldenStreamCorpus(), goldenTelemetryCases()...)
	for _, s := range benchmarkStreams() {
		cases = append(cases, streamValuationCase{"benchmark", s.profile, s.stream})
	}
	accepted, total := 0, 0
	for _, tc := range cases {
		for _, event := range goldenEventsOf(tc.stream) {
			for _, variant := range append([]string{event}, telemetryMutated(event)...) {
				for _, profile := range []string{"chat", "generate_content"} {
					for _, prior := range telemetryPriors() {
						total++
						if checkTelemetryEvent(t, profile, prior, variant) {
							accepted++
						}
					}
				}
			}
		}
	}
	t.Logf("fast path accepted %d of %d checks", accepted, total)
	if accepted == 0 {
		t.Fatal("the fast path accepted nothing")
	}
}

// TestGenAITelemetryFastPathCoversChunks keeps the fast path useful: every
// event of the realistic Chat and Gemini answers is read from the bytes.
func TestGenAITelemetryFastPathCoversChunks(t *testing.T) {
	for _, name := range []string{"chat", "generate_content"} {
		s := benchmarkStreams()[name]
		for _, event := range goldenEventsOf(s.stream) {
			if event == "[DONE]" {
				continue
			}
			var g genAIResponse
			if !checkTelemetryEvent(t, s.profile, g, event) {
				t.Errorf("%s: declined %s", name, event)
			}
		}
	}
}

func FuzzGenAITelemetryFastPath(f *testing.F) {
	for _, tc := range append(goldenStreamCorpus(), goldenTelemetryCases()...) {
		for _, event := range goldenEventsOf(tc.stream) {
			f.Add(event, uint8(0))
			f.Add(event, uint8(1))
		}
	}
	profiles := []string{"chat", "generate_content"}
	f.Fuzz(func(t *testing.T, event string, profile uint8) {
		for _, prior := range telemetryPriors() {
			checkTelemetryEvent(t, profiles[int(profile)%2], prior, event)
		}
	})
}
