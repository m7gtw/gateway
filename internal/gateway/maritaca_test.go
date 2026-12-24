package gateway

import (
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Maritaca AI: the published price list, the night window, the
// conversion from BRL, the tiers, and each endpoint through a stand-in at
// the provider's official base URL.

const maritacaBase = "https://chat.maritaca.ai/api"

func maritacaConfig(models ...string) *config.Config {
	c := &config.Config{Features: map[string]bool{"price_source_maritaca": true}, Providers: []config.Provider{{ID: "maritaca", Preset: "maritaca", Protocol: "openai", BaseURL: maritacaBase}}}
	for _, m := range models {
		c.Models = append(c.Models, config.Model{ID: "a-" + m, Targets: []config.Target{{Provider: "maritaca", Model: m}}})
	}
	return c
}

// brt is a wall-clock time in Brasília (UTC-3).
func brt(hour, minute int) time.Time {
	return time.Date(2026, 11, 30, hour, minute, 0, 0, time.FixedZone("BRT", -3*3600))
}

func maritacaResolve(t *testing.T, c *config.Config, at time.Time) []resolvedPrice {
	t.Helper()
	return resolvePrices(c, map[string]pricingFeed{}, at)
}

func usdOf(t *testing.T, brl string) string {
	t.Helper()
	v, ok := convertToUSD(brl, "5.4984")
	if !ok {
		t.Fatalf("convert %s", brl)
	}
	return v
}

func TestMaritacaPriceListInBRLConvertedToUSD(t *testing.T) {
	c := maritacaConfig("sabia-4", "S5-br-sp", "sabia-4-small", "sabia-3")
	day := maritacaResolve(t, c, brt(14, 0))
	if len(day) != 4 {
		t.Fatalf("%d prices", len(day))
	}
	s4 := day[0]
	if s4.Status != "available" || s4.Source != "provider_docs" || s4.SourceURL != config.MaritacaPricesURL || s4.Confidence != "provider_published" || s4.PriceWindow != "" {
		t.Fatalf("sabia-4: %+v", s4)
	}
	// R$5 and R$20 per million at 5.4984 BRL per USD.
	if s4.InputPerMillion != "0.909355448857849556" || s4.OutputPerMillion != "3.637421795431398225" || s4.CacheReadPerMillion != usdOf(t, "1.25") {
		t.Fatalf("sabia-4 USD: %s %s %s", s4.InputPerMillion, s4.OutputPerMillion, s4.CacheReadPerMillion)
	}
	if n := s4.Native; n == nil || n.Currency != "BRL" || n.PerUSD != "5.4984" || n.InputPerMillion != "5.00" || n.OutputPerMillion != "20.00" || n.CacheReadPerMillion != "1.25" || n.ServiceTiers["flex"].InputPerMillion != "2.50" || n.ServiceTiers["batch"].OutputPerMillion != "10.00" {
		t.Fatalf("sabia-4 native: %+v", s4.Native)
	}
	flex, batch := s4.ServiceTiers["flex"], s4.ServiceTiers["batch"]
	if flex.InputPerMillion != usdOf(t, "2.50") || flex.OutputPerMillion != usdOf(t, "10.00") || flex.CacheReadPerMillion != usdOf(t, "1.25") || batch.InputPerMillion != usdOf(t, "2.50") || len(s4.ServiceTiers) != 2 {
		t.Fatalf("sabia-4 tiers: %+v", s4.ServiceTiers)
	}
	if s4.ContextLength == nil || *s4.ContextLength != 128_000 || !strings.Contains(string(s4.Metadata), `"max_output_tokens":32768`) || s4.MetadataSourceURL != config.MaritacaModelsURL {
		t.Fatalf("sabia-4 metadata: %v %s", s4.ContextLength, s4.Metadata)
	}
	// The domestic variant costs 30% more, as published.
	if sp := day[1]; sp.Status != "available" || sp.Native.InputPerMillion != "0.65" || sp.Native.OutputPerMillion != "3.25" || *sp.ContextLength != 1_000_000 || !strings.Contains(string(sp.Metadata), `"domestic_inference":true`) {
		t.Fatalf("S5-br-sp: %+v", sp)
	}
	// An older name of Sabiazinho 4 is priced as Sabiazinho 4.
	if small := day[2]; small.Status != "available" || small.Native.InputPerMillion != "1.00" || !strings.Contains(string(small.Metadata), `"canonical_id":"sabiazinho-4"`) {
		t.Fatalf("sabia-4-small: %+v", small)
	}
	// A model the list does not publish stays unknown, never guessed.
	if old := day[3]; old.Status != "unknown" || old.Reason != "model_not_published" || old.Native != nil {
		t.Fatalf("sabia-3: %+v", old)
	}

	// The operator's rate replaces the default.
	c.FX.PriceRates = map[string]string{"BRL": "5"}
	if p := maritacaResolve(t, c, brt(14, 0))[0]; p.InputPerMillion != "1" || p.OutputPerMillion != "4" || p.Native.PerUSD != "5" {
		t.Fatalf("rate 5: %+v", p)
	}

	// Flag off: no price at all.
	c.Features["price_source_maritaca"] = false
	if p := maritacaResolve(t, c, brt(14, 0))[0]; p.Status != "unknown" || p.Native != nil {
		t.Fatalf("flag off: %+v", p)
	}

	// A custom base URL is not Maritaca AI's API: never priced from the list.
	c.Features["price_source_maritaca"] = true
	c.Providers[0].BaseURL = "https://proxy.example.com/api"
	if p := maritacaResolve(t, c, brt(14, 0))[0]; p.Status != "unknown" {
		t.Fatalf("custom host priced: %+v", p)
	}
}

// The night prices apply from 22:00 to 06:00 Brasília time, whatever the
// zone of the clock, to the uncached input and the output only.
func TestMaritacaNightWindowInBrasiliaTime(t *testing.T) {
	c := maritacaConfig("S5")
	for _, tc := range []struct {
		at    time.Time
		night bool
	}{
		{brt(21, 59), false}, {brt(22, 0), true}, {brt(23, 30), true}, {brt(0, 0), true}, {brt(5, 59), true}, {brt(6, 0), false}, {brt(14, 0), false},
		// 01:30 UTC is 22:30 BRT; 09:00 UTC is 06:00 BRT.
		{time.Date(2026, 11, 30, 1, 30, 0, 0, time.UTC), true}, {time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC), false},
	} {
		p := maritacaResolve(t, c, tc.at)[0]
		wantIn, wantOut, window := "0.50", "2.50", ""
		if tc.night {
			wantIn, wantOut, window = "0.35", "1.75", "night"
		}
		if p.PriceWindow != window || p.Native.InputPerMillion != wantIn || p.Native.OutputPerMillion != wantOut || p.InputPerMillion != usdOf(t, wantIn) {
			t.Fatalf("%s: %+v %+v", tc.at, p, p.Native)
		}
		// Never combined: cached input keeps its own price, and the Flex and
		// Batch tiers keep theirs, at night too.
		if p.Native.CacheReadPerMillion != "0.05" || p.Native.ServiceTiers["flex"].InputPerMillion != "0.25" || p.ServiceTiers["batch"].OutputPerMillion != usdOf(t, "1.25") {
			t.Fatalf("%s combined: %+v", tc.at, p.Native)
		}
	}
}

