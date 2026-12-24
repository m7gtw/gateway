package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// withBodyCost appends the member to one JSON object and keeps every other
// byte; anything else is refused.
func TestWithBodyCostAppendsOnlyToOneObject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"object", `{"id":"c","usage":{"prompt_tokens":9}}`, `{"id":"c","usage":{"prompt_tokens":9},"gateway_cost_usd":"0.000017"}`},
		{"empty object", `{}`, `{"gateway_cost_usd":"0.000017"}`},
		{"empty object with space", "{ }", `{ "gateway_cost_usd":"0.000017"}`},
		{"framing kept", " {\"a\": 1 }\r\n", " {\"a\": 1 ,\"gateway_cost_usd\":\"0.000017\"}\r\n"},
		// A nested member of that name is the provider's own data.
		{"nested name", `{"usage":{"gateway_cost_usd":"9"}}`, `{"usage":{"gateway_cost_usd":"9"},"gateway_cost_usd":"0.000017"}`},
	} {
		got, ok := withBodyCost([]byte(tc.body), "0.000017")
		if !ok || string(got) != tc.want || !json.Valid(got) {
			t.Errorf("%s: %v %q", tc.name, ok, got)
		}
	}
	for name, body := range map[string]string{
		"array":            `[{"a":1}]`,
		"string":           `"x"`,
		"number":           `1`,
		"null":             `null`,
		"empty":            ``,
		"truncated":        `{"a":1`,
		"two objects":      `{"a":1}{"b":2}`,
		"trailing garbage": `{"a":1} x`,
		"member present":   `{"a":1,"gateway_cost_usd":"9"}`,
		"member twice":     `{"gateway_cost_usd":"9","a":1,"gateway_cost_usd":"8"}`,
		"member case":      `{"Gateway_Cost_USD":"9","a":1}`,
		"byte order mark":  "\xef\xbb\xbf{\"a\":1}",
		"member escaped":   `{"gateway_cost_` + "\\u0075" + `sd":null,"a":1}`,
		"event stream":     "data: {\"a\":1}\n\n",
	} {
		if got, ok := withBodyCost([]byte(body), "1"); ok || got != nil {
			t.Errorf("%s: rewritten to %q", name, got)
		}
	}
}

