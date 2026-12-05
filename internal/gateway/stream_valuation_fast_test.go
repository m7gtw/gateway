package gateway

import (
	"reflect"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// valuationState is everything valueEvent may change.
type valuationState struct {
	reason     string
	rate       *store.RateSnapshot
	snapshot   bool
	cacheRead  bool
	cacheWrite bool
	valued     *config.QuotaTokens
	anthropic  anthropicUsageMeter
	tokens     *config.QuotaTokens
	imgs       bool
}

func valuationStateOf(o *streamUsageObserver) valuationState {
	v := o.valuation
	if v.reason != "" {
		// A refused attempt is never measured again: valueEvent returns
		// early and finish reads neither the counters nor the measurement,
		// which a refusal may leave half-applied in map order.
		return valuationState{reason: v.reason, rate: v.rate, snapshot: v.snapshot != nil, tokens: v.tokens}
	}
	return valuationState{reason: v.reason, rate: v.rate, snapshot: v.snapshot != nil, cacheRead: o.cacheRead, cacheWrite: o.cacheWrite,
		valued: o.valued, anthropic: o.valuedAnthropic, tokens: v.tokens, imgs: v.images}
}

// goldenEventsOf splits a corpus stream into its event payloads (the
// corpus uses only "data: " lines and blank-line separators, apart from
// the framing case, which the golden test covers).
func goldenEventsOf(stream string) []string {
	var events []string
	for _, block := range strings.Split(stream, "\n\n") {
		var data []string
		for _, line := range strings.Split(block, "\n") {
			if rest, ok := strings.CutPrefix(line, "data: "); ok {
				data = append(data, rest)
			}
		}
		if len(data) > 0 {
			events = append(events, strings.TrimSpace(strings.Join(data, "\n")))
		}
	}
	return events
}

// checkInertEvent runs one event through the fast path and, when the fast
// path accepts it, through the full valuation on an identical observer:
// both must leave exactly the same state. prior events set both up.
func checkInertEvent(t *testing.T, profile string, prior []string, event string, valuation func() *valuationAttempt) bool {
	t.Helper()
	full, fast := newStreamUsageObserver(profile), newStreamUsageObserver(profile)
	full.valuation, fast.valuation = valuation(), valuation()
	for _, p := range prior {
		full.valueEvent([]byte(p))
		fast.valueEvent([]byte(p))
	}
	if !reflect.DeepEqual(valuationStateOf(full), valuationStateOf(fast)) {
		// The prior events took the same (decoded or proven) paths.
		t.Fatalf("%s: prior events diverged: %+v vs %+v", profile, valuationStateOf(full), valuationStateOf(fast))
	}
	v := fast.valuation
	data := []byte(event)
	if v.reason != "" || len(data) == 0 || event == "[DONE]" || v.rate != nil && store.MediaUnits[v.rate.Unit] {
		return false
	}
	if !fast.valueInertEvent(data) {
		if !reflect.DeepEqual(valuationStateOf(full), valuationStateOf(fast)) {
			t.Fatalf("%s: declined event changed the state: %s", profile, event)
		}
		return false
	}
	full.valueDecodedEvent(data)
	if got, want := valuationStateOf(fast), valuationStateOf(full); !reflect.DeepEqual(got, want) {
		t.Errorf("%s: fast path diverged on %s\n fast %+v\n full %+v", profile, event, got, want)
	}
	return true
}

// valuationMutations are members inserted into every object of the corpus
// events: each names something the full valuation checks, in a plain,
// escaped, repeated or misspelled form.
var valuationMutations = []string{
	`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}`, `"usage":null`, `"usage":{}`, `"usage":0`,
	`"type":"image"`, `"type":"web_search_call"`, `"type":"mcp_list_tools"`, `"type":"text"`, `"type":"function_call"`, `"type":"message_start"`, `"type":"message_delta"`, `"type":1`, `"type":"image"`,
	`"role":"function"`, `"role":"assistant"`, `"role":null`,
	`"service_tier":"flex"`, `"service_tier":"default"`, `"service_tier":null`, `"service_tier":""`, `"service_tier":"no tier!"`, `"service_tier":{"x":1}`, `"service_tier":"priority"`,
	`"model":"other"`, `"model":"m"`, `"model":""`, `"model":"m-2024-07-18"`, `"model":1`, `"modelVersion":"other"`, `"Model":"other"`, `"model":"other"`, `"model":"m"`,
	`"object":"response"`, `"object":"response"`, `"object":1`, `"tools":[]`, `"tools":[{"type":"web_search"}]`,
	`"cache_hint":1`, `"cache_hint":0`, `"audio":null`, `"audio":{"id":"a"}`, `"type":"image"`,
	`"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}`, `"usageMetadata":{"promptTokenCount":1,"cachedContentTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}`, `"usageMetadata":null`, `"usageMetadata":{"trafficType":"PROVISIONED_THROUGHPUT"}`, `"usageMetadata":{"promptTokenCount":1}`,
	`"response":{"usage":{"input_tokens":1,"output_tokens":1}}`, `"message":{"model":"other"}`, `"message":{}`,
	`"reasoning":"x"`, `"reasoning":{"a":1}`, `"reasoning_content":"x"`, `"reasoning_content":null`, `"stream":"x"`, `"stream":true`,
	`"thought":true`, `"thoughtSignature":"x"`, `"content":[{"type":"input_audio"}]`, `"content":"\"usage\":{\"x\":1}"`,
	`"logprobs":` + strings.Repeat("[", 34) + strings.Repeat("]", 34), `"x":1`, `"error":null`, `"tool_usage":{"web_search":1}`, `"tool_calls":[]`,
	`"id":"x"`, `"index":0`, `"text":"😀"`, `"content":"é"`,
}

// objectStarts lists the offsets just after every opening brace that is
// not inside a string.
func objectStarts(data string) []int {
	var starts []int
	in := false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case in && c == '\\':
			i++
		case c == '"':
			in = !in
		case !in && c == '{':
			starts = append(starts, i+1)
		}
	}
	return starts
}