// A manual price book entry wins and is the whole price, in USD.
func TestMaritacaManualEntryWins(t *testing.T) {
	c := maritacaConfig("sabia-4")
	c.Features["manual_price_catalog"] = true
	c.PriceBook = []config.ManualPrice{{ProviderID: "maritaca", ModelID: "sabia-4", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/contract"}}
	p := maritacaResolve(t, c, brt(23, 0))[0]
	if p.Source != "manual" || p.InputPerMillion != "1" || p.Native != nil || p.PriceWindow != "" || p.CacheReadPerMillion != "" || !p.Override {
		t.Fatalf("%+v", p)
	}
}

// maritacaRate is the frozen rate of one target at a moment.
func maritacaRate(t *testing.T, model string, at time.Time) *store.RateSnapshot {
	t.Helper()
	c := maritacaConfig(model)
	prices := resolvePrices(c, map[string]pricingFeed{}, at)
	if len(prices) != 1 || prices[0].Status != "available" {
		t.Fatalf("%+v", prices)
	}
	p := prices[0]
	rate := &store.RateSnapshot{ProviderID: "maritaca", ModelID: model, Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: p.InputPerMillion, OutputPerMillion: p.OutputPerMillion, Source: p.Source, SourceURL: p.SourceURL, EffectiveFrom: p.EffectiveFrom}
	rate.ServiceTiers = snapshotServiceTiers(p.ServiceTiers)
	maritacaSnapshot(p, rate)
	return rate
}

func maritacaValue(t *testing.T, rate *store.RateSnapshot, answer string) store.UsageValuation {
	t.Helper()
	u := &usageState{valuation: &valuationAttempt{rate: rate, model: rate.ModelID, profile: "chat", attempts: 1}}
	u.valuation.outputText = valuationText(nil, []byte(answer))
	markValuationResponse(u, []byte(answer))
	r, reason, tokens := u.valuationInputs()
	return u.requestValuation(store.UsageEvent{Status: 200, Tokens: tokens}, r, reason)
}

func maritacaAnswer(model, tier string, prompt, cached, completion int) string {
	t := ""
	if tier != "" {
		t = `"service_tier":"` + tier + `",`
	}
	b, _ := json.Marshal(map[string]any{"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": prompt + completion, "prompt_tokens_details": map[string]int{"cached_tokens": cached}})
	return `{"id":"c","object":"chat.completion","created":1,"model":"` + model + `",` + t + `"choices":[{"index":0,"message":{"role":"assistant","content":"52"},"finish_reason":"stop"}],"usage":` + string(b) + `}`
}

// A call is priced in BRL exactly as the price list says, and in USD at
// the frozen rate: cached input at its own price, the rest at the window's
// or the tier's price.
func TestMaritacaCallValuedInBRLAndUSD(t *testing.T) {
	for _, tc := range []struct {
		name, model, answerModel, tier string
		at                             time.Time
		brl                            string
	}{
		// 600 uncached x R$0.50 + 400 cached x R$0.05 + 100 out x R$2.50.
		{"day", "S5", "S5", "", brt(14, 0), "0.000570000000"},
		// Night: 600 x R$0.35 + 400 x R$0.05 (cache keeps its price) + 100 x R$1.75.
		{"night", "S5", "S5", "", brt(23, 0), "0.000405000000"},
		// Flex: 600 x R$0.25 + 400 x R$0.05 + 100 x R$1.25, at night too.
		{"flex", "S5", "S5", "flex", brt(23, 0), "0.000295000000"},
		// Sabiá 4 Thinking: 600 x R$5 + 400 x R$1.25 + 100 x R$40.
		{"thinking", "sabia-4-thinking", "sabia-4-thinking", "", brt(10, 0), "0.007500000000"},
		// An older name answered under the current one, same prices.
		{"alias", "sabia-4-small", "sabiazinho-4", "", brt(10, 0), "0.001100000000"},
	} {
		rate := maritacaRate(t, tc.model, tc.at)
		v := maritacaValue(t, rate, maritacaAnswer(tc.answerModel, tc.tier, 1000, 400, 100))
		if v.State != "known" || v.NativeCurrency != "BRL" || v.NativeAmount == nil || *v.NativeAmount != tc.brl {
			t.Fatalf("%s: %+v %v", tc.name, v, v.NativeAmount)
		}
		usd, _ := new(big.Rat).SetString(*v.AmountUSD)
		perUSD, _ := new(big.Rat).SetString("5.4984")
		if got := usd.Mul(usd, perUSD).FloatString(12); got != tc.brl {
			t.Fatalf("%s: USD %s converts to %s, not %s", tc.name, *v.AmountUSD, got, tc.brl)
		}
	}
	// Batch is priced at its tier.
	rate := maritacaRate(t, "sabia-4", brt(10, 0))
	selected, reason := rate.ForServiceTier("batch")
	if reason != "" || selected.InputPerMillion != usdOf(t, "2.50") || selected.CacheReadPerMillion != usdOf(t, "1.25") || selected.NativeCurrency != "BRL" {
		t.Fatalf("batch: %+v %s", selected, reason)
	}
	// Another model in the answer is not this price.
	if v := maritacaValue(t, rate, maritacaAnswer("sabia-4-thinking", "", 10, 0, 1)); v.State != "estimated" || v.AmountUSD == nil || !strings.Contains(strings.Join(v.Basis, " "), "response_model_mismatch") {
		t.Fatalf("mismatch valued: %+v", v)
	}
	// A tier the list does not price uses the published standard rates.
	if v := maritacaValue(t, rate, maritacaAnswer("sabia-4", "priority", 10, 0, 1)); v.State != "estimated" || v.AmountUSD == nil || len(v.Basis) == 0 {
		t.Fatalf("priority valued: %+v", v)
	}
}

// Requests that use a built-in tool (billed per use, which the price list
// does not cover) are not valued; a Flex request, a reasoning effort and a
// function tool are. An answer that reports tool charges is not valued
// either.
func TestMaritacaBuiltInToolsAreNotValued(t *testing.T) {
	for body, tool := range map[string]bool{
		`{"model":"m","messages":[],"service_tier":"flex","reasoning_effort":"low"}`:                     false,
		`{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"f"}}]}`:              false,
		`{"model":"m","messages":[],"web_search":false}`:                                                 false,
		`{"model":"m","messages":[],"web_search":true}`:                                                  true,
		`{"model":"m","messages":[],"image_generation":true}`:                                            true,
		`{"model":"m","messages":[],"data_ocean":true}`:                                                  true,
		`{"model":"m","messages":[],"code_execution":true}`:                                              true,
		`{"model":"m","input":"hi","tools":[{"type":"web_search","filters":{"allowed_domains":["a"]}}]}`: true,
		`{"model":"m","input":"hi","tools":[{"type":"code_interpreter"}]}`:                               true,
		`{"model":"m","input":"hi","tools":[{"type":"image_generation"}]}`:                               true,
	} {
		if maritacaBuiltInTools([]byte(body)) != tool {
			t.Errorf("%s: tool %v", body, !tool)
		}
	}
	rate := maritacaRate(t, "sabia-4", brt(10, 0))
	answer := strings.Replace(maritacaAnswer("sabia-4", "", 100, 0, 10), `"total_tokens":110`, `"total_tokens":110,"tool_execution_details":{"web_search_calls":1,"page_reads":2}`, 1)
	if v := maritacaValue(t, rate, answer); v.State == "known" {
		t.Fatalf("an answer with tool charges was valued: %+v", v)
	}
}

// maritacaLab is a stand-in for Maritaca AI reached at its official base
// URL: the client's transport sends the gateway's requests to it, so the
// paths and headers checked are the ones the gateway sends the provider.
func maritacaLab(t *testing.T, capability, api string, handler http.HandlerFunc) (*Server, *[]*http.Request) {
	t.Helper()
	seen := &[]*http.Request{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		clone := r.Clone(r.Context())
		clone.Body = io.NopCloser(strings.NewReader(string(body)))
		*seen = append(*seen, clone)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		handler(w, r)
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, maritacaBase)
	c := s.config.Load()
	c.Providers[0].Preset = "maritaca"
	c.Features["openai_responses"] = true
	c.Models[0].Capabilities = []string{capability}
	c.Models[0].Targets[0].Model = "sabia-4"
	c.Features["price_source_maritaca"] = true
	c.Models[0].Targets[0].API = api
	target, _ := url.Parse(upstream.URL)
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "chat.maritaca.ai" {
			t.Errorf("sent to %s", r.URL)
		}
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})
	return s, seen
}