// Only a held, successful, plain JSON answer is written; the length follows
// the new body and the header names the member.
func TestAddBodyCostWritesOnlyAHeldJSONSuccess(t *testing.T) {
	const body = `{"id":"c"}`
	answer := func(status int, header map[string]string, hold, wanted bool, body string) (*httptest.ResponseRecorder, *statusWriter) {
		out := httptest.NewRecorder()
		w := &statusWriter{ResponseWriter: out, bodyCost: wanted, holdBody: func() bool { return hold }}
		for name, value := range header {
			w.Header().Set(name, value)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		w.addBodyCost("0.5")
		w.completeHeld()
		return out, w
	}
	jsonType := map[string]string{"Content-Type": "application/json; charset=utf-8"}
	const written = `{"id":"c","gateway_cost_usd":"0.5"}`
	for _, status := range []int{200, 201} {
		// Held only for the cost, and held for the deferred writes anyway.
		for _, hold := range []bool{false, true} {
			out, _ := answer(status, jsonType, hold, true, body)
			if out.Body.String() != written || out.Header().Get(bodyCostHeader) != streamCostMember || out.Header().Get("Content-Length") != strconv.Itoa(len(written)) || out.Code != status {
				t.Fatalf("%d hold=%v: %q %v", status, hold, out.Body, out.Header())
			}
		}
	}
	// A length the handler set for the provider's body is corrected.
	out, _ := answer(200, map[string]string{"Content-Type": "application/json", "Content-Length": strconv.Itoa(len(body))}, true, true, body)
	if out.Body.String() != written || out.Header().Get("Content-Length") != strconv.Itoa(len(written)) {
		t.Fatalf("length: %q %v", out.Body, out.Header())
	}
	for name, tc := range map[string]struct {
		status int
		header map[string]string
		hold   bool
		wanted bool
		body   string
	}{
		"option off":       {200, jsonType, true, false, body},
		"error answer":     {400, jsonType, true, true, body},
		"redirect":         {302, jsonType, true, true, body},
		"not JSON":         {200, map[string]string{"Content-Type": "audio/mpeg"}, true, true, body},
		"JSON suffix type": {200, map[string]string{"Content-Type": "application/x-ndjson"}, true, true, body},
		"event stream":     {200, map[string]string{"Content-Type": "text/event-stream"}, true, true, "data: {}\n\n"},
		"no content type":  {200, nil, true, true, body},
		"compressed":       {200, map[string]string{"Content-Type": "application/json", "Content-Encoding": "gzip"}, true, true, body},
		"array":            {200, jsonType, true, true, `[1,2]`},
		"collision":        {200, jsonType, true, true, `{"gateway_cost_usd":"9"}`},
		"past the bound":   {200, jsonType, true, true, `{"x":"` + strings.Repeat("a", heldBodyLimit) + `"}`},
	} {
		out, w := answer(tc.status, tc.header, tc.hold, tc.wanted, tc.body)
		if out.Body.String() != tc.body || out.Header().Get(bodyCostHeader) != "" || w.writeFailed {
			t.Errorf("%s: body changed or header set: %d bytes, %v", name, out.Body.Len(), out.Header())
		}
		if length := out.Header().Get("Content-Length"); length != "" && length != strconv.Itoa(len(tc.body)) {
			t.Errorf("%s: Content-Length %s for %d bytes", name, length, len(tc.body))
		}
	}
	// A body written in several pieces is rewritten whole; one flushed on
	// its way (a stream) has left and is not.
	for _, flush := range []bool{false, true} {
		out := httptest.NewRecorder()
		w := &statusWriter{ResponseWriter: out, bodyCost: true, holdBody: func() bool { return false }}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(streamCostHeader, streamCostMember)
		_, _ = io.WriteString(w, `{"id":`)
		if flush {
			_ = w.FlushError()
		}
		_, _ = io.WriteString(w, `"c"}`)
		w.addBodyCost("0.5")
		w.completeHeld()
		want, header := written, streamCostMember
		if flush {
			want, header = body, ""
		}
		// The stream's header never vouches for a buffered JSON body.
		if out.Body.String() != want || out.Header().Get(bodyCostHeader) != header || out.Header().Get(streamCostHeader) != "" {
			t.Fatalf("flush=%v: %q %v", flush, out.Body, out.Header())
		}
	}
	// Nothing is held for the cost alone unless the answer can carry it.
	w := &statusWriter{ResponseWriter: httptest.NewRecorder(), bodyCost: true, holdBody: func() bool { return false }}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.WriteHeader(200)
	if w.holding {
		t.Fatal("a non-JSON answer was held for the body cost")
	}
}

func TestBodyCostRequiresCostAndSkipsPassthrough(t *testing.T) {
	c := &config.Config{Server: config.ServerConfig{ResponseHeaders: config.ResponseHeaders{BodyCost: true}}}
	if bodyCostWanted(c, httptest.NewRequest("POST", "/v1/chat/completions", nil)) {
		t.Fatal("body_cost without cost")
	}
	c.Server.ResponseHeaders.Cost = true
	if !bodyCostWanted(c, httptest.NewRequest("POST", "/v1/chat/completions", nil)) || bodyCostWanted(c, httptest.NewRequest("POST", "/v1/passthrough/a/x", nil)) {
		t.Fatal("wanted on inference, never on passthrough")
	}
}

// bodyCostRoute is one buffered inference route family with a provider
// answer whose usage the gateway can value.
type bodyCostRoute struct {
	name, protocol, flag, capability, path, request, answer, cost string
	// contentType is the request's; JSON when empty.
	contentType string
	price       config.ManualPrice
}

var textPrice = config.ManualPrice{InputPerMillion: "1", OutputPerMillion: "2"}

func bodyCostRoutes() []bodyCostRoute {
	return []bodyCostRoute{
		{name: "chat completions", protocol: "openai", capability: "chat", path: "/v1/chat/completions",
			request: `{"model":"public","messages":[{"role":"user","content":"hi"}]}`,
			answer:  `{"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`,
			cost:    "0.000017", price: textPrice},
		{name: "responses", protocol: "openai", flag: "openai_responses", capability: "responses", path: "/v1/responses",
			request: `{"model":"public","input":"hi","store":false}`,
			answer:  `{"id":"resp_1","object":"response","status":"completed","model":"upstream-model","output":[],"usage":{"input_tokens":9,"output_tokens":4,"total_tokens":13}}`,
			cost:    "0.000017", price: textPrice},
		{name: "messages", protocol: "anthropic", flag: "anthropic_messages", capability: "messages", path: "/v1/messages",
			request: `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`,
			answer:  `{"id":"msg_1","type":"message","role":"assistant","model":"upstream-model","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":9,"output_tokens":4}}`,
			cost:    "0.000017", price: textPrice},
		{name: "generateContent", protocol: "gemini", flag: "gemini_generate_content", capability: "generate_content", path: "/v1beta/models/public:generateContent",
			request: `{"contents":[{"parts":[{"text":"hi"}]}]}`,
			answer:  `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":4,"totalTokenCount":13}}`,
			cost:    "0.000017", price: textPrice},
		{name: "embeddings", protocol: "openai", capability: "embeddings", path: "/v1/embeddings",
			request: `{"model":"public","input":"hi"}`,
			answer:  `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"model":"upstream-model","usage":{"prompt_tokens":9,"total_tokens":9}}`,
			cost:    "0.000009", price: textPrice},
		{name: "images", protocol: "openai", capability: "images", path: "/v1/images/generations",
			request: `{"model":"public","prompt":"a lighthouse","n":2,"size":"1024x1024"}`,
			answer:  `{"created":1,"data":[{"url":"https://example.com/a.png"},{"url":"https://example.com/b.png"}]}`,
			cost:    "0.006", price: config.ManualPrice{Unit: "per_image", UnitPrice: "0.003"}},
		{name: "audio transcriptions", protocol: "openai", capability: "audio_transcriptions", path: "/v1/audio/transcriptions",
			contentType: "multipart/form-data; boundary=body-cost",
			request:     "--body-cost\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\npublic\r\n--body-cost\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\nContent-Type: audio/wav\r\n\r\nRIFF\r\n--body-cost--\r\n",
			answer:      `{"text":"ok","usage":{"type":"duration","seconds":3}}`,
			cost:        "0.0003", price: config.ManualPrice{Unit: "per_audio_second", UnitPrice: "0.0001"}},
	}
}

// bodyCostGateway serves one route family against an upstream that answers
// with *answer, with the price and the options the test sets.
func bodyCostGateway(t *testing.T, tc bodyCostRoute, answer *string) (*Server, func() (*http.Response, string)) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, *answer)
	}))
	t.Cleanup(upstream.Close)
	base := upstream.URL
	if tc.protocol != "gemini" {
		base += "/v1"
	}
	s := fixture(t, base)
	c := s.config.Load()
	if tc.flag != "" {
		c.Features[tc.flag] = true
	}
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.Providers[0].Protocol = tc.protocol
	if tc.protocol == "anthropic" {
		c.Providers[0].APIVersion = "2023-06-01"
	}
	c.Models[0].Capabilities = []string{tc.capability}
	price := tc.price
	price.ProviderID, price.ModelID, price.EffectiveFrom, price.SourceURL = c.Providers[0].ID, "upstream-model", "2026-01-01T00:00:00Z", "https://example.com/prices"
	c.PriceBook = []config.ManualPrice{price}
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true, BodyCost: true}
	gateway := httptest.NewServer(s.Handler())
	t.Cleanup(gateway.Close)
	return s, func() (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", gateway.URL+tc.path, strings.NewReader(tc.request))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		if tc.contentType != "" {
			req.Header.Set("Content-Type", tc.contentType)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}
}