func mutatedEvents(event string) []string {
	var out []string
	if event == "" {
		return nil
	}
	for _, at := range objectStarts(event) {
		empty := at < len(event) && event[at] == '}'
		for _, member := range valuationMutations {
			if empty {
				out = append(out, event[:at]+member+event[at:])
			} else {
				out = append(out, event[:at]+member+","+event[at:])
			}
		}
	}
	if strings.HasSuffix(event, "}") && len(event) > 2 {
		// Repeated keys: the decoded object keeps the last one.
		for _, member := range valuationMutations {
			out = append(out, event[:len(event)-1]+","+member+"}")
		}
	}
	out = append(out, event[:len(event)-1], event+" x", event+"{}", " "+event+"\n")
	return out
}

func TestStreamValuationFastPathMatchesFullValuation(t *testing.T) {
	accepted, checked := 0, 0
	for _, tc := range goldenStreamCorpus() {
		events := goldenEventsOf(tc.stream)
		for i, event := range events {
			for _, valuation := range goldenValuations() {
				if valuation.make() == nil {
					continue
				}
				// Each event on a fresh observer, and after the events
				// before it, then each mutation of it.
				for _, prior := range [][]string{nil, events[:i]} {
					checked++
					if checkInertEvent(t, tc.profile, prior, event, valuation.make) {
						accepted++
					}
				}
				if valuation.name == "rate+cache" || valuation.name == "media" {
					// The same scan as "rate"; media is never scanned.
					continue
				}
				for _, mutated := range mutatedEvents(event) {
					checked++
					if checkInertEvent(t, tc.profile, events[:i], mutated, valuation.make) {
						accepted++
					}
				}
			}
		}
	}
	t.Logf("%d of %d events proven without decoding", accepted, checked)
	if accepted == 0 {
		t.Fatal("the fast path accepted nothing")
	}
}

// The walker must only recurse into an inert key: any value a plain
// recursion passes passes under it, and a refused part under it is still
// refused. A key the walker later starts treating specially fails here
// before the scan can skip events the walker would refuse.
func TestValuationInertKeysAreOnlyRecursedInto(t *testing.T) {
	for key := range valuationInertKeys {
		for _, value := range []string{`"x"`, `""`, `1`, `0`, `-1.5`, `true`, `false`, `null`, `{}`, `[]`, `{"a":1}`, `[1,"x",true]`} {
			nodes := 0
			if reason := valuationProfileValue(decodeNumbers(t, `{"`+key+`":`+value+`}`), 0, &nodes, true); reason != "" {
				t.Errorf("%s: %s refused as %q", key, value, reason)
			}
		}
		nodes := 0
		if reason := valuationProfileValue(decodeNumbers(t, `{"`+key+`":{"type":"image"}}`), 0, &nodes, true); reason != "non_text_or_stateful_profile" {
			t.Errorf("%s: a media part under it gave %q", key, reason)
		}
	}
}