func maritacaBody(r *http.Request) map[string]any {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	return body
}

func TestMaritacaChatCompletionsAndStreaming(t *testing.T) {
	s, seen := maritacaLab(t, "chat", "", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"S5-nano\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\"25+27\"},\"finish_reason\":null}]}\n\n")
			io.WriteString(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"S5-nano\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"52\"},\"finish_reason\":\"stop\"}]}\n\n")
			io.WriteString(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"S5-nano\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4,\"total_tokens\":13}}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if tools, ok := body["tools"].([]any); ok && len(tools) == 1 {
			io.WriteString(w, `{"id":"c","object":"chat.completion","created":1,"model":"sabia-4","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"soma","arguments":"{\"a\":25,\"b\":27}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":40,"completion_tokens":12,"total_tokens":52}}`)
			return
		}
		io.WriteString(w, `{"id":"c","object":"chat.completion","created":1,"model":"sabia-4","choices":[{"index":0,"message":{"role":"assistant","content":"{\"resposta\":52}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`)
	})
	w := zaiPost(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"Quanto é 25 + 27?"}],"response_format":{"type":"json_schema","json_schema":{"name":"r","schema":{"type":"object","properties":{"resposta":{"type":"integer"}},"required":["resposta"]}}},"service_tier":"flex"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `resposta`) {
		t.Fatalf("buffered: %d %s", w.Code, w.Body.String())
	}
	if len(*seen) == 0 {
		t.Fatal("provider received no request")
	}
	first := (*seen)[0]
	body := maritacaBody(first)
	if first.URL.Path != "/api/chat/completions" || first.Header.Get("Authorization") != "Bearer upstream-secret" || body["model"] != "sabia-4" || body["response_format"] == nil || body["service_tier"] != "flex" {
		t.Fatalf("sent %s %v", first.URL.Path, body)
	}
	w = zaiPost(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"Some 25 e 27"}],"tools":[{"type":"function","function":{"name":"soma","parameters":{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"integer"}}}}}],"tool_choice":"auto"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"tool_calls"`) || !strings.Contains(w.Body.String(), `"soma"`) {
		t.Fatalf("tools: %d %s", w.Code, w.Body.String())
	}
	w = zaiPost(s, "/v1/chat/completions", `{"model":"public","stream":true,"stream_options":{"include_usage":true},"reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"reasoning_content":"25+27"`) || !strings.Contains(w.Body.String(), `"content":"52"`) || !strings.Contains(w.Body.String(), "data: [DONE]") {
		t.Fatalf("stream: %d %s", w.Code, w.Body.String())
	}
	if last := maritacaBody((*seen)[len(*seen)-1]); last["reasoning_effort"] != "low" {
		t.Fatalf("reasoning effort not sent: %v", last)
	}
}