// answerCost is the cost the client was sent, as a header or as a trailer.
func answerCost(resp *http.Response) string {
	if v := resp.Header.Get(costHeader); v != "" {
		return v
	}
	return resp.Trailer.Get(costHeader)
}

// Every buffered route family the gateway values carries the header's cost
// in its body; an unknown cost, a member the provider wrote and the option
// off leave the body byte-identical.
func TestBodyCostOnEveryBufferedRouteFamily(t *testing.T) {
	for _, tc := range bodyCostRoutes() {
		t.Run(tc.name, func(t *testing.T) {
			answer := tc.answer
			s, post := bodyCostGateway(t, tc, &answer)
			c := s.config.Load()

			// Known cost: the member, equal to the header, as the last member.
			resp, body := post()
			want := tc.answer[:len(tc.answer)-1] + `,"gateway_cost_usd":"` + tc.cost + `"}`
			if resp.StatusCode != 200 || body != want {
				t.Fatalf("known: %d\n got %s\nwant %s", resp.StatusCode, body, want)
			}
			var parsed map[string]json.RawMessage
			if err := json.Unmarshal([]byte(body), &parsed); err != nil || string(parsed[streamCostMember]) != strconv.Quote(resp.Header.Get(costHeader)) {
				t.Fatalf("member %s header %q err %v", parsed[streamCostMember], resp.Header.Get(costHeader), err)
			}
			if resp.Header.Get(bodyCostHeader) != streamCostMember || resp.ContentLength != int64(len(body)) || len(resp.Trailer) != 0 {
				t.Fatalf("header %q length %d of %d trailer %v", resp.Header.Get(bodyCostHeader), resp.ContentLength, len(body), resp.Trailer)
			}

			// A member of that name from the provider: untouched, no header.
			answer = tc.answer[:len(tc.answer)-1] + `,"gateway_cost_usd":"99"}`
			if resp, body = post(); body != answer || resp.Header.Get(bodyCostHeader) != "" || answerCost(resp) != tc.cost {
				t.Fatalf("collision: %s header %q cost %q", body, resp.Header.Get(bodyCostHeader), answerCost(resp))
			}

			// Past the hold bound: relayed unchanged, without the header.
			answer = tc.answer[:len(tc.answer)-1] + `,"padding":"` + strings.Repeat("a", heldBodyLimit) + `"}`
			if resp, body = post(); resp.StatusCode != 200 || body != answer || resp.Header.Get(bodyCostHeader) != "" {
				t.Fatalf("large: %d of %d bytes header %q", len(body), len(answer), resp.Header.Get(bodyCostHeader))
			}
			answer = tc.answer

			// Option off: byte-identical, and the cost where it was before.
			c.Server.ResponseHeaders.BodyCost = false
			if resp, body = post(); body != tc.answer || resp.Header.Get(bodyCostHeader) != "" || resp.Trailer.Get(costHeader) != tc.cost {
				t.Fatalf("off: %s header %q trailer %v", body, resp.Header.Get(bodyCostHeader), resp.Trailer)
			}
			c.Server.ResponseHeaders.BodyCost = true

			// With valuation off, the body and headers omit the cost.
			c.Features["usage_valuation"] = false
			if resp, body = post(); body != tc.answer || resp.Header.Get(bodyCostHeader) != "" || answerCost(resp) != "" || resp.ContentLength != int64(len(body)) {
				t.Fatalf("unknown: %s header %q cost %q", body, resp.Header.Get(bodyCostHeader), answerCost(resp))
			}
		})
	}
}

