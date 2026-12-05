package gateway

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

var canonicalMutations = []string{
	`"id":"x"`, `"id":null`, `"id":5`, `"id":"\u0078\n"`, `"ID":"y"`, `"i_d":"y"`, `"choices":[]`, `"choices":null`, `"choices":{}`, `"choices":[null]`, `"choices":[5]`, `"Choices":[]`,
	`"usage":null`, `"usage":{"prompt_tokens":1}`, `"usage":5`, `"error":null`, `"error":{"message":"x"}`, `"Error":1`,
	`"index":0`, `"index":1`, `"index":-1`, `"index":null`, `"index":"0"`, `"index":1.5`, `"index":1e2`, `"index":12345678901234567890`, `"INDEX":0`,
	`"delta":{}`, `"delta":null`, `"delta":5`, `"delta":{"content":"a"}`, `"DELTA":{}`,
	`"finish_reason":"stop"`, `"finish_reason":null`, `"finish_reason":1`, `"finish_reason":"st\u006fp"`, `"Finish_Reason":"x"`, `"finishreason":"x"`,
	`"content":"a"`, `"content":null`, `"content":5`, `"content":"a\nb\"\\ \ud800 é"`, `"Content":"x"`,
	`"reasoning_content":"r"`, `"reasoning_content":null`, `"reasoning_content":[]`, `"reasoningContent":"r"`, `"reasoning":"r"`, `"reasoning":null`, `"REASONING":"r"`,
	`"refusal":"no"`, `"refusal":null`, `"refusal":{}`, `"tool_calls":[]`, `"tool_calls":null`, `"toolCalls":[]`, `"role":"assistant"`,
	`"x":{"content":"y","choices":[1]}`, `"":1`, `"é":1`, `"c\u006fntent":"z"`, `"a_very_long_key_name_that_is_longer_than_thirty_two_bytes":1`,
	`"logprobs":` + strings.Repeat("[", 40) + strings.Repeat("]", 40), `"obfuscation":"\"}"`,
}

func canonicalMutated(event string) []string {
	var out []string
	if event == "" {
		return nil
	}
	for _, at := range objectStarts(event) {
		empty := at < len(event) && event[at] == '}'
		for _, member := range canonicalMutations {
			if empty {
				out = append(out, event[:at]+member+event[at:])
			} else {
				out = append(out, event[:at]+member+","+event[at:])
			}
		}
	}
	return append(out, event+" ", event[:len(event)-1], event+"{}", "\xff"+event, strings.Replace(event, "ok", "\xff", 1))
}

func checkCanonicalChunk(t *testing.T, payload string) bool {
	t.Helper()
	var fast canonicalChunk
	if !decodeCanonicalChunkFast([]byte(payload), &fast) {
		return false
	}
	var full canonicalChunk
	if err := json.Unmarshal([]byte(payload), &full); err != nil {
		t.Fatalf("fast path accepted what Unmarshal refuses (%v): %q", err, payload)
	}
	if !reflect.DeepEqual(fast, full) {
		t.Fatalf("fast %+v\nfull %+v\nfor %q", fast, full, payload)
	}
	return true
}

func canonicalCorpus() []string {
	var events []string
	for _, tc := range goldenChatCases() {
		events = append(events, goldenEventsOf(tc.stream)...)
	}
	for _, tc := range goldenCanonicalExtras() {
		events = append(events, goldenEventsOf(tc.stream)...)
	}
	for _, tc := range goldenUpstreams() {
		out, _ := goldenTranslate(tc.dialect, tc.stream, true, nil)
		events = append(events, goldenEventsOf(string(out))...)
	}
	return events
}

func TestCanonicalChunkFastPathMatchesUnmarshal(t *testing.T) {
	accepted, total := 0, 0
	for _, event := range canonicalCorpus() {
		if event == "[DONE]" {
			continue
		}
		for _, variant := range append([]string{event}, canonicalMutated(event)...) {
			total++
			if checkCanonicalChunk(t, variant) {
				accepted++
			}
		}
	}
	t.Logf("fast path accepted %d of %d", accepted, total)
	// The text chunks of the realistic harness take the fast path.
	for _, event := range goldenEventsOf(goldenChat(`"model":"m",`, goldenContent(16), "stop", "")) {
		if event != "[DONE]" && !checkCanonicalChunk(t, event) {
			t.Errorf("declined %s", event)
		}
	}
}

func TestIngressDeltaEventsMatchMapEncoding(t *testing.T) {
	for _, text := range chunkStrings {
		var got []string
		emit := func(event string, data any) error {
			b, ok := data.(preEncodedJSON)
			if !ok {
				t.Fatalf("%s not pre-encoded", event)
			}
			got = append(got, event+" "+string(b))
			return nil
		}
		m := &messagesStream{emit: emit}
		_ = m.blockDelta(3, "text_delta", "text", text)
		_ = m.blockDelta(12, "thinking_delta", "thinking", text)
		_ = m.blockDelta(0, "input_json_delta", "partial_json", text)
		r := &responsesStream{emit: emit, openID: "msg_" + text, openIndex: 4, seq: 9}
		_ = r.textDelta(false, text)
		_ = r.textDelta(true, text)
		marshal := func(event string, v map[string]any) string {
			b, _ := json.Marshal(v)
			return event + " " + string(b)
		}
		want := []string{
			marshal("content_block_delta", map[string]any{"type": "content_block_delta", "index": 3, "delta": map[string]any{"type": "text_delta", "text": text}}),
			marshal("content_block_delta", map[string]any{"type": "content_block_delta", "index": 12, "delta": map[string]any{"type": "thinking_delta", "thinking": text}}),
			marshal("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": text}}),
			marshal("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "sequence_number": 9, "item_id": "msg_" + text, "output_index": 4, "content_index": 0, "delta": text, "logprobs": []any{}}),
			marshal("response.reasoning_summary_text.delta", map[string]any{"type": "response.reasoning_summary_text.delta", "sequence_number": 10, "item_id": "msg_" + text, "output_index": 4, "summary_index": 0, "delta": text}),
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("text %q:\n got %q\nwant %q", text, got, want)
		}
		if r.seq != 11 {
			t.Fatalf("sequence %d", r.seq)
		}
	}
}

func FuzzCanonicalChunkFastPath(f *testing.F) {
	for _, event := range canonicalCorpus() {
		f.Add(event)
	}
	f.Fuzz(func(t *testing.T, payload string) {
		checkCanonicalChunk(t, payload)
	})
}