func TestMaritacaResponsesAPI(t *testing.T) {
	s, seen := maritacaLab(t, "responses", "responses", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"sabia-4\",\"output\":[]}}\n\n")
			io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"52\"}\n\n")
			io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"sabia-4\",\"output\":[{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"52\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":9,\"output_tokens\":2,\"total_tokens\":11}}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if tools, ok := body["tools"].([]any); ok && len(tools) == 1 {
			io.WriteString(w, `{"id":"resp_2","object":"response","status":"completed","model":"sabia-4","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"soma","arguments":"{\"a\":25,\"b\":27}","status":"completed"}],"usage":{"input_tokens":40,"output_tokens":12,"total_tokens":52}}`)
			return
		}
		io.WriteString(w, `{"id":"resp_1","object":"response","status":"completed","model":"sabia-4","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"25 + 27 é igual a 52.","annotations":[]}]}],"usage":{"input_tokens":9,"output_tokens":8,"total_tokens":17}}`)
	})
	w := zaiPost(s, "/v1/responses", `{"model":"public","input":"Quanto é 25 + 27?","text":{"format":{"type":"json_schema","name":"r","schema":{"type":"object","properties":{"resposta":{"type":"integer"}}}}},"reasoning":{"effort":"low"}}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "52") {
		t.Fatalf("responses: %d %s", w.Code, w.Body.String())
	}
	if len(*seen) == 0 {
		t.Fatal("provider received no request")
	}
	first := (*seen)[0]
	body := maritacaBody(first)
	if first.URL.Path != "/api/responses" || body["model"] != "sabia-4" || body["text"] == nil || body["reasoning"] == nil {
		t.Fatalf("sent %s %v", first.URL.Path, body)
	}
	w = zaiPost(s, "/v1/responses", `{"model":"public","input":"Some 25 e 27","tools":[{"type":"function","name":"soma","parameters":{"type":"object","properties":{"a":{"type":"integer"}}}}]}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"function_call"`) {
		t.Fatalf("responses tools: %d %s", w.Code, w.Body.String())
	}
	w = zaiPost(s, "/v1/responses", `{"model":"public","input":"hi","stream":true}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "response.output_text.delta") || !strings.Contains(w.Body.String(), "response.completed") {
		t.Fatalf("responses stream: %d %s", w.Code, w.Body.String())
	}
}