// A stream is never rewritten by body_cost: its cost stays in the trailer
// (and in its final usage event with stream_cost).
func TestBodyCostLeavesStreamsAlone(t *testing.T) {
	s := pricedFixture(t, rateLimitedUpstream(t, nil).URL)
	s.config.Load().Server.ResponseHeaders = config.ResponseHeaders{Cost: true, BodyCost: true}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	req, _ := http.NewRequest("POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(raw) != openAIChatStream(true, "\n") || resp.Header.Get(bodyCostHeader) != "" || resp.Trailer.Get(costHeader) == "" {
		t.Fatalf("stream: %q header %q trailer %v", raw, resp.Header.Get(bodyCostHeader), resp.Trailer)
	}
}

// An answer an output guardrail rewrote carries the cost after the rewrite:
// the masked text stays masked and the body is still one valid object.
func TestBodyCostOnAGuardrailRewrittenAnswer(t *testing.T) {
	lab := newOutputLab(t)
	c := lab.s.config.Load()
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
	c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true, BodyCost: true}
	lab.answer.Store("mail ana@example.com please")
	// The lab repeats the answer in citations by default; a
	// local finding there withholds the answer, so cite a clean source.
	lab.cited.Store("a clean source")
	got := lab.send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	body := got.Body.String()
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(got.Body.Bytes(), &parsed); got.Code != 200 || err != nil {
		t.Fatalf("%d %v %s", got.Code, err, body)
	}
	cost := got.Header().Get(costHeader)
	if cost == "" || string(parsed[streamCostMember]) != strconv.Quote(cost) || got.Header().Get(bodyCostHeader) != streamCostMember || got.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Fatalf("cost %q member %s headers %v", cost, parsed[streamCostMember], got.Header())
	}
	if !strings.Contains(body, `"content":"mail [REDACTED:email] please"`) || strings.Count(body, streamCostMember) != 1 {
		t.Fatalf("masked answer: %s", body)
	}
}