// A value a special rule checks is still a node of the walk: an event
// under the observer's size limit whose plain values fit the scan's node
// bound, but whose checked values push the walk over its own, is the
// walk's to refuse (profile_limit).
func TestStreamValuationFastPathCountsEveryNode(t *testing.T) {
	// 36,990 plain elements and 3,000 objects of four checked values: the
	// walk counts 51,992 nodes, counting only containers would give 39,992.
	leaves := `{"role":"a","type":"t","usage":null,"service_tier":null}`
	event := `{"choices":[` + strings.Repeat("0,", 36990) + strings.Repeat(leaves+",", 2999) + leaves + `]}`
	if len(event) > streamUsageMaxEventBytes {
		t.Fatalf("event of %d bytes exceeds the observer's limit", len(event))
	}
	norate := func() *valuationAttempt { return &valuationAttempt{} }
	if checkInertEvent(t, "chat", nil, event, norate) {
		t.Fatal("the fast path accepted an event the walk refuses")
	}
	o := newStreamUsageObserver("chat")
	o.valuation = norate()
	o.valueEvent([]byte(event))
	if o.valuation.reason != "profile_limit" {
		t.Fatalf("reason %q, want profile_limit", o.valuation.reason)
	}
}

// The benchmark answers are proven event by event, except those carrying
// the measured usage (and a Messages stream's message_start and
// message_delta, which carry it into the measurement).
func TestStreamValuationFastPathCoversTextDeltas(t *testing.T) {
	want := map[string]int{"chat": 17, "responses": 15, "messages": 16, "messages_thinking": 16, "generate_content": 18}
	for name, s := range benchmarkStreams() {
		o := newStreamUsageObserver(s.profile)
		o.valuation = &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens"}}
		proven := 0
		for _, event := range goldenEventsOf(s.stream) {
			if event == "[DONE]" {
				continue
			}
			if o.valueInertEvent([]byte(event)) {
				proven++
			} else {
				o.valueDecodedEvent([]byte(event))
			}
		}
		if proven != want[name] {
			t.Errorf("%s: %d events proven, want %d", name, proven, want[name])
		}
	}
}

func FuzzStreamValuationFastPath(f *testing.F) {
	profiles := []string{"chat", "responses", "messages", "generate_content"}
	for _, tc := range goldenStreamCorpus() {
		for i, profile := range profiles {
			if profile == tc.profile {
				for _, event := range goldenEventsOf(tc.stream) {
					f.Add(event, uint8(i))
				}
			}
		}
	}
	f.Fuzz(func(t *testing.T, event string, profile uint8) {
		for _, valuation := range goldenValuations() {
			if valuation.make() != nil {
				checkInertEvent(t, profiles[int(profile)%len(profiles)], nil, event, valuation.make)
			}
		}
	})
}

// A thinking delta is proven from its bytes only where the full valuation
// takes its text out: a Messages object whose every type is a thinking
// one. Each case is also held to the full valuation's own answer.
func TestStreamValuationFastPathThinkingDeltas(t *testing.T) {
	rated := func() *valuationAttempt {
		return &valuationAttempt{rate: &store.RateSnapshot{ModelID: "m", Unit: "per_million_text_tokens"}}
	}
	for name, tc := range map[string]struct {
		profile, event string
		proven         bool
	}{
		"delta":                {"messages", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm","estimated_tokens":50}}`, true},
		"text before its type": {"messages", `{"type":"content_block_delta","index":0,"delta":{"thinking":"hmm","type":"thinking_delta","estimated_tokens":null}}`, true},
		"block start":          {"messages", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`, true},
		"signature":            {"messages", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln"}}`, true},
		"in a text delta":      {"messages", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"x","thinking":"hmm"}}`, false},
		"no type":              {"messages", `{"type":"content_block_delta","index":0,"delta":{"thinking":"hmm"}}`, false},
		"two types":            {"messages", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm","type":"text_delta"}}`, false},
		"a setting":            {"messages", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":{"type":"adaptive"}}}`, false},
		"at the top":           {"messages", `{"type":"content_block_delta","thinking":"hmm","index":0}`, false},
		"another dialect":      {"chat", `{"id":"c","model":"m","choices":[{"index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}]}`, false},
	} {
		if got := checkInertEvent(t, tc.profile, nil, tc.event, rated); got != tc.proven {
			t.Errorf("%s: proven=%v, want %v", name, got, tc.proven)
		}
	}
}