// An Anthropic Messages client reaches Maritaca AI through Chat
// Completions, translated both ways.
func TestMaritacaMessagesTranslated(t *testing.T) {
	s, seen := maritacaLab(t, "messages", "", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"c","object":"chat.completion","created":1,"model":"sabia-4","choices":[{"index":0,"message":{"role":"assistant","content":"52"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`)
	})
	s.config.Load().Features["anthropic_messages"] = true
	w := zaiPost(s, "/v1/messages", `{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"Quanto é 25 + 27?"}]}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"type":"message"`) || !strings.Contains(w.Body.String(), `"text":"52"`) {
		t.Fatalf("messages: %d %s", w.Code, w.Body.String())
	}
	if len(*seen) != 1 || (*seen)[0].URL.Path != "/api/chat/completions" {
		t.Fatalf("sent %v", *seen)
	}
}

// Maritaca AI's real Chat Completions answer to a function call writes the
// call's index as null (2026-11-29); the call is still output text, so the
// answer is valued (it was left unknown before).
func TestMaritacaRealToolCallAnswerIsValued(t *testing.T) {
	raw, err := os.ReadFile("testdata/maritaca_chat_tool_call.json")
	if err != nil || !strings.Contains(string(raw), `"index":null`) {
		t.Fatalf("fixture: %v", err)
	}
	v := maritacaValue(t, maritacaRate(t, "sabia-4", brt(10, 0)), string(raw))
	// 17 x R$5 + 28 x R$20 per million.
	if v.State != "known" || v.NativeAmount == nil || *v.NativeAmount != "0.000645000000" {
		t.Fatalf("%+v", v)
	}
	if quotaFunctionCalls([]any{map[string]any{"index": nil, "id": "c", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}}}, true) {
		t.Fatal("a stream delta without an index accepted")
	}
}