// The exact cache stores the provider's answer. A hit can add its own
// known-zero cost, and disabling body cost exposes the original bytes.
func TestBodyCostIsNotStoredInTheExactCache(t *testing.T) {
	routes := bodyCostRoutes()
	i := slices.IndexFunc(routes, func(route bodyCostRoute) bool { return route.capability == "embeddings" })
	if i < 0 {
		t.Fatal("missing embeddings route")
	}
	tc := routes[i]
	answer := tc.answer
	s, _ := bodyCostGateway(t, tc, &answer)
	c := s.config.Load()
	c.Features["exact_cache"] = true
	c.Models[0].Cache = &config.ExactCachePolicy{Enabled: true, TTL: "30s"}
	send := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.request))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Gateway-Cache", "allow")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	miss := send()
	if miss.Header().Get("X-Gateway-Cache") != "miss" || miss.Header().Get(bodyCostHeader) != streamCostMember || !strings.HasSuffix(miss.Body.String(), `,"gateway_cost_usd":"`+tc.cost+`"}`) {
		t.Fatalf("miss: %v %s", miss.Header(), miss.Body)
	}
	hit := send()
	want := strings.TrimSuffix(tc.answer, "}") + `,"gateway_cost_usd":"0"}`
	if hit.Header().Get("X-Gateway-Cache") != "hit" || hit.Body.String() != want || hit.Header().Get(bodyCostHeader) != streamCostMember || hit.Header().Get(costHeader) != "0" {
		t.Fatalf("hit: %v %s", hit.Header(), hit.Body)
	}
	c.Server.ResponseHeaders.BodyCost = false
	hit = send()
	if hit.Header().Get("X-Gateway-Cache") != "hit" || hit.Body.String() != tc.answer || hit.Header().Get(bodyCostHeader) != "" || answerCost(hit.Result()) != "0" {
		t.Fatalf("hit without body cost: %v %s", hit.Header(), hit.Body)
	}
}

// Nothing in the gateway compares or hashes an answer body it wrote against
// a stored one; the in-process readers of such a body are checked here.
// Calls made with internalCall (evaluations, experiments, batches,
// guardrail and fallback helpers) never get the member, so what they store
// or compare is the provider's answer; a request replay does get it, like
// the operator's own request would, and reads only the answer's text.
func TestBodyCostAndInProcessReaders(t *testing.T) {
	const answer = `{"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`
	const request = `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	s := pricedFixture(t, rateLimitedUpstream(t, nil).URL)
	s.config.Load().Server.ResponseHeaders = config.ResponseHeaders{Cost: true, BodyCost: true}
	_ = s.Handler()

	// The control: a client's own request carries the member here.
	if got := call(s, "POST", "/v1/chat/completions", testToken, request); got.Body.String() != answer[:len(answer)-1]+`,"gateway_cost_usd":"0.000017"}` {
		t.Fatalf("client: %s", got.Body)
	}
	caller := &config.Key{ID: "eval:x", Principal: "eval:x", Kind: "service_account", AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}
	internal := s.internalCall(context.Background(), "POST", "/v1/chat/completions", []byte(request), caller, "body-cost-internal")
	if internal.Code != 200 || internal.Body.String() != answer || internal.Header().Get(bodyCostHeader) != "" {
		t.Fatalf("internal call: %d %s %v", internal.Code, internal.Body, internal.Header())
	}

	// A replay is a new request of the operator's: it has the member, and
	// the text the replay returns is the provider's, unchanged.
	replayed, err := s.replayDispatch(context.Background(), httptest.NewRequest("POST", "/api/v1/admin/requests/orig-1/replay", nil), "platform", "orig-1", "/v1/chat/completions", []byte(request))
	if err != nil || replayed == nil {
		t.Fatalf("replay did not return a response: %v", err)
	}
	if replayed.Code != 200 || replayed.Header().Get(bodyCostHeader) != streamCostMember {
		t.Fatalf("replay: %d %s %v", replayed.Code, replayed.Body, replayed.Header())
	}
	if got := answerText("chat", replayed.Body.Bytes()); got != "ok" || got != answerText("chat", []byte(answer)) {
		t.Fatalf("replay text %q", got)
	}

	// The same for every dialect a replay covers, and for the guardrail
	// walk over an answer: the member is not text.
	for dialect, body := range map[string]string{
		"chat":      answer,
		"messages":  `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":9,"output_tokens":4}}`,
		"responses": `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":9,"output_tokens":4}}`,
	} {
		with, ok := withBodyCost([]byte(body), "0.000017")
		if !ok || answerText(dialect, with) != "ok" || answerText(dialect, []byte(body)) != "ok" {
			t.Fatalf("%s: text %q with the member, %q without", dialect, answerText(dialect, with), answerText(dialect, []byte(body)))
		}
		// The guardrail walk reads every value outside the text envelope,
		// so a top-level member is read too, never as answer text.
		// The gateway's own member is added after that walk in production;
		// here it may only add itself, carrying no text of the answer.
		plain, _ := answerTexts(dialect, []byte(body))
		walked, walkedOK := answerTexts(dialect, with)
		var extra []string
		for _, w := range walked {
			if !slices.Contains(plain, w) {
				extra = append(extra, w)
			}
		}
		if !walkedOK || len(walked) != len(plain)+len(extra) || len(extra) > 1 || len(extra) == 1 && !strings.Contains(extra[0], "0.000017") {
			t.Fatalf("%s: guardrail texts %v, without the member %v", dialect, walked, plain)
		}
	}
}
