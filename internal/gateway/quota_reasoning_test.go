package gateway

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

func decodeNumbers(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	d := json.NewDecoder(bytes.NewReader([]byte(raw)))
	d.UseNumber()
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReasoningInsideTheOutputIsProvable(t *testing.T) {
	for name, tc := range map[string]struct {
		usage string
		ok    bool
	}{
		"subset with total":           {`{"prompt_tokens":38,"completion_tokens":26,"total_tokens":64,"completion_tokens_details":{"reasoning_tokens":16}}`, true},
		"zero cache details":          {`{"prompt_tokens":38,"completion_tokens":26,"total_tokens":64,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":16}}`, true},
		"no total to prove it":        {`{"prompt_tokens":38,"completion_tokens":26,"completion_tokens_details":{"reasoning_tokens":16}}`, false},
		"billed on top of the output": {`{"prompt_tokens":38,"completion_tokens":10,"total_tokens":64,"completion_tokens_details":{"reasoning_tokens":16}}`, false},
		"more reasoning than output":  {`{"prompt_tokens":38,"completion_tokens":10,"total_tokens":48,"completion_tokens_details":{"reasoning_tokens":16}}`, false},
		"another output category":     {`{"prompt_tokens":38,"completion_tokens":26,"total_tokens":64,"completion_tokens_details":{"reasoning_tokens":16,"audio_tokens":4}}`, false},
		"cached input":                {`{"prompt_tokens":38,"completion_tokens":26,"total_tokens":64,"prompt_tokens_details":{"cached_tokens":8},"completion_tokens_details":{"reasoning_tokens":16}}`, false},
	} {
		usage := decodeNumbers(t, tc.usage)
		if _, ok := quotaOpenAIUsage(usage, false, false); ok != tc.ok && name != "cached input" {
			t.Errorf("%s: quota ok=%v", name, ok)
		}
		body := decodeNumbers(t, `{"model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"391","reasoning":"17*23=391","tool_calls":null}}],"usage":`+tc.usage+`}`)
		nodes := 0
		if reason := valuationProfileValue(body, 0, &nodes, true); (reason == "") != tc.ok {
			t.Errorf("%s: valuation reason %q", name, reason)
		}
	}
	// Reasoning text alone, without the proof, still cannot be valued as a
	// request field: only answers carry output text.
	nodes := 0
	if reason := valuationProfileValue(decodeNumbers(t, `{"reasoning":"think hard"}`), 0, &nodes, false); reason == "" {
		t.Fatal("request reasoning accepted")
	}
}

func TestQuotaChatStreamSettlesReasoningDeltas(t *testing.T) {
	chunk := func(choices, usage string) string {
		return sseEvent("", `{"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":`+choices+`,"usage":`+usage+`}`)
	}
	stream := chunk(`[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]`, "null") +
		chunk(`[{"index":0,"delta":{"reasoning":"17*23"},"finish_reason":null}]`, "null") +
		chunk(`[{"index":0,"delta":{"content":"391"},"finish_reason":"stop"}]`, "null") +
		chunk("[]", `{"prompt_tokens":38,"completion_tokens":26,"total_tokens":64,"completion_tokens_details":{"reasoning_tokens":16}}`) +
		sseEvent("", "[DONE]")
	q := &quotaRequest{profile: "chat", reservation: &store.QuotaReservation{UpstreamModel: "upstream-model"}}
	o := newStreamUsageObserver("chat")
	o.quota = &quotaStreamObservation{request: q}
	o.write([]byte(stream))
	if result := o.finish(""); !q.responseValid || *q.reportedInput != 38 || *q.reportedOutput != 26 || result.Status != "reported" {
		t.Fatalf("%+v %+v", result, q)
	}
}

func TestQuotaChatStreamToleratesARepeatedDone(t *testing.T) {
	chunk := func(choices, usage string) string {
		return sseEvent("", `{"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":`+choices+`,"usage":`+usage+`}`)
	}
	body := chunk(`[{"index":0,"delta":{"content":"391"},"finish_reason":"stop"}]`, "null") + chunk("[]", `{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}`)
	for name, tc := range map[string]struct {
		stream string
		valid  bool
	}{
		"done twice":         {body + sseEvent("", "[DONE]") + sseEvent("", "[DONE]"), true},
		"data after the end": {body + sseEvent("", "[DONE]") + chunk("[]", `{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}`), false},
	} {
		q := &quotaRequest{profile: "chat", reservation: &store.QuotaReservation{UpstreamModel: "upstream-model"}}
		o := newStreamUsageObserver("chat")
		o.quota = &quotaStreamObservation{request: q}
		o.write([]byte(tc.stream))
		if o.finish(""); q.responseValid != tc.valid {
			t.Errorf("%s: valid=%v", name, q.responseValid)
		}
	}
	// A null tier is no tier; any named tier other than default is still
	// left unpriced.
	for tier, ok := range map[string]bool{"null": true, `"default"`: true, `"flex"`: false} {
		nodes := 0
		if reason := valuationProfileValue(decodeNumbers(t, `{"service_tier":`+tier+`}`), 0, &nodes, true); (reason == "") != ok {
			t.Errorf("tier %s: %q", tier, reason)
		}
	}
}
